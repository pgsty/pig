package postgres

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

type Kind string

const (
	KindInstance Kind = "instance"
)

type BackupMode string

const (
	BackupModeUnknown BackupMode = "unknown"
	BackupModeHot     BackupMode = "hot"
	BackupModeCold    BackupMode = "cold"
)

type CloneMode string

const (
	CloneModeUnknown CloneMode = "unknown"
	CloneModeCOW     CloneMode = "cow"
	CloneModeCopy    CloneMode = "copy"
)

type Options struct {
	Kind Kind
	DbSU string
	Plan bool
	Yes  bool
	// Run is kept for compatibility with the old --run/-r naming. New callers
	// should set Start.
	Run      bool
	Start    bool
	NoStart  bool
	Replace  bool
	Progress bool
	Instance InstanceOptions
}

type InstanceOptions struct {
	Name       string
	SourceData string
	SourcePort int
	DestData   string
	DestPort   int
	Timeout    int
	Managed    bool
}

type State struct {
	BackupMode BackupMode
	CloneMode  CloneMode
	FS         string
	Started    bool
}

type ResultData struct {
	Kind            Kind    `json:"kind" yaml:"kind"`
	Name            string  `json:"name,omitempty" yaml:"name,omitempty"`
	Source          string  `json:"source" yaml:"source"`
	Destination     string  `json:"destination" yaml:"destination"`
	SourcePort      int     `json:"source_port,omitempty" yaml:"source_port,omitempty"`
	DestinationPort int     `json:"destination_port,omitempty" yaml:"destination_port,omitempty"`
	BackupMode      string  `json:"backup_mode,omitempty" yaml:"backup_mode,omitempty"`
	CloneMode       string  `json:"clone_mode,omitempty" yaml:"clone_mode,omitempty"`
	Started         bool    `json:"started" yaml:"started"`
	Already         bool    `json:"already,omitempty" yaml:"already,omitempty"`
	ConnectCommand  string  `json:"connect_command,omitempty" yaml:"connect_command,omitempty"`
	StartCommand    string  `json:"start_command,omitempty" yaml:"start_command,omitempty"`
	StopCommand     string  `json:"stop_command,omitempty" yaml:"stop_command,omitempty"`
	CleanupCommand  string  `json:"cleanup_command,omitempty" yaml:"cleanup_command,omitempty"`
	PigVersion      string  `json:"pig_version,omitempty" yaml:"pig_version,omitempty"`
	PigRevision     string  `json:"pig_revision,omitempty" yaml:"pig_revision,omitempty"`
	Duration        float64 `json:"duration_seconds" yaml:"duration_seconds"`
}

type ForkInfo struct {
	Kind           string         `json:"kind" yaml:"kind"`
	Version        int            `json:"version" yaml:"version"`
	Name           string         `json:"name" yaml:"name"`
	Managed        bool           `json:"managed" yaml:"managed"`
	CreatedAt      string         `json:"created_at,omitempty" yaml:"created_at,omitempty"`
	Source         ForkEndpoint   `json:"source" yaml:"source"`
	Target         ForkEndpoint   `json:"target" yaml:"target"`
	Copy           ForkCopyInfo   `json:"copy" yaml:"copy"`
	Backup         ForkBackupInfo `json:"backup" yaml:"backup"`
	Commands       ForkCommands   `json:"commands" yaml:"commands"`
	Pig            PigBuildInfo   `json:"pig,omitempty" yaml:"pig,omitempty"`
	Orphan         bool           `json:"orphan,omitempty" yaml:"orphan,omitempty"`
	RuntimeUnknown bool           `json:"runtime_unknown,omitempty" yaml:"runtime_unknown,omitempty"`
}

type PigBuildInfo struct {
	Version  string `json:"version,omitempty" yaml:"version,omitempty"`
	Branch   string `json:"branch,omitempty" yaml:"branch,omitempty"`
	Revision string `json:"revision,omitempty" yaml:"revision,omitempty"`
	BuiltAt  string `json:"built_at,omitempty" yaml:"built_at,omitempty"`
}

type ForkEndpoint struct {
	Data    string `json:"data" yaml:"data"`
	Port    int    `json:"port,omitempty" yaml:"port,omitempty"`
	Started bool   `json:"started,omitempty" yaml:"started,omitempty"`
	PID     int    `json:"pid,omitempty" yaml:"pid,omitempty"`
}

