package postgres

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

func prepareNormalized(opts *Options) (*State, error) {
	if opts.Kind != KindInstance {
		return nil, &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("invalid fork kind %q", opts.Kind)}
	}
	return precheckInstance(opts)
}

func executePrepared(opts *Options, state *State, start time.Time) (ResultData, error) {
	if opts.Kind != KindInstance {
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("invalid fork kind %q", opts.Kind)}
	}
	if err := executeInstance(opts, state); err != nil {
		return ResultData{}, err
	}
	return instanceResult(opts, state, time.Since(start)), nil
}

func precheckInstance(opts *Options) (*State, error) {
	inst := opts.Instance
	sourceData, destData, err := validateForkDataPathsAs(opts.DbSU, inst.SourceData, inst.DestData)
	if err != nil {
		return nil, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	opts.Instance.SourceData = sourceData
	opts.Instance.DestData = destData
	inst = opts.Instance

	exists, initialized := CheckDataDirAsDBSU(opts.DbSU, inst.SourceData)
	if !exists || !initialized {
		return nil, &ForkError{Code: output.CodeForkSourceNotFound, Err: fmt.Errorf("source data directory is not initialized: %s\nHint: pass a valid source with -D/--src-data, or initialize the source before forking", inst.SourceData)}
	}
	if sourceUsesExternalWALAsDBSU(opts.DbSU, inst.SourceData) {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("source data directory uses an external WAL directory via pg_wal: %s\nHint: pig pg fork cannot isolate external WAL directories yet; use pg_basebackup/pgBackRest or a source with WAL inside PGDATA", filepath.Join(inst.SourceData, "pg_wal"))}
	}
	if hasTablespaces, entry, err := sourceHasTablespacesAsDBSU(opts.DbSU, inst.SourceData); err != nil {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: err}
	} else if hasTablespaces {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("source data directory uses external tablespaces via pg_tblspc: %s\nHint: pig pg fork cannot isolate external tablespaces yet; use pg_basebackup/pgBackRest with tablespace mapping, or move/drop external tablespaces before forking", entry)}
	}

	if destExists, _ := CheckDataDirAsDBSU(opts.DbSU, inst.DestData); destExists {
		running, pid, _, err := checkPostgresRunningAsDBSUWithError(opts.DbSU, inst.DestData)
		if err != nil {
			return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("cannot determine destination fork running state: %w", err)}
		}
		if running {
			return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("destination fork is running (PID: %d): %s\nHint: stop it with `%s`, or remove it with `%s` before replacing", pid, inst.DestData, forkTargetCommand(opts.DbSU, inst, "stop"), forkRemoveCommand(opts.DbSU, inst))}
		}
		if !opts.Replace {
			return nil, &ForkError{Code: output.CodeForkDestExists, Err: fmt.Errorf("destination data directory exists: %s\nHint: use -f/--force to replace a stopped fork, or remove it with `%s`", inst.DestData, forkRemoveCommand(opts.DbSU, inst))}
		}
		if !inst.Managed {
			if err := validateUnmanagedForkReplacement(opts.DbSU, inst.DestData); err != nil {
				return nil, err
			}
		}
	}

	if owner, ok := managedForkPortOwner(opts.DbSU, inst.DestPort, inst.DestData); ok {
		return nil, &ForkError{Code: output.CodeForkPortInUse, Err: forkPortReservedError(inst.DestPort, owner)}
	}
	if !forkPortFree(inst.DestPort) {
		return nil, &ForkError{Code: output.CodeForkPortInUse, Err: fmt.Errorf("destination port is in use: %d\nHint: choose another destination port with --dst-port", inst.DestPort)}
	}

	// Auto-detect the copy mode: take a hot backup if the source is reachable,
	// otherwise fall back to a cold copy. A data directory that still holds a
	// postmaster.pid but is not reachable on the given port is ambiguous (it may be
	// running on another port), so refuse rather than risk copying a live instance.
	running, err := sourcePortMatchesDataDir(opts.DbSU, inst.SourcePort, inst.SourceData)
	if err != nil {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: err}
	}
	if !running && hasPostmasterPID(opts.DbSU, inst.SourceData) {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: fmt.Errorf("source instance is not reachable on port %d while %s has postmaster.pid; check --src-port or stop the source before cold copy", inst.SourcePort, inst.SourceData)}
	}

	mode := BackupModeHot
	if !running {
		mode = BackupModeCold
	}
	server := Config{PgData: inst.SourceData, DbSU: opts.DbSU}
	if err := identifyForkServer(&server, opts.Start); err != nil {
		return nil, &ForkError{Code: output.CodeForkPrecheckFailed, Err: err}
	}
	cloneMode, fs := detectCloneModeAs(opts.DbSU, inst.SourceData, inst.DestData)
	return &State{BackupMode: mode, CloneMode: cloneMode, FS: fs, server: server}, nil
}

