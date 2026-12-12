/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Package postgres provides PostgreSQL server management functionality.
This package handles pg_ctl operations, log management, connection management,
and database maintenance tasks.
*/
package postgres

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"pig/cli/ext"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

var postgresDBSUCommandOutput = utils.DBSUCommandStdout

// ============================================================================
// Default Constants
// ============================================================================

const (
	// DefaultPgData is the default PostgreSQL data directory
	DefaultPgData = "/pg/data"

	// DefaultLogDir is the default PostgreSQL csvlog directory
	// PostgreSQL runtime logs (csvlog) are stored here
	// Note: In Pigsty, the log directory is /pg/log/postgres (not "postgresql")
	DefaultLogDir = "/pg/log/postgres"

	// DefaultTimeout is the default pg_ctl timeout in seconds
	DefaultTimeout = 60

	// DefaultStopMode is the default shutdown mode for pg_ctl stop
	DefaultStopMode = "fast"

	// DefaultEncoding is the default database encoding for initdb
	DefaultEncoding = "UTF8"

	// DefaultLocale is the default locale for initdb
	DefaultLocale = "C"

	// DefaultSystemdService is the default systemd service name
	// Note: In Pigsty, the service name is "postgres" (not "postgresql")
	DefaultSystemdService = "postgres"
)

// ============================================================================
// Configuration (set by cmd layer via flags)
// ============================================================================

// Config holds the runtime configuration for postgres commands
type Config struct {
	PgVersion  int    // PostgreSQL major version
	ServerPath string // optional pin, matched only against discovered server tools
	PgData     string // Data directory
	DbSU       string // Database superuser
	LogDir     string // Log directory (for log commands)
}

// DefaultConfig returns a Config with default values
func DefaultConfig() *Config {
	return &Config{
		PgData: DefaultPgData,
	}
}

// ============================================================================
// Core Helper Functions
// ============================================================================

// GetPgData returns data directory from config or default
func GetPgData(cfg *Config) string {
	if cfg != nil && cfg.PgData != "" {
		return cfg.PgData
	}
	return DefaultPgData
}

// GetLogDir returns log directory from config or default
func GetLogDir(cfg *Config) string {
	if cfg != nil && cfg.LogDir != "" {
		return cfg.LogDir
	}
	return DefaultLogDir
}

// GetTimeout returns timeout: value > $PGCTLTIMEOUT > default
func GetTimeout(value int) int {
	if value > 0 {
		return value
	}
	if env := os.Getenv("PGCTLTIMEOUT"); env != "" {
		if t, err := strconv.Atoi(env); err == nil && t > 0 {
			return t
		}
	}
	return DefaultTimeout
}

// GetDbSU returns the database superuser
func GetDbSU(cfg *Config) string {
	if cfg != nil && cfg.DbSU != "" {
		return utils.GetDBSU(cfg.DbSU)
	}
	return utils.GetDBSU("")
}

// ErrServerInstall distinguishes tool selection failures from a running server
// that did not respond to a shutdown request.
var ErrServerInstall = errors.New("cannot select PostgreSQL server tools")

var errRestartOptions = fmt.Errorf("%w: restart requires a readable postmaster.opts with one newline-terminated line (at most 1 MiB)", ErrServerInstall)

// GetPgInstall selects the server tools for an existing instance.
func GetPgInstall(cfg *Config) (*ext.PostgresInstall, error) {
	return getPgInstall(cfg, false)
}

func getPgInstall(cfg *Config, reuseOptions bool) (*ext.PostgresInstall, error) {
	major, err := ReadPgVersionAsDBSU(GetDbSU(cfg), GetPgData(cfg))
	if err != nil || major <= 0 {
		return nil, fmt.Errorf("%w: cannot read PG_VERSION in %s", ErrServerInstall, GetPgData(cfg))
	}
	if cfg != nil && cfg.PgVersion != 0 && cfg.PgVersion != major {
		return nil, fmt.Errorf("%w: PG_VERSION is %d, expected %d", ErrServerInstall, major, cfg.PgVersion)
	}
	return selectServer(cfg, major, reuseOptions)
}

type ctlRequirements struct {
	start        bool
	reuseOptions bool
}

func restartRequirements(opts *RestartOptions) ctlRequirements {
	return ctlRequirements{start: true, reuseOptions: opts == nil || opts.Options == ""}
}

func getPgCtlInstall(cfg *Config, req ctlRequirements) (*ext.PostgresInstall, error) {
	pg, err := getPgInstall(cfg, req.reuseOptions)
	if err != nil {
		return nil, err
	}
	return pg, checkPgCtl(cfg, pg, req.start)
}

func executableAsDBSU(dbsu, tool string) bool {
	return filepath.IsAbs(tool) && utils.DBSUCommandQuiet(dbsu, []string{"sh", "-c", `test -f "$1" && test -x "$1"`, "sh", tool}) == nil
}

