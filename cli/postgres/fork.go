package postgres

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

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
	server     Config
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
	ServerPath string `json:"server_path,omitempty" yaml:"server_path,omitempty"`
	Data       string `json:"data" yaml:"data"`
	Port       int    `json:"port,omitempty" yaml:"port,omitempty"`
	Started    bool   `json:"started,omitempty" yaml:"started,omitempty"`
	PID        int    `json:"pid,omitempty" yaml:"pid,omitempty"`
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

	if n.Kind != KindInstance {
		return nil, fmt.Errorf("invalid fork kind %q (valid: instance)", n.Kind)
	}
	if err := normalizeInstance(&n); err != nil {
		return nil, err
	}
	return &n, nil
}

func defaultSourcePortFromEnv() int {
	if port := os.Getenv("PG_PORT"); port != "" {
		if p, err := strconv.Atoi(port); err == nil && p > 0 {
			return p
		}
	}
	return 5432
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
		inst.SourcePort = defaultSourcePortFromEnv()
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

func exitForkError(code int, err error) error {
	fe := &ForkError{Code: code, Err: err}
	return &utils.ExitCodeError{Code: output.ExitCode(code), Err: fe}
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

func forkFailResult(err error) *output.Result {
	if fe, ok := err.(*ForkError); ok {
		return output.Fail(fe.Code, fe.Error())
	}
	return output.Fail(output.CodeForkPrecheckFailed, err.Error())
}

func forkExitError(err error) error {
	if fe, ok := err.(*ForkError); ok {
		return &utils.ExitCodeError{Code: output.ExitCode(fe.Code), Err: fe}
	}
	return err
}
