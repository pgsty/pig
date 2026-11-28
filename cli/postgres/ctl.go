/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

pg_ctl operations: init, start, stop, restart, reload, status, promote
*/
package postgres

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

// ============================================================================
// InitOptions for pg init command
// ============================================================================

// InitOptions contains options for InitDB
type InitOptions struct {
	Encoding        string
	Locale          string
	Checksum        bool
	NoDataChecksums bool
	Force           bool // Force init, remove existing data directory (DANGEROUS)
	Yes             bool // Explicit permission to overwrite an initialized directory
	ExtraArgs       []string
}

// These native switches and plain authentication methods carry no configuration
// values. Absolute WAL and password-file paths are also safe to replay.
var publicInitDBSwitch = regexp.MustCompile(`^(--[a-z][a-z0-9-]*|-[dgNnW]|--auth(-local|-host)?=[a-z][a-z0-9-]*)$`)

func (o *InitOptions) hasPrivateArgs() bool {
	if o != nil {
		for _, arg := range o.ExtraArgs {
			if !publicInitDBSwitch.MatchString(arg) && !strings.HasPrefix(arg, "--waldir=/") && !strings.HasPrefix(arg, "--pwfile=/") {
				return true
			}
		}
	}
	return false
}

// InitDBSettings describes the effective initdb policy selected by pig pg init.
type InitDBSettings struct {
	Encoding       string
	LocaleProvider string
	Locale         string
	DataChecksums  bool
	Warnings       []string
}

// ErrInitConfirmationRequired lets interactive callers collect consent and retry.
var ErrInitConfirmationRequired = errors.New("pg init --force requires explicit confirmation")

type initDBOperation struct {
	dbsu, dataDir        string
	createDir, overwrite bool
	privateArgs          bool
	args                 []string
	version              int
	settings             InitDBSettings
}

func prepareInitDB(cfg *Config, opts *InitOptions) (*initDBOperation, *output.Result) {
	dataDir, dbsu := GetPgData(cfg), GetDbSU(cfg)
	fail := func(code int, message, detail string) (*initDBOperation, *output.Result) {
		return nil, output.Fail(code, message).WithData(&PgInitResultData{DataDir: dataDir}).WithDetail(detail)
	}
	if err := ValidateInitOptions(opts); err != nil {
		return fail(output.GenericParamError(output.MODULE_PG), "invalid pg init parameters", err.Error())
	}
	exists, initialized, err := checkDataDirStateAsDBSU(dbsu, dataDir)
	if err != nil {
		return fail(classifyCtlError(err, output.CodePgInitFailed), "Unable to check PostgreSQL data directory", err.Error())
	}
	if initialized {
		if opts == nil || !opts.Force {
			return fail(output.CodePgInitDirExists, "Data directory already initialized", fmt.Sprintf("data_dir=%s exists with PG_VERSION; use --force to overwrite (DANGEROUS)", dataDir))
		}
		if !opts.Yes {
			return fail(output.CodePgConfirmationRequired, ErrInitConfirmationRequired.Error(), "Rerun with --yes to overwrite")
		}
		running, pid, _, err := checkPostgresRunningAsDBSUWithError(dbsu, dataDir)
		if err != nil {
			return fail(classifyCtlError(err, output.CodePgInitFailed), "Cannot determine PostgreSQL running state; initialization not attempted", err.Error())
		}
		if running {
			return fail(output.CodePgInitRunningConflict, "PostgreSQL is running, cannot overwrite", fmt.Sprintf("PID=%d; stop PostgreSQL before using --force", pid))
		}
	}
	version := 0
	if cfg != nil {
		version = cfg.PgVersion
	}
	pg, err := ext.FindPostgres(version)
	if err != nil {
		return fail(output.CodePgNotFound, "PostgreSQL not found", err.Error())
	}
	args, settings := buildInitDBArgs(pg.Initdb(), dataDir, pg.MajorVersion, opts, detectInitDBLocaleAvailable())
	if initialized {
		// Native --show checks the selected installation and arguments before
		// replacing PGDATA. Its output can include configuration values.
		probe := append([]string{pg.Initdb(), "--show"}, args[1:]...)
		if err := utils.DBSUCommandQuiet(dbsu, probe); err != nil {
			code := classifyCtlError(err, output.CodePgInitFailed)
			if exit, ok := errors.AsType[*exec.ExitError](err); errors.Is(err, os.ErrNotExist) || (ok && exit.ExitCode() == 127) {
				code = output.CodePgNotFound
			}
			return fail(code, "initdb preflight failed; existing data directory preserved", err.Error())
		}
	}
	return &initDBOperation{dbsu: dbsu, dataDir: dataDir, createDir: !exists || initialized,
		overwrite: initialized, privateArgs: opts.hasPrivateArgs(), args: args, version: pg.MajorVersion, settings: settings}, nil
}