// Copy-only forks can be made offline, even before installing server tools.
// Retain the source executable as a hint. StartFork always verifies it against
// local installations before changing the copy or invoking any tools.
func identifyForkServer(server *Config, start bool) error {
	if start {
		return BindServer(server, 0, true)
	}
	path, err := recordedServer(server.DbSU, server.PgData, false)
	if err != nil {
		return err
	}
	server.ServerPath = path
	if pg, err := GetPgInstall(server); err == nil {
		server.PgVersion, server.ServerPath = pg.MajorVersion, serverIdentity(pg)
	}
	return nil
}

func executeInstance(opts *Options, state *State) error {
	inst := opts.Instance
	if state.BackupMode == BackupModeCold {
		forkProgress(opts, "copying stopped source data directory")
		if err := copyDataDir(opts.DbSU, inst.SourceData, inst.DestData); err != nil {
			return forkSubprocessError(output.CodeForkCopyFailed, err)
		}
	} else {
		forkProgress(opts, "copying source data directory under PostgreSQL backup")
		if err := hotCopy(opts.DbSU, inst); err != nil {
			return err
		}
	}

	forkProgress(opts, "configuring fork")
	if err := configureInstance(opts.DbSU, inst.DestData, inst.DestPort); err != nil {
		return &ForkError{Code: output.CodeForkConfigFailed, Err: err}
	}

	forkProgress(opts, "writing fork metadata")
	if err := writeForkMetadata(opts.DbSU, inst.DestData, BuildForkInfo(opts, state)); err != nil {
		return err
	}

	if opts.Start {
		forkProgress(opts, "starting fork")
		cfg := &Config{PgData: inst.DestData, DbSU: opts.DbSU, PgVersion: state.server.PgVersion, ServerPath: state.server.ServerPath}
		if err := Start(cfg, forkStartOptions(inst)); err != nil {
			return forkSubprocessError(output.CodeForkStartFailed, err)
		}
		state.Started = true
		forkProgress(opts, "updating fork metadata")
		if err := writeForkMetadata(opts.DbSU, inst.DestData, BuildForkInfo(opts, state)); err != nil {
			return err
		}
		forkProgress(opts, "verifying fork connection")
		if err := verifyInstance(opts.DbSU, inst.DestPort); err != nil {
			return &ForkError{Code: output.CodeForkVerifyFailed, Err: err}
		}
	}
	return nil
}

func forkStartOptions(inst InstanceOptions) *StartOptions {
	return &StartOptions{
		Timeout: inst.Timeout,
		LogFile: filepath.Join(inst.DestData, "log", "fork.log"),
	}
}

func hotCopy(dbsu string, inst InstanceOptions) error {
	pg, err := findPsql(dbsu, 0)
	if err != nil {
		return &ForkError{Code: output.CodeForkDependencyMissing, Err: fmt.Errorf("postgresql not found: %w", err)}
	}
	session, err := newPsqlBackupSession(dbsu, pg.Psql(), inst.SourcePort)
	if err != nil {
		return &ForkError{Code: output.CodeForkBackupFailed, Err: err}
	}
	defer session.Close()

	ctx, stopSignal := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSignal()

	label := fmt.Sprintf("pig_fork_%s_%s", inst.Name, time.Now().Format("20060102_150405"))
	copyFn := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := copyDataDir(dbsu, inst.SourceData, inst.DestData); err != nil {
			return err
		}
		return ctx.Err()
	}
	backupLabel, err := runHotBackupCopy(session, label, copyFn)
	if err != nil {
		var copyErr copyPhaseError
		if errors.As(err, &copyErr) {
			return forkSubprocessError(output.CodeForkCopyFailed, copyErr.Err)
		}
		return &ForkError{Code: output.CodeForkBackupFailed, Err: err}
	}
	if err := writeHotBackupRecoveryFilesAsDBSU(dbsu, inst.SourceData, inst.DestData, backupLabel); err != nil {
		return &ForkError{Code: output.CodeForkBackupFailed, Err: err}
	}
	if err := forkDBSUCommand(dbsu, []string{"test", "-f", filepath.Join(inst.DestData, "PG_VERSION")}); err != nil {
		return &ForkError{Code: output.CodeForkCopyFailed, Err: err}
	}
	return nil
}

