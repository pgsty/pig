/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Package pitr provides orchestrated Point-In-Time Recovery functionality.
It coordinates Patroni, PostgreSQL, and pgBackRest to perform PITR safely.
*/
package pitr

import (
	"io"
	"time"

	"pig/cli/pgbackrest"
	"pig/cli/postgres"
	"pig/internal/output"
	"pig/internal/utils"
)

// Options holds all options for PITR command.
type Options struct {
	// Recovery targets (exactly one required)
	Default   bool   // Recover to end of WAL stream (latest)
	Immediate bool   // Recover to backup consistency point
	Time      string // Recover to specific timestamp
	Name      string // Recover to named restore point
	LSN       string // Recover to specific LSN
	XID       string // Recover to specific transaction ID

	// Backup selection
	Set string // Recover from specific backup set

	// PITR control
	NoRestart bool // Don't restart PostgreSQL after restore
	Plan      bool // Show plan only, don't execute
	Yes       bool // Skip confirmations
	Quiet     bool // Suppress human progress logs
	Timeout   int  // PostgreSQL start/recovery timeout in seconds

	// Common (inherited from pgbackrest)
	Stanza         string // pgBackRest stanza name
	ConfigPath     string // pgBackRest config file path
	Repo           string // Repository number
	DbSU           string // Database superuser
	DataDir        string // Target data directory
	Exclusive      bool   // Stop before target (exclusive)
	TargetAction   string // Action at target: pause, promote, shutdown
	TargetTimeline string // Timeline to recover along: latest, current, N, or 0xN
	ExtraArgs      []string
	ForceStop      bool // Allow immediate stop and kill fallback if fast stop fails
}

// SystemState holds the current system state before PITR.
type SystemState struct {
	PatroniActive  bool // Patroni service is active
	SideRestore    bool // Restore targets an explicit custom data directory
	PGRunning      bool // PostgreSQL is running
	PGPID          int  // PostgreSQL PID (if running)
	DataDir        string
	ManagedDataDir string
	DbSU           string
	PBConfig       *pgbackrest.Config
	server         postgres.Config // validated before any service or file changes
}

const (
	// Stop retry configuration
	maxStopRetries    = 3
	initialRetryDelay = 2 * time.Second

	// Wait for PG to stop after Patroni stops
	pgStopWaitTime   = 5 * time.Second
	pgStopCheckCount = 6 // Check 6 times (total 30 seconds)

	// Wait for crash/archive recovery to finish after pg_ctl reports startup.
	pgRecoveryWaitTime    = 2 * time.Second
	pgRecoveryWaitTimeout = 120 * time.Second

	pitrFailurePhaseStop    = "stop"
	pitrFailurePhaseRestore = "restore"
	pitrFailurePhaseStart   = "start"
)

var (
	pitrDataDirOwnerAsDBSU         = dataDirOwnerAsDBSU
	pitrDataDirEmptyAsDBSU         = dataDirEmptyAsDBSU
	pitrCheckDataDirAsDBSU         = postgres.CheckDataDirAsDBSU
	pitrCheckPostgresRunningAsDBSU = postgres.CheckPostgresRunningAsDBSU
	pitrDBSUCommandOutput          = utils.DBSUCommandStdout
	pitrLoadPgBackRestInfo         = pgbackrest.LoadInfo
	pitrQueryRecoveryState         = queryRecoveryState
	pitrQueryPostRestoreState      = queryPostRestoreState
	pitrResolvePathAsDBSU          = utils.ResolvePathAsDBSU
	pitrRestore                    = pgbackrest.Restore
	pitrStartPostgres              = postgres.Start
	pitrPostgresCompactStatus      = postgres.PrintCompactStatusSummary
	pitrStopPostgres               = postgres.Stop
	pitrSleep                      = time.Sleep
	pitrGetPgClient                = postgres.GetPgClient
)

// PITRError represents a typed error with a semantic PITR error code.
type PITRError struct {
	Code int
	Err  error
}

func (e *PITRError) Error() string {
	if e != nil && e.Err != nil {
		return e.Err.Error()
	}
	return "pitr error"
}