type ForkCopyInfo struct {
	Method         string `json:"method" yaml:"method"`
	Actual         string `json:"actual" yaml:"actual"`
	Filesystem     string `json:"filesystem,omitempty" yaml:"filesystem,omitempty"`
	SameFilesystem bool   `json:"same_filesystem,omitempty" yaml:"same_filesystem,omitempty"`
}

type ForkBackupInfo struct {
	Mode  string `json:"mode" yaml:"mode"`
	Label string `json:"label,omitempty" yaml:"label,omitempty"`
}

type ForkCommands struct {
	Connect string `json:"connect,omitempty" yaml:"connect,omitempty"`
	Stop    string `json:"stop,omitempty" yaml:"stop,omitempty"`
	Remove  string `json:"remove,omitempty" yaml:"remove,omitempty"`
}

type ForkError struct {
	Code int
	Err  error
}

type ForkTargetOptions struct {
	DbSU       string
	Name       string
	DestData   string
	DestPort   int
	Timeout    int
	StopMode   string
	Force      bool
	StopBefore bool
	Yes        bool
	Progress   bool
}

func (e *ForkError) Error() string {
	if e == nil || e.Err == nil {
		return "fork error"
	}
	return e.Err.Error()
}

func (e *ForkError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *ForkError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Code
}

var forkNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

var (
	forkDBSUCommand       = utils.DBSUCommand
	forkDBSUCommandOutput = func(dbsu string, args []string) (string, error) {
		if len(args) > 0 && args[0] == "find" {
			// GNU find must be able to return to its initial working directory.
			// The caller's private home may be inaccessible to DBSU.
			args = append([]string{"sh", "-c", `cd / && exec "$@"`, "fork-find"}, args...)
		}
		return utils.DBSUCommandStdout(dbsu, args)
	}
	forkCheckDataDir         = CheckDataDirAsDBSU
	forkCheckPostgresRunning = CheckPostgresRunningAsDBSU
	forkReadFileAsDBSU       = utils.ReadFileAsDBSU
	forkWriteFileAsDBSU      = utils.WriteFileAsDBSU
	forkPortFree             = isPortFree
	forkLstat                = os.Lstat
	forkStopPostgres         = Stop
	forkProbeSourceDataDir   = probeSourceDataDir
	forkConfirmCountdown     = confirmForkWithCountdown
)

// NormalizeOptions fills in defaults (DBSU, source/destination data dirs and
// ports, managed vs unmanaged destination) and validates the fork options. It
// returns a copy and never mutates the caller's Options.
func NormalizeOptions(opts *Options) (*Options, error) {
	if opts == nil {
		return nil, fmt.Errorf("fork options are required")
	}
	n := *opts
	n.DbSU = utils.GetDBSU(n.DbSU)
	n.Start = (n.Start || n.Run) && !n.NoStart

	switch n.Kind {
	case KindInstance:
		if err := normalizeInstance(&n); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("invalid fork kind %q (valid: instance)", n.Kind)
	}
	return &n, nil
}

func ValidateForkName(name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("fork name is required")
	}
	if !forkNamePattern.MatchString(name) {
		return fmt.Errorf("invalid fork name %q (use letters, numbers, dot, underscore, or dash)", name)
	}
	return nil
}

func normalizeInstance(opts *Options) error {
	inst := &opts.Instance
	inst.Name = strings.TrimSpace(inst.Name)
	if err := ValidateForkName(inst.Name); err != nil {
		return err
	}
	if inst.SourceData == "" {
		inst.SourceData = os.Getenv("PG_DATA")
	}
	if inst.SourceData == "" {
		inst.SourceData = "/pg/data"
	}
	var err error
	inst.SourceData, err = cleanAbsPath(inst.SourceData)
	if err != nil {
		return err
	}
	if inst.SourcePort == 0 {
		if port := os.Getenv("PG_PORT"); port != "" {
			if p, err := strconv.Atoi(port); err == nil && p > 0 {
				inst.SourcePort = p
			}
		}
	}
	if inst.SourcePort == 0 {
		inst.SourcePort = 5432
	}
	if !validPort(inst.SourcePort) {
		return fmt.Errorf("invalid source port %d (must be 1-65535)", inst.SourcePort)
	}
	if inst.DestData == "" {
		dest, err := ManagedForkDataDir(inst.Name)
		if err != nil {
			return err
		}
		inst.DestData = dest
		inst.Managed = true
	} else {
		inst.DestData, err = cleanAbsPath(inst.DestData)
		if err != nil {
			return err
		}
		inst.Managed = false
	}
	if inst.DestPort == 0 {
		port, err := firstFreePortAvoiding(15432, reservedManagedForkPorts(opts.DbSU, inst.DestData))
		if err != nil {
			return err
		}
		inst.DestPort = port
	}
	if !validPort(inst.DestPort) {
		return fmt.Errorf("invalid destination port %d (must be 1-65535)", inst.DestPort)
	}
	if inst.Timeout == 0 {
		inst.Timeout = 60
	}
	return nil
}