func copyDataDir(dbsu, src, dst string) error {
	if running, pid := forkCheckPostgresRunning(dbsu, dst); running {
		return fmt.Errorf("destination data directory is running (PID: %d): %s", pid, dst)
	}
	commands := [][]string{
		{"rm", "-rf", "--", dst},
		{"cp", "-a", "--reflink=auto", src, dst},
		{"test", "-f", filepath.Join(dst, "PG_VERSION")},
	}
	for _, args := range commands {
		if err := forkDBSUCommand(dbsu, args); err != nil {
			return err
		}
	}
	return nil
}

type backupSession interface {
	Exec(sql string) (string, error)
	Close() error
}

type backupFunctions struct {
	start  string
	stop   string
	legacy bool
}

type copyPhaseError struct {
	Err error
}

func (e copyPhaseError) Error() string { return e.Err.Error() }

func (e copyPhaseError) Unwrap() error { return e.Err }

func runHotBackupCopy(session backupSession, label string, copyFn func() error) (string, error) {
	version, err := backupServerVersion(session)
	if err != nil {
		return "", err
	}
	names := backupFunctionNames(version)
	if _, err := session.Exec(buildBackupStartSQL(label, names)); err != nil {
		return "", err
	}
	copyErr := copyFn()
	backupLabel, stopErr := session.Exec(buildBackupStopSQL(names))
	if copyErr != nil {
		if stopErr != nil {
			return "", copyPhaseError{Err: fmt.Errorf("copy failed: %w; backup stop also failed: %v", copyErr, stopErr)}
		}
		return "", copyPhaseError{Err: copyErr}
	}
	if stopErr != nil {
		return "", stopErr
	}
	if strings.TrimSpace(backupLabel) == "" {
		return "", fmt.Errorf("%s returned empty backup_label", names.stop)
	}
	return backupLabel, nil
}

func writeBackupLabelAsDBSU(dbsu, dataDir, content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("backup_label content is empty")
	}
	if !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return forkWriteFileAsDBSU(filepath.Join(dataDir, "backup_label"), content, dbsu)
}

func writeHotBackupRecoveryFilesAsDBSU(dbsu, sourceData, destData, backupLabel string) error {
	// Refresh the WAL tail written by pg_backup_stop. The initial datadir copy
	// still needs to include the backup start segment; heavy-write sources that
	// may recycle it require a streaming/archive-backed backup workflow.
	if err := copyBackupWALAsDBSU(dbsu, sourceData, destData); err != nil {
		return err
	}
	return writeBackupLabelAsDBSU(dbsu, destData, backupLabel)
}

func copyBackupWALAsDBSU(dbsu, sourceData, destData string) error {
	srcWAL := filepath.Join(sourceData, "pg_wal") + string(os.PathSeparator) + "."
	dstWAL := filepath.Join(destData, "pg_wal") + string(os.PathSeparator)
	return forkDBSUCommand(dbsu, []string{"cp", "-a", "--reflink=auto", srcWAL, dstWAL})
}

func backupServerVersion(session backupSession) (int, error) {
	out, err := session.Exec("SELECT current_setting('server_version_num');")
	if err != nil {
		return 0, err
	}
	version, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		return 0, fmt.Errorf("invalid server_version_num %q: %w", strings.TrimSpace(out), err)
	}
	return version, nil
}

func backupFunctionNames(version int) backupFunctions {
	if version < 150000 {
		return backupFunctions{start: "pg_start_backup", stop: "pg_stop_backup", legacy: true}
	}
	return backupFunctions{start: "pg_backup_start", stop: "pg_backup_stop"}
}

func buildBackupStartSQL(label string, names backupFunctions) string {
	escaped := utils.EscapeSQLString(label)
	if names.legacy {
		return fmt.Sprintf("CHECKPOINT;\nSELECT %s('%s', true, false);\n", names.start, escaped)
	}
	return fmt.Sprintf("CHECKPOINT;\nSELECT %s('%s', fast => true);\n", names.start, escaped)
}

func buildBackupStopSQL(names backupFunctions) string {
	if names.legacy {
		return fmt.Sprintf("SELECT labelfile FROM %s(false, false);\n", names.stop)
	}
	return fmt.Sprintf("SELECT labelfile FROM %s(wait_for_archive => false);\n", names.stop)
}