func (e *PITRError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

func (e *PITRError) StatusCode() int {
	if e == nil {
		return 0
	}
	return e.Code
}

type workflowOutcome struct {
	state             *SystemState
	patroniWasStopped bool
	postgresStarted   bool
	failurePhase      string
	err               error
}

// childOutput leaves native streams attached in text mode and scopes all
// nested process output to the discard writer for quiet recovery.
func (opts *Options) childOutput() io.Writer {
	if opts != nil && opts.Quiet {
		return io.Discard
	}
	return nil
}

func pitrOutputWriter(opts *Options) io.Writer {
	return utils.DiagnosticWriter(opts.childOutput())
}

// runWorkflow executes the shared PITR pipeline for both text (Execute) and
// structured (ExecuteResult) modes using an explicit output writer rather than
// mutating process-global os.Stderr.
func runWorkflow(opts *Options, showPlan bool, out io.Writer) workflowOutcome {
	var outcome workflowOutcome
	state, err := preCheck(opts)
	if err != nil {
		outcome.err = err
		return outcome
	}
	outcome.state = state
	if opts.Plan {
		return outcome
	}

	if showPlan {
		writeExecutionPlan(out, state, opts)
	}

	if !opts.Yes {
		if err := utils.Confirm("This will overwrite the current database!", "PITR"); err != nil {
			outcome.err = &PITRError{Code: output.CodePITRConfirmationRequired, Err: err}
			return outcome
		}
	}

	if shouldManagePatroni(state.PatroniActive, state.SideRestore) {
		if pitrErr := stopPatroniTo(out, opts.childOutput()); pitrErr != nil {
			outcome.err = pitrErr
			return outcome
		}
		outcome.patroniWasStopped = true
	}

	if pitrErr := ensurePostgresStoppedTo(out, state, opts, outcome.patroniWasStopped); pitrErr != nil {
		if outcome.patroniWasStopped {
			outcome.failurePhase = pitrFailurePhaseStop
		}
		outcome.err = pitrErr
		return outcome
	}

	if pitrErr := executeRestoreTo(out, state, opts); pitrErr != nil {
		outcome.failurePhase = pitrFailurePhaseRestore
		outcome.err = pitrErr
		return outcome
	}

	if !opts.NoRestart {
		if pitrErr := startPostgresTo(out, state, opts); pitrErr != nil {
			outcome.failurePhase = pitrFailurePhaseStart
			outcome.err = pitrErr
			return outcome
		}
		outcome.postgresStarted = true
	}

	if pitrErr := postRestoreTo(out, state, opts, outcome.patroniWasStopped, outcome.postgresStarted); pitrErr != nil {
		outcome.err = pitrErr
		return outcome
	}

	return outcome
}

// Pin relative clocks on a private copy before checks, confirmation or service
// changes. A restore that crosses midnight must keep the reviewed date.
func withRecoveryTime(opts *Options) *Options {
	if opts == nil || opts.Time == "" {
		return opts
	}
	pinned := *opts
	pinned.Time = pgbackrest.NormalizeRestoreTime(opts.Time)
	return &pinned
}

// Execute performs the PITR workflow for text CLI mode.
func Execute(opts *Options) error {
	opts = withRecoveryTime(opts)
	out := pitrOutputWriter(opts)
	outcome := runWorkflow(opts, true, out)
	if outcome.err != nil {
		if outcome.failurePhase != "" {
			writePITRFailureGuidance(out, outcome.state, opts, outcome.patroniWasStopped, outcome.failurePhase)
		}
		if pe, ok := outcome.err.(*PITRError); ok {
			return &utils.ExitCodeError{Code: output.ExitCode(pe.Code), Err: pe}
		}
		return outcome.err
	}
	if opts.Plan {
		return output.RenderPlan(BuildPlan(outcome.state, opts))
	}
	return nil
}

// ExecuteResult performs the PITR workflow and returns a structured Result.
func ExecuteResult(opts *Options) *output.Result {
	if err := ValidateOptions(opts); err != nil {
		return output.Fail(output.CodePITRInvalidArgs, err.Error())
	}
	opts = withRecoveryTime(opts)
	if !opts.Plan && !opts.Yes {
		cfg, _, err := pgbackrest.ConfirmationConfig(pgbackrestConfigFromPITR(opts))
		if err != nil {
			return output.Fail(output.CodePITRPrecheckFailed, err.Error())
		}
		return output.Fail(output.CodePITRConfirmationRequired, "pitr requires explicit confirmation").
			WithDetail("structured output mode does not prompt interactively; rerun with --yes to execute or --plan to preview").
			WithData(map[string]output.OperationMeta{"operation": ConfirmationOperation()}).
			WithNextActions(ConfirmationNextActions(withSelectedStanza(opts, cfg))...)
	}
	quiet := *opts
	quiet.Quiet = true
	startTime := time.Now()
	out := runWorkflow(&quiet, false, pitrOutputWriter(&quiet))
	if out.err != nil {
		if pe, ok := out.err.(*PITRError); ok {
			if out.failurePhase != "" {
				return pitrFailureResult(pe, out.state, opts, out.patroniWasStopped, out.failurePhase)
			}
			return output.Fail(pe.Code, pe.Error())
		}
		return output.Fail(output.CodePITRPrecheckFailed, out.err.Error())
	}

	if opts.Plan {
		return output.OK("PITR plan", BuildPlan(out.state, opts))
	}
	endTime := time.Now()
	postState := collectPostRestoreState(out.state, out.postgresStarted)
	return newPITRSuccessResult(out.state, opts, out.patroniWasStopped, out.postgresStarted, startTime, endTime, postState)
}