func checkPgCtl(cfg *Config, pg *ext.PostgresInstall, start bool) error {
	tools := []string{pg.PgCtl()}
	if start {
		tools = append(tools, filepath.Join(pg.BinPath, "postgres"))
	}
	for _, tool := range tools {
		if !executableAsDBSU(GetDbSU(cfg), tool) {
			return fmt.Errorf("%w: %s is not executable for PostgreSQL %d", ErrServerInstall, filepath.Base(tool), pg.MajorVersion)
		}
	}
	return nil
}

// BindServer validates server tools before an orchestrator changes PGDATA. An empty
// restore target has no PG_VERSION yet and needs a verified backup major.
func BindServer(cfg *Config, emptyTargetMajor int, start bool) error {
	if cfg == nil {
		return fmt.Errorf("%w: missing target", ErrServerInstall)
	}
	var pg *ext.PostgresInstall
	var err error
	if emptyTargetMajor > 0 {
		pg, err = selectServer(cfg, emptyTargetMajor, false)
	} else {
		pg, err = GetPgInstall(cfg)
	}
	if err != nil {
		return err
	}
	if err := checkPgCtl(cfg, pg, start); err != nil {
		return err
	}
	cfg.PgVersion, cfg.ServerPath = pg.MajorVersion, serverIdentity(pg)
	return nil
}

// Remember the physical installation across changes to a link such as /usr/pgsql.
func serverIdentity(pg *ext.PostgresInstall) string {
	path := filepath.Join(pg.BinPath, "postgres")
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

func selectServer(cfg *Config, major int, reuseOptions bool) (*ext.PostgresInstall, error) {
	preferred, err := ext.FindPostgres(major)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrServerInstall, err)
	}
	candidates := []*ext.PostgresInstall{preferred}
	for _, pg := range ext.PathMap {
		if pg.MajorVersion == major && pg.BinPath != preferred.BinPath {
			candidates = append(candidates, pg)
		}
	}
	recorded, err := recordedServer(GetDbSU(cfg), GetPgData(cfg), reuseOptions)
	if err != nil {
		return nil, err
	}
	pin := ""
	if cfg != nil {
		pin = cfg.ServerPath
	}
	for _, pg := range candidates {
		if len(candidates) > 1 && recorded == "" && pin == "" {
			break
		}
		server := filepath.Join(pg.BinPath, "postgres")
		if filepath.IsAbs(server) && matchesServer(recorded, server) && matchesServer(pin, server) {
			return pg, nil
		}
	}
	if len(candidates) > 1 {
		return nil, fmt.Errorf("%w: multiple PostgreSQL %d installations match %s. Cannot identify the server from postmaster.opts. Use the owning installation's tools", ErrServerInstall, major, GetPgData(cfg))
	}
	return nil, fmt.Errorf("%w: PostgreSQL %d installation does not match the server recorded for %s", ErrServerInstall, major, GetPgData(cfg))
}

func matchesServer(recorded, server string) bool {
	if recorded == "" || recorded == server {
		return true
	}
	if !filepath.IsAbs(recorded) {
		return false
	}
	actual, err := filepath.EvalSymlinks(recorded)
	expected, otherErr := filepath.EvalSymlinks(server)
	return err == nil && otherErr == nil && actual == expected
}

// The recorded path is evidence only. Never execute it or echo options.
// Distinguish an absent file from an unreadable or malformed one.
func recordedServer(dbsu, dir string, reuseOptions bool) (string, error) {
	const read = `if [ ! -e "$1" ] && [ ! -L "$1" ]; then exit 0; fi
[ -f "$1" ] && [ -s "$1" ] && head -c "$2" < "$1"`
	limit := 8192 // only the executable prefix is used for ownership checks
	if reuseOptions {
		// pg_ctl restart reads its one newline-terminated record AFTER stopping.
		// Read one extra byte so a truncated prefix can never pass as a full file.
		limit = (1 << 20) + 1
	}
	opts, err := utils.DBSUCommandStdout(dbsu, []string{"sh", "-c", read, "sh", filepath.Join(dir, "postmaster.opts"), strconv.Itoa(limit)})
	if reuseOptions {
		line, complete := strings.CutSuffix(opts, "\n")
		if err != nil || !complete || line == "" || len(opts) >= limit || strings.ContainsAny(line, "\r\n\x00") {
			return "", errRestartOptions
		}
	}
	if err != nil {
		return "", fmt.Errorf("%w: cannot read postmaster.opts in %s", ErrServerInstall, dir)
	}
	if opts == "" {
		return "", nil
	}
	server, _, _ := strings.Cut(strings.TrimSuffix(opts, "\n"), ` "`)
	if !filepath.IsAbs(server) || strings.ContainsAny(server, "\n\r\x00") {
		return "", fmt.Errorf("%w: invalid postmaster.opts in %s", ErrServerInstall, dir)
	}
	if filepath.Base(server) != "postgres" {
		// A binary alias (for example postmaster) must resolve to postgres.
		resolved, err := filepath.EvalSymlinks(server)
		if err != nil || filepath.Base(resolved) != "postgres" {
			return "", fmt.Errorf("%w: invalid postmaster.opts in %s", ErrServerInstall, dir)
		}
		server = resolved
	}
	return server, nil
}