func (op *initDBOperation) run() (removed bool, err error) {
	if !config.IsStructuredOutput() {
		for _, warning := range op.settings.Warnings {
			utils.PrintWarn("%s", warning)
		}
	}
	if op.overwrite {
		logrus.Warnf("removing existing data directory: %s", op.dataDir)
		args := []string{"rm", "-rf", "--", op.dataDir}
		PrintHint(args)
		if err := utils.DBSUCommand(op.dbsu, args); err != nil {
			return false, fmt.Errorf("failed to remove existing data directory: %w", err)
		}
		removed = true
	}
	if op.createDir {
		args := []string{"mkdir", "-p", "--", op.dataDir}
		PrintHint(args)
		if err := utils.DBSUCommand(op.dbsu, args); err != nil {
			return removed, fmt.Errorf("failed to create directory: %w", err)
		}
	}
	logrus.Infof("initializing PostgreSQL %d: %s", op.version, op.dataDir)
	if op.privateArgs {
		// initdb can echo server settings in its diagnostics. Keep the native
		// input channel for interactive password prompts.
		cmd, err := utils.BuildDBSUCommand(op.dbsu, op.args)
		if err != nil {
			return removed, err
		}
		if !config.IsStructuredOutput() && os.Getenv("PIG_NON_INTERACTIVE") == "" {
			cmd.Stdin = os.Stdin
		}
		return removed, cmd.Run()
	}
	PrintHint(op.args)
	return removed, utils.DBSUCommand(op.dbsu, op.args)
}

// InitDB initializes a PostgreSQL data directory.
func InitDB(cfg *Config, opts *InitOptions) error {
	op, failure := prepareInitDB(cfg, opts)
	if failure != nil {
		if failure.Code == output.CodePgConfirmationRequired {
			return ErrInitConfirmationRequired
		}
		return fmt.Errorf("%s: %s", failure.Message, failure.Detail)
	}
	_, err := op.run()
	return err
}

// ValidateInitOptions rejects initdb options that would override pig pg init policy.
func ValidateInitOptions(opts *InitOptions) error {
	if opts == nil {
		return nil
	}
	switch {
	case opts.Encoding != "":
		return newInitPolicyError("--encoding/-E")
	case opts.Locale != "":
		return newInitPolicyError("--locale")
	case opts.Checksum:
		return newInitPolicyError("--data-checksum/-k")
	}
	for _, arg := range opts.ExtraArgs {
		if blocked := blockedInitDBPolicyArg(arg); blocked != "" {
			return newInitPolicyError(blocked)
		}
	}
	return nil
}

func newInitPolicyError(option string) error {
	return fmt.Errorf("pig pg init does not accept %s; use initdb directly to override the initialization policy", option)
}

func blockedInitDBPolicyArg(arg string) string {
	if strings.HasPrefix(arg, "--") {
		name, _, _ := strings.Cut(arg, "=")
		if name == "--" {
			return ""
		}
		// initdb accepts unambiguous long-option abbreviations.
		for _, owned := range []string{
			"--pgdata", "--show", "--sync-only", "--version", "--help",
			"--encoding", "--locale", "--no-locale", "--locale-provider", "--builtin-locale",
			"--icu-locale", "--icu-rules", "--data-checksums", "--no-data-checksums",
		} {
			if strings.HasPrefix(owned, name) {
				return name
			}
		}
		if strings.HasPrefix(name, "--lc-") {
			return name
		}
	} else if strings.HasPrefix(arg, "-") {
		for _, flag := range arg[1:] {
			switch flag {
			case 'D', 'E', 'k', 's', 'S', 'V', '?':
				return "-" + string(flag)
			case 'A', 'c', 'L', 'T', 'U', 'X':
				return "" // The rest of this word is the option's value.
			}
		}
	}
	return ""
}