// Plan returns the dry-run execution plan for a fork without making any changes.
// It probes the source and destination read-only so the plan reflects the copy
// strategy (hot/cold, CoW/regular) execution will actually use.
func Plan(opts *Options) (*output.Plan, error) {
	n, err := NormalizeOptions(opts)
	if err != nil {
		return nil, &ForkError{Code: output.CodeForkInvalidArgs, Err: err}
	}
	state, err := prepareNormalized(n)
	if err != nil {
		return nil, err
	}
	return BuildPlan(n, state), nil
}

// Execute runs a fork for the interactive (text) path: it prechecks, prints a
// summary, optionally waits out a countdown when falling back to a regular copy,
// performs the copy/configure/start, and prints a connection hint.
func Execute(opts *Options) error {
	n, err := NormalizeOptions(opts)
	if err != nil {
		return exitForkError(output.CodeForkInvalidArgs, err)
	}
	n.Progress = true
	start := time.Now()
	state, err := prepareNormalized(n)
	if err != nil {
		return forkExitError(err)
	}
	if n.Plan {
		return output.RenderPlan(BuildPlan(n, state))
	}
	fmt.Fprint(os.Stderr, forkExecutionSummary(n, state))
	if reason := forkCountdownReason(state); reason != "" {
		if !n.Yes {
			if err := forkConfirmCountdown(reason, "FORK"); err != nil {
				return exitForkError(output.CodeForkInvalidArgs, err)
			}
		} else {
			fmt.Fprintln(os.Stderr, "Confirmation wait: skipped by --yes/--force.")
		}
	}
	fmt.Fprintln(os.Stderr, "Starting fork execution...")
	data, err := executePrepared(n, state, start)
	if err != nil {
		return forkExitError(err)
	}
	fmt.Fprint(os.Stderr, ForkCreateHint(data))
	return nil
}

// ExecuteResult runs a fork for the structured-output (JSON/YAML) path, returning
// a Result instead of printing. The countdown confirmation is always skipped here.
func ExecuteResult(opts *Options) *output.Result {
	n, err := NormalizeOptions(opts)
	if err != nil {
		return output.Fail(output.CodeForkInvalidArgs, err.Error())
	}
	if !n.Plan && !n.Yes && !n.Replace {
		return output.Fail(output.CodeForkConfirmationRequired, "pg fork init requires explicit confirmation")
	}
	start := time.Now()
	state, err := prepareNormalized(n)
	if err != nil {
		return forkFailResult(err)
	}
	if n.Plan {
		return output.OK("instance fork plan", BuildPlan(n, state))
	}
	data, err := executePrepared(n, state, start)
	if err != nil {
		return forkFailResult(err)
	}
	return output.OK("instance fork completed", data)
}

func forkCountdownReason(state *State) string {
	if state != nil && state.CloneMode == CloneModeCopy {
		return "Copy-on-write is not available; regular copy fallback may consume full data directory space."
	}
	return ""
}

func ForkConnectionHint(data ResultData) string {
	connect := forkResultConnectCommand(data)
	if connect == "" {
		return ""
	}
	return fmt.Sprintf("Fork is running on port %d\nConnect: %s\n", data.DestinationPort, connect)
}

