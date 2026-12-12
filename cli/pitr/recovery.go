package pitr

import (
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"pig/cli/pgbackrest"
	"pig/cli/postgres"
	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

func stopPatroniTo(w, childOutput io.Writer) *PITRError {
	fmt.Fprintf(w, "\n%s=== Stopping Patroni Service ===%s\n", utils.ColorBold, utils.ColorReset)

	if err := utils.RunSystemctlTo("stop", "patroni", childOutput); err != nil {
		return &PITRError{Code: output.CodePITRStopFailed, Err: fmt.Errorf("failed to stop patroni service: %w", err)}
	}

	fmt.Fprintf(w, "%sPatroni service stopped.%s\n", utils.ColorGreen, utils.ColorReset)
	return nil
}

func (state *SystemState) serverConfig() *postgres.Config {
	cfg := state.server
	cfg.PgData, cfg.DbSU = state.DataDir, state.DbSU
	return &cfg
}

func ensurePostgresStoppedTo(w io.Writer, state *SystemState, opts *Options, patroniWasStopped bool) *PITRError {
	fmt.Fprintf(w, "\n%s=== Ensuring PostgreSQL is Stopped ===%s\n", utils.ColorBold, utils.ColorReset)

	// If Patroni was actually stopped, wait a bit for PG to stop automatically
	if patroniWasStopped {
		fmt.Fprintf(w, "Waiting for PostgreSQL to stop (Patroni shutdown)...\n")
		for i := 0; i < pgStopCheckCount; i++ {
			pitrSleep(pgStopWaitTime)
			running, _ := pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
			if !running {
				fmt.Fprintf(w, "%sPostgreSQL stopped automatically.%s\n", utils.ColorGreen, utils.ColorReset)
				return nil
			}
			fmt.Fprintf(w, "  Still running, waiting... (%d/%d)\n", i+1, pgStopCheckCount)
		}
		fmt.Fprintf(w, "PostgreSQL did not stop automatically, proceeding to stop manually.\n")
	}

	// Check if already stopped
	running, pid := pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
	if !running {
		fmt.Fprintf(w, "%sPostgreSQL is not running.%s\n", utils.ColorGreen, utils.ColorReset)
		return nil
	}

	if pid <= 0 {
		return &PITRError{Code: output.CodePITRStopFailed, Err: fmt.Errorf("cannot determine PID or PostgreSQL running state; manual intervention required")}
	}

	// Try pg_ctl stop with exponential backoff
	fmt.Fprintf(w, "Stopping PostgreSQL (PID: %d)...\n", pid)

	pgConfig := state.serverConfig()

	retryDelay := initialRetryDelay
	for attempt := 1; attempt <= maxStopRetries; attempt++ {
		stopOpts := &postgres.StopOptions{
			Output:  opts.childOutput(),
			Mode:    "fast",
			Timeout: 30,
		}

		logrus.Debugf("Stop attempt %d/%d with mode=fast", attempt, maxStopRetries)
		if err := pitrStopPostgres(pgConfig, stopOpts); errors.Is(err, postgres.ErrServerInstall) {
			return &PITRError{Code: output.CodePITRStopFailed, Err: err}
		} else if err == nil {
			running, _ := pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
			if !running {
				fmt.Fprintf(w, "%sPostgreSQL stopped successfully.%s\n", utils.ColorGreen, utils.ColorReset)
				return nil
			}
		}

		if attempt < maxStopRetries {
			fmt.Fprintf(w, "  Stop attempt %d failed, retrying in %v...\n", attempt, retryDelay)
			pitrSleep(retryDelay)
			retryDelay *= 2 // Exponential backoff
		}
	}

	if !shouldEscalateStop(opts) {
		return &PITRError{Code: output.CodePITRPgRunning, Err: fmt.Errorf("postgresql did not stop with fast mode; rerun with --force-stop to allow immediate shutdown and kill fallback")}
	}

	// All retries failed, try immediate mode
	fmt.Fprintf(w, "%sGraceful stop failed, trying immediate mode...%s\n", utils.ColorYellow, utils.ColorReset)
	stopOpts := &postgres.StopOptions{
		Output:  opts.childOutput(),
		Mode:    "immediate",
		Timeout: 30,
	}
	if err := pitrStopPostgres(pgConfig, stopOpts); errors.Is(err, postgres.ErrServerInstall) {
		return &PITRError{Code: output.CodePITRStopFailed, Err: err}
	} else if err == nil {
		running, _ := pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
		if !running {
			fmt.Fprintf(w, "%sPostgreSQL stopped (immediate mode).%s\n", utils.ColorGreen, utils.ColorReset)
			return nil
		}
	}

	// Last resort: kill -9
	fmt.Fprintf(w, "%sImmediate mode failed, using kill -9...%s\n", utils.ColorRed, utils.ColorReset)
	running, pid = pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
	if running && pid > 0 {
		if err := killProcess(state.DbSU, pid, opts.childOutput()); err != nil {
			return &PITRError{Code: output.CodePITRStopFailed, Err: fmt.Errorf("failed to kill PostgreSQL process (PID: %d): %w", pid, opts.commandError(err))}
		}

		// Wait a moment and verify
		pitrSleep(2 * time.Second)
		running, _ = pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
		if running {
			return &PITRError{Code: output.CodePITRPgRunning, Err: fmt.Errorf("postgresql still running after kill -9, manual intervention required")}
		}
		fmt.Fprintf(w, "%sPostgreSQL killed (SIGKILL).%s\n", utils.ColorYellow, utils.ColorReset)
	} else if running {
		return &PITRError{Code: output.CodePITRStopFailed, Err: fmt.Errorf("postgresql is still running but cannot determine PID; manual intervention required")}
	}

	return nil
}

func shouldEscalateStop(opts *Options) bool {
	return opts != nil && opts.ForceStop
}

// killProcess sends SIGKILL to a process as DBSU.
func killProcess(dbsu string, pid int, w io.Writer) error {
	args := []string{"kill", "-9", strconv.Itoa(pid)}
	utils.PrintHintTo(w, args)
	return utils.DBSUCommandTo(dbsu, args, w)
}

func executeRestoreTo(w io.Writer, state *SystemState, opts *Options) *PITRError {
	fmt.Fprintf(w, "\n%s=== Executing pgBackRest Restore ===%s\n", utils.ColorBold, utils.ColorReset)

	pbConfig := state.PBConfig
	if pbConfig == nil {
		pbConfig = pgbackrestConfigFromPITR(opts)
		pbConfig.DbSU = state.DbSU
	}

	restoreOpts := restoreOptionsFromPITR(opts)
	restoreOpts.DataDir = state.DataDir
	restoreOpts.Yes = true // Skip confirmation (already confirmed in PITR)

	if err := pitrRestore(pbConfig, restoreOpts); err != nil {
		fmt.Fprintf(w, "\n%sERROR: pgBackRest restore failed: %v%s\n", utils.ColorRed, err, utils.ColorReset)
		fmt.Fprintf(w, "\nCheck pgBackRest logs:\n")
		fmt.Fprintf(w, "  pig pb log show\n")
		fmt.Fprintf(w, "  tail -100 /pg/log/pgbackrest/*.log\n")
		code := classifyRestoreError(err)
		err = opts.commandError(err)
		if code == output.CodePITRNoBackup {
			return &PITRError{Code: code, Err: fmt.Errorf("backup not found: %w", err)}
		}
		return &PITRError{Code: code, Err: fmt.Errorf("pgbackrest restore failed: %w", err)}
	}

	fmt.Fprintf(w, "%spgBackRest restore completed successfully.%s\n", utils.ColorGreen, utils.ColorReset)
	return nil
}

func restoreOptionsFromPITR(opts *Options) *pgbackrest.RestoreOptions {
	return &pgbackrest.RestoreOptions{
		Default:        opts.Default,
		Immediate:      opts.Immediate,
		Time:           opts.Time,
		Name:           opts.Name,
		LSN:            opts.LSN,
		XID:            opts.XID,
		Set:            opts.Set,
		DataDir:        opts.DataDir,
		Exclusive:      opts.Exclusive,
		TargetAction:   opts.TargetAction,
		TargetTimeline: opts.TargetTimeline,
		ExtraArgs:      append([]string(nil), opts.ExtraArgs...),
		SuppressHints:  true,
		Output:         opts.childOutput(),
	}
}

func classifyRestoreError(err error) int {
	if err == nil {
		return output.CodePITRRestoreFailed
	}
	if pgbackrest.IsBackupNotFoundError(err.Error()) {
		return output.CodePITRNoBackup
	}
	return output.CodePITRRestoreFailed
}

// Native diagnostics can distinguish a missing backup, but their contents must
// not be copied into a structured result after that classification.
func (opts *Options) commandError(err error) error {
	var exit *exec.ExitError
	if opts != nil && opts.Quiet && errors.As(err, &exit) {
		return exit
	}
	return err
}

func startPostgresTo(w io.Writer, state *SystemState, opts *Options) *PITRError {
	fmt.Fprintf(w, "\n%s=== Starting PostgreSQL ===%s\n", utils.ColorBold, utils.ColorReset)

	pgConfig := state.serverConfig()
	timeout := recoveryWaitTimeout(opts)

	startOpts := &postgres.StartOptions{
		Output:  opts.childOutput(),
		Timeout: int(timeout.Seconds()), // Recovery may take time
	}

	if err := pitrStartPostgres(pgConfig, startOpts); err != nil {
		fmt.Fprintf(w, "\n%sERROR: Failed to start PostgreSQL: %v%s\n", utils.ColorRed, err, utils.ColorReset)
		fmt.Fprintf(w, "\nCheck PostgreSQL logs:\n")
		fmt.Fprintf(w, "  %s\n", postgresLogInspectAction(state.DataDir, state.SideRestore).Command)
		if !state.SideRestore && isDefaultManagedDataDir(state.DataDir) {
			fmt.Fprintf(w, "  tail -100 /pg/log/postgres/*.csv\n")
		}
		return &PITRError{Code: output.CodePITRStartFailed, Err: fmt.Errorf("failed to start postgresql: %w", opts.commandError(err))}
	}

	// Verify running
	running, pid := postgres.CheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
	if !running || pid <= 0 {
		return &PITRError{Code: output.CodePITRStartFailed, Err: fmt.Errorf("postgresql failed to start after restore")}
	}

	if shouldWaitForRecoveryComplete(opts) {
		fmt.Fprintf(w, "Waiting for PostgreSQL recovery to complete...\n")
		if err := waitForRecoveryComplete(state, timeout); err != nil {
			return &PITRError{Code: output.CodePITRStartFailed, Err: err}
		}
		fmt.Fprintf(w, "%sPostgreSQL recovery completed; instance is primary.%s\n", utils.ColorGreen, utils.ColorReset)
	}

	fmt.Fprintf(w, "%sPostgreSQL started successfully (PID: %d).%s\n", utils.ColorGreen, pid, utils.ColorReset)
	return nil
}

func shouldWaitForRecoveryComplete(opts *Options) bool {
	return opts != nil && (opts.Default || opts.TargetAction == "promote")
}

func recoveryWaitTimeout(opts *Options) time.Duration {
	if opts != nil && opts.Timeout > 0 {
		return time.Duration(opts.Timeout) * time.Second
	}
	return pgRecoveryWaitTimeout
}

func waitForRecoveryComplete(state *SystemState, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var lastErr error

	for {
		inRecovery, err := pitrQueryRecoveryState(state)
		if err == nil {
			if !inRecovery {
				return nil
			}
			lastErr = nil
		} else {
			lastErr = err
		}

		if !time.Now().Before(deadline) {
			if lastErr != nil {
				return fmt.Errorf("postgresql still in recovery after %s (last check failed: %w)", timeout, lastErr)
			}
			return fmt.Errorf("postgresql still in recovery after %s", timeout)
		}

		pitrSleep(pgRecoveryWaitTime)
	}
}

func queryRecoveryState(state *SystemState) (bool, error) {
	out, err := queryInstanceValue(state, "pg_is_in_recovery()")
	if err != nil {
		return false, fmt.Errorf("query pg_is_in_recovery(): %w", err)
	}

	switch strings.TrimSpace(out) {
	case "t":
		return true, nil
	case "f":
		return false, nil
	default:
		return false, errors.New("unexpected pg_is_in_recovery() result")
	}
}

func collectPostRestoreState(state *SystemState, postgresStarted bool) *PostRestoreState {
	post := &PostRestoreState{
		Queried:       true,
		PatroniActive: utils.IsServiceActive("patroni"),
	}
	if state == nil {
		post.Error = "system state is nil"
		post.QuerySkippedReason = "system state is nil"
		return post
	}

	running, pid := pitrCheckPostgresRunningAsDBSU(state.DbSU, state.DataDir)
	if running && pid <= 0 {
		post.Error = "cannot determine PostgreSQL running state"
		post.QuerySkippedReason = post.Error
		return post
	}
	post.Running = running
	if !running {
		post.QuerySkippedReason = "postgresql is not running"
		return post
	}
	if !postgresStarted {
		post.QuerySkippedReason = "postgresql was not started by PITR"
		return post
	}

	queried, err := pitrQueryPostRestoreState(state)
	if err != nil {
		post.Error = err.Error()
		return post
	}
	if queried == nil {
		post.Error = "post-restore query returned nil state"
		return post
	}
	queried.PatroniActive = post.PatroniActive
	return queried
}

func queryPostRestoreState(state *SystemState) (*PostRestoreState, error) {
	inRecovery, err := queryRecoveryState(state)
	if err != nil {
		return nil, err
	}

	out, err := queryInstanceValue(state, "CASE WHEN pg_is_in_recovery() THEN pg_last_wal_replay_lsn()::text ELSE pg_current_wal_lsn()::text END")
	if err != nil {
		return nil, fmt.Errorf("query current/replay lsn: %w", err)
	}

	post := &PostRestoreState{
		Queried:    true,
		SQLQueried: true,
		Running:    true,
		InRecovery: &inRecovery,
		CurrentLSN: strings.TrimSpace(out),
	}
	if pg, err := postgres.GetPgInstall(state.serverConfig()); err == nil {
		if timeline, err := queryTimelineID(state, pg.PgControldata()); err == nil {
			post.TimelineID = timeline
		}
	}
	return post, nil
}

// Check the directory in the same row as each recovery value. A separate
// probe would say nothing about the next connection after a socket change.
func queryInstanceValue(state *SystemState, expression string) (string, error) {
	out, err := runBoundPsqlQuery(state, "SELECT current_setting('data_directory'), "+expression)
	if err != nil {
		return "", err
	}
	row := strings.TrimSuffix(out, "\n")
	dir, value, ok := strings.Cut(row, "\t")
	if !ok || strings.ContainsAny(row, "\r\n") || strings.Contains(value, "\t") {
		return "", errors.New("invalid PostgreSQL instance query response")
	}
	if same, err := utils.SamePathAsDBSU(state.DbSU, dir, state.DataDir); err != nil || !same {
		return "", errors.New("connected PostgreSQL instance does not match the restore target")
	}
	return value, nil
}

func runBoundPsqlQuery(state *SystemState, sql string) (string, error) {
	if state == nil {
		return "", fmt.Errorf("system state is nil")
	}
	info, err := postgres.ReadPostmasterPidInfoAsDBSU(state.DbSU, state.DataDir)
	if err != nil {
		return "", fmt.Errorf("read postmaster connection info: %w", err)
	}

	if !info.HasLocalSocket() {
		return "", fmt.Errorf("cannot identify a single local PostgreSQL socket directory")
	}
	pg, err := pitrGetPgClient(state.serverConfig())
	if err != nil {
		return "", fmt.Errorf("find postgresql install: %w", err)
	}

	args := []string{
		pg.Psql(),
		"-X",
		"-qAt",
		"-F", "\t",
		"-w",
		"-v", "ON_ERROR_STOP=1",
		"-p", strconv.Itoa(info.Port),
		"-h", info.SocketDir,
		"-d", "postgres",
		"-c", sql,
	}
	return pitrDBSUCommandOutput(state.DbSU, postgres.LocalClientCommand(args))
}

func queryTimelineID(state *SystemState, pgControlData string) (string, error) {
	if state == nil {
		return "", fmt.Errorf("system state is nil")
	}
	out, err := pitrDBSUCommandOutput(state.DbSU, []string{pgControlData, "-D", state.DataDir})
	if err != nil {
		return "", err
	}
	control := postgres.ParsePgControlData(out)
	if tl := strings.TrimSpace(control.Fields["Latest checkpoint's TimeLineID"]); tl != "" {
		return tl, nil
	}
	return "", fmt.Errorf("timeline id not found in pg_controldata")
}