func buildInitDBArgs(initdbPath, dataDir string, pgVersion int, opts *InitOptions, localeAvailable bool) ([]string, InitDBSettings) {
	settings := InitDBSettings{
		Encoding:      DefaultEncoding,
		DataChecksums: true,
	}
	settings.LocaleProvider, settings.Locale, settings.Warnings = selectInitDBLocale(pgVersion, localeAvailable)
	if opts != nil && opts.NoDataChecksums {
		settings.DataChecksums = false
	}

	cmdArgs := []string{initdbPath, "-D", dataDir, "--encoding=" + settings.Encoding}
	if settings.LocaleProvider != "" {
		cmdArgs = append(cmdArgs, "--locale-provider="+settings.LocaleProvider)
	}
	cmdArgs = append(cmdArgs, "--locale="+settings.Locale)

	switch {
	case settings.DataChecksums && pgVersion < 18:
		cmdArgs = append(cmdArgs, "--data-checksums")
	case !settings.DataChecksums && pgVersion >= 18:
		cmdArgs = append(cmdArgs, "--no-data-checksums")
	}
	if opts != nil && len(opts.ExtraArgs) > 0 {
		cmdArgs = append(cmdArgs, opts.ExtraArgs...)
	}
	return cmdArgs, settings
}

func selectInitDBLocale(pgVersion int, localeAvailable bool) (provider string, locale string, warnings []string) {
	if pgVersion >= 17 {
		return "builtin", "C.UTF-8", nil
	}
	if localeAvailable {
		return "", "C.UTF-8", nil
	}
	return "", DefaultLocale, []string{"C.UTF-8 locale is unavailable; falling back to C locale"}
}

func detectInitDBLocaleAvailable() bool {
	out, err := utils.ShellOutput("locale", "-a")
	if err != nil {
		return false
	}
	lower := strings.ToLower(out)
	return strings.Contains(lower, "c.utf8") || strings.Contains(lower, "c.utf-8")
}

// ============================================================================
// StartOptions for pg start command
// ============================================================================

// StartOptions contains options for Start
type StartOptions struct {
	Quiet   bool // Suppress command output during orchestrated recovery
	LogFile string
	Timeout int
	NoWait  bool
	Options string
}

// test seams for start/stop state checks (allow stubbing in unit tests)
var (
	ctlCheckDataDir = CheckDataDirAsDBSU
	ctlCheckRunning = CheckPostgresRunningAsDBSU
)

const DefaultStartLogFile = "/tmp/pig-pg-start.log"

func normalizeStopMode(mode string) (string, error) {
	if mode == "" {
		return DefaultStopMode, nil
	}
	mode = strings.ToLower(mode)
	if mode != "smart" && mode != "fast" && mode != "immediate" {
		return "", fmt.Errorf("invalid stop mode: %s (use smart/fast/immediate)", mode)
	}
	return mode, nil
}

func appendPgCtlWaitArgs(cmdArgs []string, noWait bool, timeout int) []string {
	if noWait {
		return append(cmdArgs, "-W")
	}
	return append(cmdArgs, "-w", "-t", strconv.Itoa(timeout))
}

func printIdempotentStatus(msg string) {
	if config.IsStructuredOutput() {
		utils.PrintInfo("%s", msg)
	} else {
		fmt.Println(msg)
	}
}

func buildStartArgs(pgCtl, dataDir string, timeout int, opts *StartOptions) []string {
	cmdArgs := []string{pgCtl, "start", "-D", dataDir}

	logFile := DefaultStartLogFile
	if opts != nil && opts.LogFile != "" {
		logFile = opts.LogFile
	}
	cmdArgs = append(cmdArgs, "-l", logFile)
	cmdArgs = appendPgCtlWaitArgs(cmdArgs, opts != nil && opts.NoWait, timeout)

	if opts != nil && opts.Options != "" {
		cmdArgs = append(cmdArgs, "-o", opts.Options)
	}

	return cmdArgs
}