type psqlBackupSession struct {
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	out     *bufio.Scanner
	errbuf  *bytes.Buffer
	seq     int
	waited  bool
	waitErr error
}

func newPsqlBackupSession(dbsu, psql string, port int) (*psqlBackupSession, error) {
	args := []string{psql, "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-p", fmt.Sprintf("%d", port), "-d", "postgres"}
	cmd, err := utils.BuildDBSUCommand(dbsu, args)
	if err != nil {
		return nil, err
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	errbuf := &bytes.Buffer{}
	cmd.Stderr = errbuf
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 1024), 1024*1024)
	return &psqlBackupSession{cmd: cmd, stdin: stdin, out: scanner, errbuf: errbuf}, nil
}

func (s *psqlBackupSession) Exec(sql string) (string, error) {
	s.seq++
	marker := fmt.Sprintf("__PIG_FORK_SQL_DONE_%d__", s.seq)
	if _, err := fmt.Fprintf(s.stdin, "%s\n\\echo %s\n", strings.TrimSpace(sql), marker); err != nil {
		return "", err
	}
	lines := []string{}
	for s.out.Scan() {
		line := strings.TrimSpace(s.out.Text())
		if line == marker {
			return strings.TrimSpace(strings.Join(lines, "\n")), nil
		}
		if line != "" {
			lines = append(lines, line)
		}
	}
	joined := strings.TrimSpace(strings.Join(lines, "\n"))
	if err := s.out.Err(); err != nil {
		return joined, err
	}
	waitErr := s.wait()
	errText := strings.TrimSpace(s.errbuf.String())
	if waitErr != nil {
		if errText != "" {
			return joined, fmt.Errorf("%w: %s", waitErr, errText)
		}
		return joined, waitErr
	}
	return joined, fmt.Errorf("psql session ended before marker %s", marker)
}

func (s *psqlBackupSession) Close() error {
	if s == nil {
		return nil
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	return s.wait()
}

func (s *psqlBackupSession) wait() error {
	if s.waited {
		return s.waitErr
	}
	s.waitErr = s.cmd.Wait()
	s.waited = true
	return s.waitErr
}

func configureInstance(dbsu, dataDir string, port int) error {
	replslot := filepath.Join(dataDir, "pg_replslot")
	steps := [][]string{
		{"rm", "-f",
			filepath.Join(dataDir, "postmaster.pid"),
			filepath.Join(dataDir, "postmaster.opts"),
			filepath.Join(dataDir, "standby.signal"),
			filepath.Join(dataDir, "recovery.signal"),
		},
		{"rm", "-rf", replslot},
		{"mkdir", "-p", replslot},
		{"touch", filepath.Join(dataDir, "postgresql.auto.conf")},
	}
	for _, args := range steps {
		if err := forkDBSUCommand(dbsu, args); err != nil {
			return err
		}
	}
	// PostgreSQL selects data_directory from the main configuration before
	// loading auto.conf. Pin both files so inherited paths (including those in
	// included configuration) cannot redirect startup back to the source.
	for _, name := range []string{"postgresql.conf", "postgresql.auto.conf"} {
		path := filepath.Join(dataDir, name)
		content, err := forkReadFileAsDBSU(path, dbsu)
		if err != nil {
			return err
		}
		if err := forkWriteFileAsDBSU(path, rewriteForkConfig(content, dataDir, port), dbsu); err != nil {
			return err
		}
	}
	return nil
}

func forkManagedGUCKey(trimmed string) string {
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return ""
	}
	end := strings.IndexAny(trimmed, " \t=")
	if end < 0 {
		return ""
	}
	return strings.ToLower(trimmed[:end])
}

func isForkManagedGUC(key string) bool {
	if strings.HasPrefix(key, "recovery_target") {
		return true
	}
	switch key {
	case "port", "archive_mode", "log_directory", "data_directory",
		"hba_file", "ident_file", "external_pid_file", "restore_command",
		"primary_conninfo", "primary_slot_name":
		return true
	default:
		return false
	}
}