// GetPgClient selects a usable psql without changing the server selection.
func GetPgClient(cfg *Config) (*ext.PostgresInstall, error) {
	return findPsql(GetDbSU(cfg), clientMajor(cfg))
}

// An active pg_config can belong to a development-only prefix. Keep its
// metadata for discovery, but never switch majors to find a missing client.
func findPsql(dbsu string, major int) (*ext.PostgresInstall, error) {
	preferred, err := ext.FindPostgres(major)
	if err != nil {
		return nil, err
	}
	if executableAsDBSU(dbsu, preferred.Psql()) {
		return preferred, nil
	}
	for _, path := range slices.Sorted(maps.Keys(ext.PathMap)) {
		pg := ext.PathMap[path]
		if pg.MajorVersion == preferred.MajorVersion && pg.BinPath != preferred.BinPath && executableAsDBSU(dbsu, pg.Psql()) {
			return pg, nil
		}
	}
	return nil, fmt.Errorf("no executable psql for PostgreSQL %d", preferred.MajorVersion)
}

func clientMajor(cfg *Config) int {
	ver := 0
	if cfg != nil {
		ver = cfg.PgVersion
	}
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)
	if ver == 0 && dataDir != "" {
		if v, err := ReadPgVersionAsDBSU(dbsu, dataDir); err == nil {
			ver = v
			logrus.Debugf("inferred PostgreSQL %d from %s", ver, dataDir)
		}
	}
	return ver
}

// ReadPgVersionAsDBSU reads major version from PG_VERSION file as database superuser
func ReadPgVersionAsDBSU(dbsu, dataDir string) (int, error) {
	pgVersionFile := filepath.Join(dataDir, "PG_VERSION")
	output, err := utils.DBSUCommandStdout(dbsu, []string{"cat", pgVersionFile})
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(output))
}

// CheckDataDirAsDBSU checks data directory state as the database superuser.
// This is necessary when the current user may not have permission to read the data directory.
// Returns (exists, initialized bool) where:
//   - exists: true if directory exists
//   - initialized: true if PG_VERSION file exists (indicating initialized database)
func CheckDataDirAsDBSU(dbsu, dataDir string) (exists, initialized bool) {
	// Use test command to check directory and file existence as dbsu
	// test -d checks if directory exists
	if _, err := utils.DBSUCommandStdout(dbsu, []string{"test", "-d", dataDir}); err != nil {
		return false, false // directory doesn't exist
	}

	// test -f checks if PG_VERSION file exists
	if _, err := utils.DBSUCommandStdout(dbsu, []string{"test", "-f", filepath.Join(dataDir, "PG_VERSION")}); err != nil {
		return true, false // directory exists but not initialized
	}

	return true, true
}

// CheckPostgresRunningAsDBSU checks if PostgreSQL is running as the database superuser.
// A failed probe conservatively returns (true, 0): callers must not infer that
// destructive work is safe, or use an unverified PID for signalling.
func CheckPostgresRunningAsDBSU(dbsu, dataDir string) (bool, int) {
	running, pid, _, err := checkPostgresRunningAsDBSUWithError(dbsu, dataDir)
	if err != nil {
		logrus.Debugf("cannot determine PostgreSQL running state: %v", err)
		return true, 0
	}
	return running, pid
}

func postmasterPIDMatchesDataDirAsDBSU(dbsu, pidContent, dataDir string) bool {
	pidDataDir := postmasterPIDDataDir(pidContent)
	if pidDataDir == "" {
		return true
	}
	if filepath.Clean(pidDataDir) == filepath.Clean(dataDir) {
		return true
	}
	pidResolved, pidErr := resolvePathAsDBSU(dbsu, pidDataDir)
	dataResolved, dataErr := resolvePathAsDBSU(dbsu, dataDir)
	if pidErr == nil && dataErr == nil && pidResolved != "" && dataResolved != "" {
		return filepath.Clean(pidResolved) == filepath.Clean(dataResolved)
	}
	return false
}

func postmasterPIDDataDir(pidContent string) string {
	lines := strings.Split(pidContent, "\n")
	if len(lines) < 2 {
		return ""
	}
	return strings.TrimSpace(lines[1])
}

func resolvePathAsDBSU(dbsu, path string) (string, error) {
	out, err := postgresDBSUCommandOutput(dbsu, []string{"readlink", "-f", path})
	return strings.TrimSpace(out), err
}

// ============================================================================
// Output Helpers
// ============================================================================

// RunCommandQuiet runs a command as DBSU and prints output, but does not
// propagate command failures to its diagnostic caller.
func RunCommandQuiet(dbsu string, args []string) {
	output, _ := utils.DBSUCommandOutput(dbsu, args)
	if len(output) > 0 {
		fmt.Print(output)
	}
}

// FormatSize formats bytes into human-readable format
func FormatSize(bytes int64) string {
	const unit = 1024
	if bytes < unit {
		return fmt.Sprintf("%d B", bytes)
	}
	div, exp := int64(unit), 0
	for n := bytes / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(bytes)/float64(div), "KMGTPE"[exp])
}