// Start starts PostgreSQL server using pg_ctl
func Start(cfg *Config, opts *StartOptions) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)

	optTimeout := 0
	if opts != nil {
		optTimeout = opts.Timeout
	}
	timeout := GetTimeout(optTimeout)

	// Check data directory as dbsu (handles permission issues for non-dbsu users)
	_, initialized := ctlCheckDataDir(dbsu, dataDir)
	if !initialized {
		return fmt.Errorf("data directory %s not initialized (run 'pig pg init' first)", dataDir)
	}

	// Idempotent success: already running is not an error
	running, pid := ctlCheckRunning(dbsu, dataDir)
	if running && pid <= 0 {
		return fmt.Errorf("cannot determine PostgreSQL running state in %s", dataDir)
	}
	if running {
		if opts == nil || !opts.Quiet {
			printIdempotentStatus(fmt.Sprintf("PostgreSQL is already running (pid %d)", pid))
		}
		return nil
	}

	pg, err := GetPgInstall(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	if opts != nil && opts.LogFile != "" {
		if idx := strings.LastIndex(opts.LogFile, "/"); idx > 0 {
			logDir := opts.LogFile[:idx]
			if err := utils.DBSUCommand(dbsu, []string{"mkdir", "-p", logDir}); err != nil {
				logrus.Warnf("failed to create log directory %s: %v", logDir, err)
			}
		}
	}

	cmdArgs := buildStartArgs(pg.PgCtl(), dataDir, timeout, opts)
	if opts != nil && opts.Quiet {
		return utils.DBSUCommandQuiet(dbsu, cmdArgs)
	}
	logrus.Infof("starting PostgreSQL %d: %s", pg.MajorVersion, dataDir)
	PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// ============================================================================
// StopOptions for pg stop command
// ============================================================================

// StopOptions contains options for Stop
type StopOptions struct {
	Quiet   bool // Suppress command output during orchestrated recovery
	Mode    string
	Timeout int
	NoWait  bool
}

// Stop stops PostgreSQL server using pg_ctl
func Stop(cfg *Config, opts *StopOptions) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)

	optTimeout := 0
	rawMode := ""
	if opts != nil {
		optTimeout, rawMode = opts.Timeout, opts.Mode
	}
	timeout := GetTimeout(optTimeout)
	mode, err := normalizeStopMode(rawMode)
	if err != nil {
		return err
	}

	// Idempotent success: already stopped is not an error
	running, pid := ctlCheckRunning(dbsu, dataDir)
	if running && pid <= 0 {
		return fmt.Errorf("cannot determine PostgreSQL running state in %s", dataDir)
	}
	if !running {
		if opts == nil || !opts.Quiet {
			printIdempotentStatus("PostgreSQL is already stopped")
		}
		return nil
	}

	pg, err := GetPgInstall(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	cmdArgs := appendPgCtlWaitArgs([]string{pg.PgCtl(), "stop", "-D", dataDir, "-m", mode}, opts != nil && opts.NoWait, timeout)
	if opts != nil && opts.Quiet {
		return utils.DBSUCommandQuiet(dbsu, cmdArgs)
	}
	logrus.Infof("stopping PostgreSQL %d (%s): %s", pg.MajorVersion, mode, dataDir)
	warnPatroniLifecycleRisk("stop", dataDir)
	PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// ============================================================================
// RestartOptions for pg restart command
// ============================================================================

// RestartOptions contains options for Restart
type RestartOptions struct {
	Mode    string
	Timeout int
	NoWait  bool
	Options string
}

// Restart restarts PostgreSQL server using pg_ctl
func Restart(cfg *Config, opts *RestartOptions) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)

	optTimeout := 0
	rawMode := ""
	if opts != nil {
		optTimeout, rawMode = opts.Timeout, opts.Mode
	}
	timeout := GetTimeout(optTimeout)
	mode, err := normalizeStopMode(rawMode)
	if err != nil {
		return err
	}

	running, _, _, err := ctlCheckRunningState(dbsu, dataDir)
	if err != nil {
		return fmt.Errorf("failed to check PostgreSQL status in %s: %w", dataDir, err)
	}
	if !running {
		return fmt.Errorf("postgresql is not running in %s; use 'pig pg start' to start a stopped server", dataDir)
	}

	pg, err := GetPgInstall(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	// Redirect the restarted postmaster's stdout/stderr to a log file (-l) so
	// the new postmaster does not hold pig's stdout/stderr pipe open.
	cmdArgs := []string{pg.PgCtl(), "restart", "-D", dataDir, "-m", mode, "-l", DefaultStartLogFile}
	cmdArgs = appendPgCtlWaitArgs(cmdArgs, opts != nil && opts.NoWait, timeout)
	if opts != nil && opts.Options != "" {
		cmdArgs = append(cmdArgs, "-o", opts.Options)
	}

	logrus.Infof("restarting PostgreSQL %d (%s): %s", pg.MajorVersion, mode, dataDir)
	warnPatroniLifecycleRisk("restart", dataDir)
	PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// Reload reloads PostgreSQL configuration using pg_ctl
func Reload(cfg *Config) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)

	// Find PostgreSQL
	pg, err := GetPgInstall(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	// Build pg_ctl reload command
	cmdArgs := []string{pg.PgCtl(), "reload", "-D", dataDir}

	logrus.Infof("reloading PostgreSQL %d: %s", pg.MajorVersion, dataDir)
	PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// Status shows PostgreSQL server status
func Status(cfg *Config) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)
	result := StatusResult(cfg)
	// StatusResult supplies this DTO on every path, including probe failures.
	statusData := result.Data.(*PgStatusResultData)
	knownState := result.Success || result.Code == output.CodePgStatusNotRunning

	fmt.Printf("%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
	fmt.Printf("%s PostgreSQL Status Summary%s\n", utils.ColorBold, utils.ColorReset)
	fmt.Printf("%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)

	// 1. pg_ctl status
	fmt.Printf("\n%s[pg_ctl status]%s\n", utils.ColorBold, utils.ColorReset)
	pg, err := GetPgInstall(cfg)
	if err != nil {
		fmt.Printf("  %sPostgreSQL not found: %v%s\n", utils.ColorYellow, err, utils.ColorReset)
	} else {
		cmdArgs := []string{pg.PgCtl(), "status", "-D", dataDir}
		PrintHint(cmdArgs)
		RunCommandQuiet(dbsu, cmdArgs)
	}

	// 2. Compact pg_controldata status summary
	fmt.Println()
	if knownState {
		printCompactStatusData(cfg, dataDir, statusData, PgControlData{Fields: statusData.ControlData})
	} else {
		fmt.Printf("  %sPostgreSQL state unknown: %s%s\n", utils.ColorYellow, result.Message, utils.ColorReset)
	}

	// 3. PostgreSQL processes (ps)
	fmt.Printf("\n%s[PostgreSQL Processes]%s\n", utils.ColorBold, utils.ColorReset)
	PrintHint([]string{"ps", "-u", dbsu, "-o", "pid,ppid,start,command"})
	showPostgresProcesses(dbsu)

	// 4. Related services (systemctl)
	fmt.Printf("\n%s[Related Services]%s\n", utils.ColorBold, utils.ColorReset)
	if knownState {
		showPostgresRuntimeStatus(statusData.Running)
	} else {
		printRelatedServiceStatus("postgres", serviceStatusView{Text: "unknown", Color: utils.ColorYellow, Show: true})
	}
	for _, serviceName := range pgStatusRelatedServices() {
		showServiceStatus(serviceName)
	}

	fmt.Printf("\n%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
	if !result.Success {
		return &utils.ExitCodeError{Code: result.ExitCode(), Err: fmt.Errorf("%s", result.Message), Silent: true}
	}
	return nil
}

// PrintCompactStatusSummary prints only the pg_controldata compact status block
// used inside pg status, without the pg_ctl/process/service sections.
func PrintCompactStatusSummary(cfg *Config) {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)
	statusData := &PgStatusResultData{
		DataDir: dataDir,
	}
	if ver, err := ReadPgVersionAsDBSU(dbsu, dataDir); err == nil {
		statusData.Version = ver
	}

	if running, pid, pidContent, err := checkPostgresRunningAsDBSUWithError(dbsu, dataDir); err == nil {
		statusData.Running = running
		statusData.PID = pid
		if running {
			info := readPostmasterPidInfo(dbsu, dataDir, pidContent)
			statusData.Port = info.Port
		}
	} else {
		logrus.Debugf("cannot read compact PostgreSQL status: %v", err)
	}

	controlData, err := collectPgControlData(cfg, dbsu, dataDir)
	if err != nil {
		logrus.Debugf("pg_controldata failed: %v", err)
	}
	printCompactStatusData(cfg, dataDir, statusData, controlData)
}

func printCompactStatusData(cfg *Config, dataDir string, statusData *PgStatusResultData, controlData PgControlData) {
	role := detectRoleString(cfg)
	fmt.Println(renderPgStatusCompactHeader(true))
	if pg, err := GetPgInstall(cfg); err == nil && pg != nil {
		PrintHint([]string{pg.PgControldata(), "-D", dataDir})
	} else if err != nil {
		logrus.Debugf("cannot resolve pg_controldata command: %v", err)
	}
	fmt.Print(renderPgStatusCompactBody(statusData, role, controlData, true))
}

// showPostgresProcesses shows postgres processes for DBSU user
func showPostgresProcesses(dbsu string) {
	cmd := exec.Command("ps", "-u", dbsu, "-o", "pid,ppid,start,command")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Run(); err != nil {
		fmt.Printf("  %s(no processes found)%s\n", utils.ColorYellow, utils.ColorReset)
		return
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) <= 1 {
		fmt.Printf("  %s(no processes found)%s\n", utils.ColorYellow, utils.ColorReset)
		return
	}

	// Print header
	if len(lines) > 0 {
		fmt.Printf("  %s\n", lines[0])
	}

	// Filter and print postgres-related processes
	count := 0
	for _, line := range lines[1:] {
		lower := strings.ToLower(line)
		if strings.Contains(lower, "postgres") || strings.Contains(lower, "postmaster") {
			fmt.Printf("  %s\n", line)
			count++
		}
	}

	if count == 0 {
		fmt.Printf("  %s(no postgres processes)%s\n", utils.ColorYellow, utils.ColorReset)
	}
}

// showServiceStatus shows systemd service status (silent on error)
func showServiceStatus(serviceName string) {
	// Check if systemctl exists
	if _, err := exec.LookPath("systemctl"); err != nil {
		return
	}

	cmd := exec.Command("systemctl", "is-active", serviceName)
	output, _ := cmd.Output()
	status := strings.TrimSpace(string(output))
	printRelatedServiceStatus(serviceName, serviceStatusDisplay(status))
}

func showPostgresRuntimeStatus(running bool) {
	printRelatedServiceStatus("postgres", postgresRuntimeStatusDisplay(running))
}

func printRelatedServiceStatus(serviceName string, display serviceStatusView) {
	if !display.Show {
		return
	}

	fmt.Printf("  %-16s %s%s%s\n", serviceName+":", display.Color, display.Text, utils.ColorReset)
}

func pgStatusRelatedServices() []string {
	return []string{"patroni", "pgbouncer", "vip-manager", "haproxy"}
}

type serviceStatusView struct {
	Text  string
	Color string
	Show  bool
}

func postgresRuntimeStatusDisplay(running bool) serviceStatusView {
	if running {
		return serviceStatusView{Text: "up", Color: utils.ColorGreen, Show: true}
	}
	return serviceStatusView{Text: "down", Color: utils.ColorRed, Show: true}
}

func serviceStatusDisplay(status string) serviceStatusView {
	switch strings.TrimSpace(status) {
	case "active":
		return serviceStatusView{Text: "up", Color: utils.ColorGreen, Show: true}
	case "inactive", "failed":
		return serviceStatusView{Text: "down", Color: utils.ColorRed, Show: true}
	case "", "unknown":
		return serviceStatusView{}
	default:
		return serviceStatusView{Text: status, Color: utils.ColorYellow, Show: true}
	}
}

// PatroniActive reports whether the local Patroni systemd service is active.
func PatroniActive() bool {
	if _, err := exec.LookPath("systemctl"); err != nil {
		return false
	}
	return exec.Command("systemctl", "is-active", "--quiet", "patroni").Run() == nil
}

func warnPatroniLifecycleRisk(action, dataDir string) {
	if !PatroniActive() {
		return
	}
	utils.PrintWarn("%s", patroniLifecycleRiskWarning(action, dataDir))
}

func patroniLifecycleRiskWarning(action, dataDir string) string {
	if dataDir == "" {
		dataDir = DefaultPgData
	}
	return fmt.Sprintf("Patroni is active; pig pg %s uses pg_ctl directly on %s and does not coordinate DCS, failover, or client routing. Prefer pig pt switchover/failover or pig pitr when Patroni manages this PGDATA", action, dataDir)
}

// PromoteOptions contains options for Promote
type PromoteOptions struct {
	Timeout int
	NoWait  bool
}

// Promote promotes standby to primary
func Promote(cfg *Config, opts *PromoteOptions) error {
	dataDir := GetPgData(cfg)
	dbsu := GetDbSU(cfg)

	// Get timeout: opts.Timeout > $PGCTLTIMEOUT > DefaultTimeout
	optTimeout := 0
	if opts != nil {
		optTimeout = opts.Timeout
	}
	timeout := GetTimeout(optTimeout)

	// Find PostgreSQL
	pg, err := GetPgInstall(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	cmdArgs := appendPgCtlWaitArgs([]string{pg.PgCtl(), "promote", "-D", dataDir}, opts != nil && opts.NoWait, timeout)
	logrus.Infof("promoting PostgreSQL %d: %s", pg.MajorVersion, dataDir)
	warnPatroniLifecycleRisk("promote", dataDir)
	PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}