func rewriteForkConfig(content, dataDir string, port int) string {
	lines := []string{}
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || isForkManagedGUC(forkManagedGUCKey(trimmed)) {
			continue
		}
		lines = append(lines, line)
	}
	lines = append(lines,
		fmt.Sprintf("port = %d", port),
		"archive_mode = off",
		"log_directory = 'log'",
	)
	if strings.TrimSpace(dataDir) != "" {
		// Unlike standard SQL literals, PostgreSQL configuration strings always
		// interpret backslash escapes and cannot contain literal line breaks.
		escape := strings.NewReplacer("\\", "\\\\", "'", "''", "\n", "\\n", "\r", "\\r")
		lines = append(lines,
			fmt.Sprintf("data_directory = '%s'", escape.Replace(dataDir)),
			fmt.Sprintf("hba_file = '%s'", escape.Replace(filepath.Join(dataDir, "pg_hba.conf"))),
			fmt.Sprintf("ident_file = '%s'", escape.Replace(filepath.Join(dataDir, "pg_ident.conf"))),
			"external_pid_file = ''",
			"restore_command = ''",
		)
	}
	return strings.Join(lines, "\n") + "\n"
}

func verifyInstance(dbsu string, port int) error {
	pg, err := findPsql(dbsu, 0)
	if err != nil {
		return err
	}
	_, err = utils.DBSUCommandStdout(dbsu, forkPsqlProbeArgs(pg.Psql(), port))
	return err
}

func sourcePortMatchesDataDir(dbsu string, port int, sourceData string) (bool, error) {
	probedDataDir, err := forkProbeSourceDataDir(dbsu, port)
	if err != nil {
		return false, nil
	}
	if !sameDataDirAsDBSU(dbsu, probedDataDir, sourceData) {
		return true, fmt.Errorf("source port %d data directory %s does not match source data directory %s\nHint: pass matching --src-data and --src-port, or omit both to use the default source", port, probedDataDir, sourceData)
	}
	return true, nil
}

func probeSourceDataDir(dbsu string, port int) (string, error) {
	pg, err := findPsql(dbsu, 0)
	if err != nil {
		return "", err
	}
	out, err := forkDBSUCommandOutput(dbsu, []string{pg.Psql(), "-X", "-qAt", "-v", "ON_ERROR_STOP=1", "-p", fmt.Sprintf("%d", port), "-d", "postgres", "-c", "SHOW data_directory"})
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func forkPsqlProbeArgs(psql string, port int) []string {
	return []string{psql, "-X", "-p", fmt.Sprintf("%d", port), "-d", "postgres", "-Atc", "SELECT 1"}
}

func validPort(port int) bool {
	return port >= 1 && port <= 65535
}

func firstFreePortAvoiding(start int, reserved map[int]bool) (int, error) {
	if !validPort(start) {
		return 0, fmt.Errorf("invalid destination port search start %d (must be 1-65535)", start)
	}
	end := min(start+999, 65535)
	for port := start; port <= end; port++ {
		if !reserved[port] && forkPortFree(port) {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no free destination port available in range %d-%d", start, end)
}

func isPortFree(port int) bool {
	if !validPort(port) {
		return false
	}
	listener, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = listener.Close()
	return true
}

func hasPostmasterPID(dbsu, dataDir string) bool {
	_, err := utils.DBSUCommandStdout(dbsu, []string{"cat", filepath.Join(dataDir, "postmaster.pid")})
	return err == nil
}

func sourceUsesExternalWALAsDBSU(dbsu, dataDir string) bool {
	return forkDBSUCommand(dbsu, []string{"test", "-L", filepath.Join(dataDir, "pg_wal")}) == nil
}

func sourceHasTablespacesAsDBSU(dbsu, dataDir string) (bool, string, error) {
	tblspc := filepath.Join(dataDir, "pg_tblspc")
	if err := forkDBSUCommand(dbsu, []string{"test", "-d", tblspc}); err != nil {
		return false, "", nil
	}
	out, err := forkDBSUCommandOutput(dbsu, []string{"find", tblspc, "-mindepth", "1", "-maxdepth", "1", "-print", "-quit"})
	if err != nil {
		return false, "", err
	}
	entry := strings.TrimSpace(out)
	return entry != "", entry, nil
}

func validateForkDataPathsAs(dbsu, src, dst string) (string, string, error) {
	srcPath, err := normalizeDataPath(dbsu, src)
	if err != nil {
		return "", "", err
	}
	dstPath, err := normalizeDataPath(dbsu, dst)
	if err != nil {
		return "", "", err
	}
	dstLiteral, err := cleanAbsPath(dst)
	if err != nil {
		return "", "", err
	}
	if dstLiteral == "/" || dstLiteral == "/pg" || dstPath == "/" || dstPath == "/pg" {
		return "", "", fmt.Errorf("unsafe destination data directory: %s", dst)
	}
	if srcPath == dstPath {
		return "", "", fmt.Errorf("source and destination data directories must differ: %s", srcPath)
	}
	if pathContains(dstPath, srcPath) {
		return "", "", fmt.Errorf("destination data directory must not be a parent of source data directory: %s", dstPath)
	}
	if pathContains(srcPath, dstPath) {
		return "", "", fmt.Errorf("destination data directory must not be inside source data directory: %s", dstPath)
	}
	return srcPath, dstPath, nil
}

func normalizeDataPath(dbsu, path string) (string, error) {
	cleaned, err := cleanAbsPath(path)
	if err != nil {
		return "", err
	}
	parent := cleaned
	suffix := []string{}
	for {
		resolved, err := filepath.EvalSymlinks(parent)
		if err == nil {
			for i := len(suffix) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, suffix[i])
			}
			return filepath.Clean(resolved), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			if errors.Is(err, os.ErrPermission) && dbsu != "" && !utils.IsDBSU(dbsu) {
				// Resolve through the same identity that will read/copy the data.
				// Never fall back to the unresolved lexical path on failure.
				resolved, resolveErr := utils.DBSUCommandStdout(dbsu, []string{"sh", "-c", `if [ -L "$1" ] && [ ! -e "$1" ]; then exit 1; fi; readlink -f -- "$1"`, "fork-path", cleaned})
				if resolveErr == nil && filepath.IsAbs(strings.TrimSpace(resolved)) {
					return filepath.Clean(strings.TrimSpace(resolved)), nil
				}
			}
			return "", fmt.Errorf("cannot resolve data path %s: %w", parent, err)
		}
		if info, err := os.Lstat(parent); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("cannot resolve symlink data path: %s", parent)
		}
		next := filepath.Dir(parent)
		if next == parent {
			return cleaned, nil
		}
		suffix = append(suffix, filepath.Base(parent))
		parent = next
	}
}