func ForkCreateHint(data ResultData) string {
	if data.Destination == "" {
		return ForkConnectionHint(data)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Created: %s (%s)\n", forkResultName(data), data.Destination)
	if data.DestinationPort != 0 {
		fmt.Fprintf(&b, "Port: %d\n", data.DestinationPort)
	}
	if data.Started {
		fmt.Fprintln(&b, "State: running")
		if connect := forkResultConnectCommand(data); connect != "" {
			fmt.Fprintf(&b, "Connect: %s\n", connect)
		}
		if data.StopCommand != "" {
			fmt.Fprintf(&b, "Stop: %s\n", data.StopCommand)
		}
	} else {
		fmt.Fprintln(&b, "State: stopped")
		if data.StartCommand != "" {
			fmt.Fprintf(&b, "Start: %s\n", data.StartCommand)
		}
	}
	if data.CleanupCommand != "" {
		fmt.Fprintf(&b, "Remove: %s\n", data.CleanupCommand)
	}
	return b.String()
}

func ForkActionHint(action string, data ResultData) string {
	switch action {
	case "fork start":
		status := "Started"
		if data.Already {
			status = "Already running"
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s (%s)\n", status, forkResultName(data), data.Destination)
		if data.DestinationPort != 0 {
			fmt.Fprintf(&b, "Port: %d\n", data.DestinationPort)
		}
		if connect := forkResultConnectCommand(data); connect != "" {
			fmt.Fprintf(&b, "Connect: %s\n", connect)
		}
		return b.String()
	case "fork stop":
		status := "Stopped"
		if data.Already {
			status = "Already stopped"
		}
		return fmt.Sprintf("%s: %s (%s)\n", status, forkResultName(data), data.Destination)
	case "fork remove":
		return fmt.Sprintf("Removed: %s (%s)\n", forkResultName(data), data.Destination)
	default:
		return ForkConnectionHint(data)
	}
}

func forkResultConnectCommand(data ResultData) string {
	if !data.Started || data.DestinationPort == 0 {
		return ""
	}
	if data.ConnectCommand != "" {
		return data.ConnectCommand
	}
	return forkConnectCommand(data.DestinationPort)
}

func forkResultName(data ResultData) string {
	if data.Name != "" {
		return data.Name
	}
	if data.Destination != "" {
		return strings.TrimPrefix(filepath.Base(data.Destination), "data-")
	}
	return "fork"
}

func forkConnectCommand(port int) string {
	return utils.ShellQuoteArgs([]string{"psql", "-p", strconv.Itoa(port), "-d", "postgres"})
}

func forkTargetCommand(dbsu string, inst InstanceOptions, action string, flags ...string) string {
	args := []string{"pig", "pg", "fork", action}
	if inst.Managed {
		args = append(args, inst.Name)
	} else {
		args = append(args, "--dst-data", inst.DestData)
	}
	args = append(args, flags...)
	return utils.ShellQuoteArgs(append(args, "--dbsu", utils.GetDBSU(dbsu)))
}

func forkRemoveCommand(dbsu string, inst InstanceOptions) string {
	return forkTargetCommand(dbsu, inst, "rm", "--stop")
}

func currentPigBuildInfo() PigBuildInfo {
	return PigBuildInfo{
		Version:  config.PigVersion,
		Branch:   config.Branch,
		Revision: config.Revision,
		BuiltAt:  config.BuildDate,
	}
}

func forkExecutionSummary(opts *Options, state *State) string {
	if opts == nil || opts.Kind != KindInstance {
		return ""
	}
	inst := opts.Instance
	backup, clone, fs := BackupModeUnknown, CloneModeUnknown, ""
	if state != nil {
		if state.BackupMode != "" {
			backup = state.BackupMode
		}
		if state.CloneMode != "" {
			clone = state.CloneMode
		}
		fs = state.FS
	}
	sourceStatus := "not running"
	if backup == BackupModeHot {
		sourceStatus = "verified"
	}
	targetStatus := "unmanaged"
	if inst.Managed {
		targetStatus = "managed"
	}
	afterCopy := "leave stopped"
	if opts.Start || opts.Run {
		afterCopy = "start fork"
	}
	backupLabel := string(backup)
	switch backup {
	case BackupModeHot:
		backupLabel = "hot backup"
	case BackupModeCold:
		backupLabel = "cold copy"
	}
	copyLabel := string(clone)
	switch clone {
	case CloneModeCOW:
		copyLabel = "CoW clone"
	case CloneModeCopy:
		copyLabel = "regular copy"
	}
	if fs != "" {
		copyLabel = fmt.Sprintf("%s (%s)", copyLabel, fs)
	}
	if clone == CloneModeCopy {
		copyLabel += "; may use full data directory space"
	}
	var b strings.Builder
	fmt.Fprintln(&b, "PostgreSQL fork summary")
	fmt.Fprintln(&b, "Precheck: OK")
	fmt.Fprintf(&b, "Source: %s @ %d (%s)\n", inst.SourceData, inst.SourcePort, sourceStatus)
	fmt.Fprintf(&b, "Target: %s @ %d (%s)\n", inst.DestData, inst.DestPort, targetStatus)
	fmt.Fprintf(&b, "After copy: %s\n", afterCopy)
	fmt.Fprintf(&b, "Backup: %s\n", backupLabel)
	fmt.Fprintf(&b, "Copy: %s\n", copyLabel)
	fmt.Fprintf(&b, "Pig: %s %s/%s %s %s %s\n", config.PigVersion, config.GOOS, config.GOARCH, config.Branch, config.Revision, config.BuildDate)
	fmt.Fprintf(&b, "Command: %s\n", BuildCommand(opts))
	return b.String()
}

func BuildPlan(opts *Options, state *State) *output.Plan {
	if opts == nil {
		return &output.Plan{Command: "pig pg fork"}
	}
	switch opts.Kind {
	case KindInstance:
		return buildInstancePlan(opts, state)
	default:
		return &output.Plan{Command: BuildCommand(opts)}
	}
}

func buildInstancePlan(opts *Options, state *State) *output.Plan {
	inst := opts.Instance
	startRequested := opts.Start || opts.Run
	backupMode, cloneMode := BackupModeHot, CloneModeCopy
	if state != nil {
		if state.BackupMode != "" && state.BackupMode != BackupModeUnknown {
			backupMode = state.BackupMode
		}
		if state.CloneMode != "" && state.CloneMode != CloneModeUnknown {
			cloneMode = state.CloneMode
		}
	}

	backupDesc := "Start PostgreSQL backup mode"
	if backupMode != BackupModeHot {
		backupDesc = "Use cold copy mode"
	}
	copyDesc := "Clone data directory"
	if cloneMode == CloneModeCOW {
		copyDesc = "Clone data directory with CoW"
	}
	actions := []output.Action{
		{Step: 1, Description: backupDesc},
		{Step: 2, Description: copyDesc},
		{Step: 3, Description: "Prepare forked instance configuration"},
	}
	if startRequested {
		actions = append(actions,
			output.Action{Step: 4, Description: "Start forked PostgreSQL instance"},
			output.Action{Step: 5, Description: "Verify forked instance is reachable"},
		)
	}

	risks := []string{"Destination data directory will be removed when --force is used"}
	if cloneMode == CloneModeCOW {
		risks = append(risks, "Copy-on-write forks share physical blocks until either side writes")
	} else {
		risks = append(risks, "Regular copy fallback may consume full data directory space")
	}
	if backupMode == BackupModeCold {
		risks = append(risks, "Cold copy requires the source instance to be stopped")
	}

	return &output.Plan{
		Command: BuildCommand(opts),
		Actions: actions,
		Affects: []output.Resource{
			{Type: "instance", Name: inst.SourceData, Impact: "read", Detail: fmt.Sprintf("port %d", inst.SourcePort)},
			{Type: "instance", Name: inst.DestData, Impact: "create", Detail: fmt.Sprintf("port %d", inst.DestPort)},
		},
		Expected: fmt.Sprintf("PostgreSQL instance forked from %s to %s on port %d", inst.SourceData, inst.DestData, inst.DestPort),
		Risks:    risks,
	}
}

func BuildCommand(opts *Options) string {
	if opts == nil {
		return "pig pg fork"
	}
	args := []string{"pig", "pg"}
	switch opts.Kind {
	case KindInstance:
		args = append(args, "fork", "init", opts.Instance.Name)
		if opts.Instance.SourceData != "" {
			args = append(args, "-D", opts.Instance.SourceData)
		}
		if opts.Instance.SourcePort != 0 {
			args = append(args, "--src-port", fmt.Sprintf("%d", opts.Instance.SourcePort))
		}
		if opts.Instance.DestData != "" && !opts.Instance.Managed {
			args = append(args, "--dst-data", opts.Instance.DestData)
		}
		if opts.Instance.DestPort != 0 {
			args = append(args, "--dst-port", fmt.Sprintf("%d", opts.Instance.DestPort))
		}
		if opts.DbSU != "" {
			args = append(args, "--dbsu", opts.DbSU)
		}
		if opts.Instance.Timeout != 0 {
			args = append(args, "-t", strconv.Itoa(opts.Instance.Timeout))
		}
		if opts.Start || opts.Run {
			args = append(args, "--start")
		}
		if opts.Replace {
			args = append(args, "-f")
		}
	}
	if opts.Yes {
		args = append(args, "-y")
	}
	if opts.Plan {
		args = append(args, "--plan")
	}
	return utils.ShellQuoteArgs(args)
}

func prepareNormalized(opts *Options) (*State, error) {
	switch opts.Kind {
	case KindInstance:
		return precheckInstance(opts)
	default:
		return nil, &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("invalid fork kind %q", opts.Kind)}
	}
}

func forkFailResult(err error) *output.Result {
	if fe, ok := err.(*ForkError); ok {
		return output.Fail(fe.Code, fe.Error())
	}
	return output.Fail(output.CodeForkPrecheckFailed, err.Error())
}

func executePrepared(opts *Options, state *State, start time.Time) (ResultData, error) {
	switch opts.Kind {
	case KindInstance:
		if err := executeInstance(opts, state); err != nil {
			return ResultData{}, err
		}
		return instanceResult(opts, state, time.Since(start)), nil
	default:
		return ResultData{}, &ForkError{Code: output.CodeForkInvalidArgs, Err: fmt.Errorf("invalid fork kind %q", opts.Kind)}
	}
}

func exitForkError(code int, err error) error {
	fe := &ForkError{Code: code, Err: err}
	return &utils.ExitCodeError{Code: output.ExitCode(code), Err: fe}
}

func forkExitError(err error) error {
	if fe, ok := err.(*ForkError); ok {
		return &utils.ExitCodeError{Code: output.ExitCode(fe.Code), Err: fe}
	}
	return err
}

// forkSubprocessError wraps a subprocess failure in a ForkError carrying the given
// fork code. The fork code (not the subprocess exit code) drives the final process
// exit status, so the inner utils.ExitCodeError is unwrapped to avoid doubled messages.
func forkSubprocessError(code int, err error) *ForkError {
	var exitErr *utils.ExitCodeError
	if errors.As(err, &exitErr) && exitErr.Err != nil {
		err = exitErr.Err
	}
	return &ForkError{Code: code, Err: err}
}

func confirmForkWithCountdown(warning, action string) error {
	fmt.Fprintf(os.Stderr, "\n%sWARNING: %s%s\n", utils.ColorYellow, warning, utils.ColorReset)
	fmt.Fprintln(os.Stderr, "Press Ctrl+C within 5 seconds to cancel; use -f or -y to skip this wait.")

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	defer func() {
		signal.Stop(sigChan)
		close(sigChan)
	}()

	for i := 5; i > 0; i-- {
		select {
		case <-sigChan:
			fmt.Fprintf(os.Stderr, "\n%s cancelled.\n", action)
			return fmt.Errorf("%s cancelled by user", action)
		case <-time.After(time.Second):
			fmt.Fprint(os.Stderr, countdownTickMessage(i))
		}
	}
	fmt.Fprintln(os.Stderr)
	return nil
}

func countdownTickMessage(seconds int) string {
	return fmt.Sprintf("\rProceeding in %d seconds... ", seconds)
}

func forkProgress(opts *Options, message string) {
	if opts == nil || !opts.Progress || message == "" {
		return
	}
	fmt.Fprintf(os.Stderr, "Step: %s\n", message)
}

func instanceResult(opts *Options, state *State, elapsed time.Duration) ResultData {
	inst := opts.Instance
	return ResultData{
		Kind:            KindInstance,
		Name:            inst.Name,
		Source:          inst.SourceData,
		Destination:     inst.DestData,
		SourcePort:      inst.SourcePort,
		DestinationPort: inst.DestPort,
		BackupMode:      string(state.BackupMode),
		CloneMode:       string(state.CloneMode),
		Started:         state.Started,
		ConnectCommand:  forkConnectCommand(inst.DestPort),
		StartCommand:    forkTargetCommand(opts.DbSU, inst, "start"),
		StopCommand:     forkTargetCommand(opts.DbSU, inst, "stop"),
		CleanupCommand:  forkRemoveCommand(opts.DbSU, inst),
		PigVersion:      config.PigVersion,
		PigRevision:     config.Revision,
		Duration:        elapsed.Seconds(),
	}
}