func cleanAbsPath(path string) (string, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return "", fmt.Errorf("data directory path is required")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func pathContains(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	if err != nil || rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func detectCoWForMount(mount, fs string, allowAPFS bool) CloneMode {
	switch strings.ToLower(fs) {
	case "xfs":
		if xfsReflinkEnabled(mount) {
			return CloneModeCOW
		}
		return CloneModeCopy
	case "btrfs", "bcachefs", "ocfs2":
		return CloneModeCOW
	case "apfs":
		if allowAPFS {
			return CloneModeCOW
		}
		return CloneModeCopy
	default:
		return CloneModeCopy
	}
}

func detectCloneModeAs(dbsu, src, dst string) (CloneMode, string) {
	dstParent := existingParentAs(dbsu, filepath.Dir(dst))
	srcMount, srcFS := dfMountAndFSAs(dbsu, src)
	dstMount, _ := dfMountAndFSAs(dbsu, dstParent)
	logrus.Debugf("fork clone mode probe: src=%s dst=%s dstParent=%s srcMount=%s srcFS=%s dstMount=%s", src, dst, dstParent, srcMount, srcFS, dstMount)
	if srcMount == "" || dstMount == "" || srcMount != dstMount {
		return CloneModeCopy, srcFS
	}
	return detectCoWForMount(srcMount, srcFS, false), srcFS
}

func xfsReflinkEnabled(mount string) bool {
	for _, bin := range []string{"xfs_info", "/usr/sbin/xfs_info", "/sbin/xfs_info"} {
		out, err := xfsInfoOutput(bin, mount)
		if err == nil {
			logrus.Debugf("xfs reflink probe: bin=%s mount=%s reflink=%v", bin, mount, strings.Contains(string(out), "reflink=1"))
			return strings.Contains(string(out), "reflink=1")
		}
		logrus.Debugf("xfs reflink probe failed: bin=%s mount=%s err=%v", bin, mount, err)
	}
	return false
}

func existingParentAs(dbsu, path string) string {
	candidate, err := cleanAbsPath(path)
	if err != nil {
		return "/"
	}
	for candidate != "" && candidate != "." && candidate != "/" {
		if _, err := forkDBSUCommandOutput(dbsu, []string{"test", "-d", candidate}); err == nil {
			return candidate
		}
		candidate = filepath.Dir(candidate)
	}
	return "/"
}
