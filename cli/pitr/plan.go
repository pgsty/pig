package pitr

import (
	"fmt"
	"io"
	"strconv"
	"strings"

	"pig/cli/pgbackrest"
	"pig/internal/output"
	"pig/internal/utils"
)

type pitrPlanStep struct {
	description string
	skipped     bool
}

// buildPlanSteps is the single source of truth for PITR execution steps shared
// between the human-readable text plan and structured output.Plan.Actions.
func buildPlanSteps(state *SystemState, opts *Options) []pitrPlanStep {
	if state == nil || opts == nil {
		return nil
	}
	managePatroni := shouldManagePatroni(state.PatroniActive, state.SideRestore)
	steps := []pitrPlanStep{}

	if managePatroni {
		steps = append(steps, pitrPlanStep{description: "Stop Patroni service"})
	} else if state.PatroniActive && state.SideRestore {
		steps = append(steps, pitrPlanStep{description: "Leave Patroni running (custom data directory)", skipped: true})
	}

	if state.PGRunning || managePatroni {
		steps = append(steps, pitrPlanStep{description: "Ensure PostgreSQL is stopped"})
	}

	steps = append(steps, pitrPlanStep{description: "Execute pgBackRest restore"})

	if !opts.NoRestart {
		steps = append(steps, pitrPlanStep{description: "Start PostgreSQL"})
		if shouldWaitForRecoveryComplete(opts) {
			steps = append(steps, pitrPlanStep{description: "Wait for PostgreSQL recovery to complete"})
		}
	} else {
		steps = append(steps, pitrPlanStep{description: "Skip PostgreSQL start (--no-restart)", skipped: true})
	}

	steps = append(steps, pitrPlanStep{description: "Print post-restore guidance"})
	return steps
}

func writeExecutionPlan(w io.Writer, state *SystemState, opts *Options) {
	fmt.Fprintf(w, "\n%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
	fmt.Fprintf(w, "%s PITR Execution Plan%s\n", utils.ColorBold, utils.ColorReset)
	fmt.Fprintf(w, "%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)

	// Current state
	fmt.Fprintf(w, "\n%sCurrent State:%s\n", utils.ColorBold, utils.ColorReset)
	fmt.Fprintf(w, "  Data Directory:  %s\n", state.DataDir)
	fmt.Fprintf(w, "  Database User:   %s\n", state.DbSU)
	if state.server.ServerPath != "" {
		fmt.Fprintf(w, "  Server:          %s\n", state.server.ServerPath)
	}

	if state.PatroniActive && state.SideRestore {
		fmt.Fprintf(w, "  Patroni Service: %sactive%s (left running for custom data dir)\n", utils.ColorGreen, utils.ColorReset)
	} else if state.PatroniActive {
		fmt.Fprintf(w, "  Patroni Service: %sactive%s\n", utils.ColorGreen, utils.ColorReset)
	} else {
		fmt.Fprintf(w, "  Patroni Service: %sinactive%s\n", utils.ColorYellow, utils.ColorReset)
	}

	if state.PGRunning && state.PGPID <= 0 {
		fmt.Fprintf(w, "  PostgreSQL:      %sunknown%s (running state could not be determined)\n", utils.ColorYellow, utils.ColorReset)
	} else if state.PGRunning {
		fmt.Fprintf(w, "  PostgreSQL:      %srunning%s (PID: %d)\n", utils.ColorGreen, utils.ColorReset, state.PGPID)
	} else {
		fmt.Fprintf(w, "  PostgreSQL:      %sstopped%s\n", utils.ColorYellow, utils.ColorReset)
	}

	// Recovery target
	fmt.Fprintf(w, "\n%sRecovery Target:%s\n", utils.ColorBold, utils.ColorReset)
	fmt.Fprintf(w, "  %s\n", getTargetDescription(opts))
	if opts.Set != "" {
		fmt.Fprintf(w, "  Backup Set: %s\n", opts.Set)
	}
	if opts.Exclusive {
		fmt.Fprintf(w, "  Mode: exclusive (stop before target)\n")
	}
	if opts.TargetAction != "" {
		fmt.Fprintf(w, "  Target action: %s\n", opts.TargetAction)
	}
	if opts.TargetTimeline != "" {
		fmt.Fprintf(w, "  Target timeline: %s\n", opts.TargetTimeline)
	}
	if opts.ForceStop {
		fmt.Fprintf(w, "  Force stop: yes (allow immediate stop / kill fallback)\n")
	}

	// Execution steps
	fmt.Fprintf(w, "\n%sExecution Steps:%s\n", utils.ColorBold, utils.ColorReset)
	stepNum := 1
	for _, s := range buildPlanSteps(state, opts) {
		if s.skipped {
			fmt.Fprintf(w, "  [-] %s\n", s.description)
			continue
		}
		fmt.Fprintf(w, "  [%d] %s\n", stepNum, s.description)
		stepNum++
	}

	fmt.Fprintf(w, "\n%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
}

func getTargetDescription(opts *Options) string {
	if opts.Default {
		return "Latest (end of WAL stream)"
	}
	if opts.Immediate {
		return "Backup consistency point"
	}
	if opts.Time != "" {
		return fmt.Sprintf("Time: %s", opts.Time)
	}
	if opts.Name != "" {
		return fmt.Sprintf("Restore point: %s", opts.Name)
	}
	if opts.LSN != "" {
		return fmt.Sprintf("LSN: %s", opts.LSN)
	}
	if opts.XID != "" {
		return fmt.Sprintf("XID: %s", opts.XID)
	}
	return "Unknown"
}

// Plan builds a plan with pre-check validation for CLI plan mode.
func Plan(opts *Options) (*output.Plan, error) {
	state, err := preCheck(opts)
	if err != nil {
		return nil, err
	}
	return BuildPlan(state, opts), nil
}

func withSelectedStanza(opts *Options, cfg *pgbackrest.Config) *Options {
	if opts == nil || cfg == nil || opts.Stanza != "" || cfg.Stanza == "" {
		return opts
	}
	pinned := *opts
	pinned.Stanza = cfg.Stanza
	return &pinned
}

// BuildPlan constructs a structured execution plan for PITR.
// The plan content must remain consistent with actual execution steps (NFR9).
func BuildPlan(state *SystemState, opts *Options) *output.Plan {
	opts = withSelectedStanza(withRecoveryTime(opts), statePBConfig(state))
	return &output.Plan{
		Command:       buildCommand(opts),
		Boundary:      buildPITRBoundary(state),
		Confirmation:  "required",
		Actions:       buildActions(state, opts),
		Affects:       buildAffects(state, opts),
		Expected:      buildExpected(state, opts),
		Risks:         buildRisks(state, opts),
		Preconditions: buildPreconditions(state, opts),
		Verifications: buildVerifications(state, opts),
		NextActions:   buildPlanNextActions(state, opts),
	}
}

func buildPITRBoundary(state *SystemState) string {
	if state != nil && state.SideRestore {
		return "pitr:side-restore"
	}
	return "pitr:managed-recovery"
}

func buildActions(state *SystemState, opts *Options) []output.Action {
	steps := buildPlanSteps(state, opts)
	if len(steps) == 0 {
		return nil
	}
	actions := make([]output.Action, 0, len(steps))
	stepNum := 1
	for _, s := range steps {
		if s.skipped {
			continue
		}
		actions = append(actions, output.Action{Step: stepNum, Description: s.description})
		stepNum++
	}
	return actions
}

func buildAffects(state *SystemState, opts *Options) []output.Resource {
	if state == nil || opts == nil {
		return nil
	}
	managePatroni := shouldManagePatroni(state.PatroniActive, state.SideRestore)
	affects := []output.Resource{}

	if managePatroni {
		affects = append(affects, output.Resource{
			Type:   "service",
			Name:   "patroni",
			Impact: "stop",
			Detail: "cluster management paused",
		})
	}

	if state.PGRunning || managePatroni {
		affects = append(affects, output.Resource{
			Type:   "service",
			Name:   "postgresql",
			Impact: "stop",
		})
	}

	backupSet := "latest"
	if opts.Set != "" {
		backupSet = opts.Set
	}
	affects = append(affects, output.Resource{
		Type:   "backup",
		Name:   backupSet,
		Impact: "restore",
		Detail: "pgBackRest",
	})

	if target := getTargetDescription(opts); target != "" {
		affects = append(affects, output.Resource{
			Type:   "target",
			Name:   target,
			Impact: "recovery",
		})
	}

	affects = append(affects, output.Resource{
		Type:   "data_dir",
		Name:   state.DataDir,
		Impact: "overwrite",
		Detail: "data directory restored",
	})

	return affects
}

func buildPreconditions(state *SystemState, opts *Options) []output.Check {
	if state == nil || opts == nil {
		return nil
	}
	target := getTargetDescription(opts)
	preconditions := []output.Check{
		{Name: "recovery target", Status: "required", Detail: target},
		{Name: "data directory", Status: "required", Detail: state.DataDir + " must be accessible and in the expected initialization state"},
		{Name: "pgbackrest stanza", Status: "required", Detail: restoreStanzaForPlan(state)},
	}
	if state.SideRestore {
		preconditions = append(preconditions,
			output.Check{Name: "restart policy", Status: "required", Detail: "side restore requires --no-restart"},
			output.Check{Name: "service lifecycle", Status: "not-managed", Detail: "Patroni and managed PostgreSQL stay outside side restore lifecycle"},
		)
	} else {
		preconditions = append(preconditions,
			output.Check{Name: "managed data directory", Status: "required", Detail: state.ManagedDataDir},
			output.Check{Name: "service lifecycle", Status: "managed", Detail: "PITR may stop Patroni/PostgreSQL to restore the managed data directory"},
		)
	}
	if state.server.ServerPath != "" {
		preconditions = append(preconditions, output.Check{Name: "PostgreSQL server", Status: "ok", Detail: state.server.ServerPath})
	}
	return preconditions
}

func buildVerifications(state *SystemState, opts *Options) []output.Check {
	if state == nil || opts == nil {
		return nil
	}
	verifications := []output.Check{
		{Name: "restore command", Status: "pending", Detail: "pgBackRest restore exit status"},
		{Name: "post restore state", Status: "manual", Detail: "verify recovered data, LSN/timeline, and service state before resuming HA"},
	}
	if !opts.NoRestart && shouldWaitForRecoveryComplete(opts) {
		verifications = append(verifications, output.Check{
			Name: "recovery complete", Status: "pending", Detail: "pg_is_in_recovery() must become false on the restored instance",
		})
	}
	if shouldManagePatroni(state.PatroniActive, state.SideRestore) {
		verifications = append(verifications, output.Check{
			Name: "patroni state", Status: "manual", Detail: "Patroni remains stopped until the recovered state is validated",
		})
	}
	return verifications
}

func buildPlanNextActions(state *SystemState, opts *Options) []output.NextAction {
	if opts == nil {
		return nil
	}
	return []output.NextAction{
		{Command: buildCommandWith(opts, false, true), Reason: "execute PITR after explicit confirmation", Required: true},
		{Command: pigPBInfoCommand(statePBConfig(state)), Reason: "inspect available pgBackRest backup sets", Required: false},
	}
}

func ConfirmationOperation() output.OperationMeta {
	return output.OperationMeta{
		Module:       "pitr",
		Command:      "pitr",
		Boundary:     "pitr:restore",
		Risk:         "critical",
		Confirmation: "required",
		Executed:     false,
		DryRun:       false,
	}
}

func ConfirmationNextActions(opts *Options) []output.NextAction {
	opts = withRecoveryTime(opts)
	return []output.NextAction{
		{Command: buildCommandWith(opts, false, true), Reason: "execute PITR after explicit confirmation", Required: true},
		{Command: buildCommandWith(opts, true, false), Reason: "preview PITR prechecks and lifecycle steps", Required: false},
		{Command: pitrPBRestorePlanCommand(opts), Reason: "preview the low-level pgBackRest restore primitive", Required: false},
	}
}

func restoreStanzaForPlan(state *SystemState) string {
	if state != nil && state.PBConfig != nil && state.PBConfig.Stanza != "" {
		return state.PBConfig.Stanza
	}
	return "resolved pgBackRest stanza"
}

func buildExpected(state *SystemState, opts *Options) string {
	if state == nil || opts == nil {
		return ""
	}
	target := getTargetDescription(opts)
	expected := fmt.Sprintf("PostgreSQL restored to %s (data dir: %s)", target, state.DataDir)
	if opts.NoRestart {
		expected += "; PostgreSQL remains stopped"
	}
	if opts.TargetAction != "" {
		expected += "; target action " + opts.TargetAction
	}
	if opts.TargetTimeline != "" {
		expected += "; target timeline " + opts.TargetTimeline
	}
	if !opts.NoRestart && shouldWaitForRecoveryComplete(opts) {
		expected += "; waits for recovery completion"
	}
	return expected
}

func buildRisks(state *SystemState, opts *Options) []string {
	if state == nil || opts == nil {
		return nil
	}
	managePatroni := shouldManagePatroni(state.PatroniActive, state.SideRestore)
	risks := []string{
		"Current data directory will be overwritten",
	}

	if managePatroni {
		risks = append(risks, "Patroni will be stopped; HA management suspended and Patroni is not restarted or rejoined by this command")
	}
	if opts.NoRestart {
		risks = append(risks, "PostgreSQL will remain stopped after restore")
	}
	if opts.Exclusive {
		risks = append(risks, "Exclusive recovery stops before target; data beyond target not applied")
	}
	if opts.ForceStop {
		risks = append(risks, "Force stop may use immediate shutdown or SIGKILL if fast stop fails")
	}
	return risks
}

func buildCommand(opts *Options) string {
	return buildCommandWith(opts, opts != nil && opts.Plan, false)
}

func buildCommandWith(opts *Options, includePlan bool, includeYes bool) string {
	if opts == nil {
		return "pig pitr"
	}
	args := appendPITRTarget([]string{"pig", "pitr"}, opts)
	args = appendPITROptions(args, opts)
	if includeYes {
		args = append(args, "--yes")
	} else if opts.Yes {
		args = append(args, "-y")
	}
	if includePlan {
		args = append(args, "--plan")
	}
	if len(opts.ExtraArgs) > 0 {
		args = append(args, "--")
		for _, arg := range opts.ExtraArgs {
			args = append(args, utils.ShellQuoteArg(arg))
		}
	}
	return strings.Join(args, " ")
}

func appendPITRTarget(args []string, opts *Options) []string {
	switch {
	case opts.Default:
		return append(args, "-d")
	case opts.Immediate:
		return append(args, "-I")
	case opts.Time != "":
		return append(args, "-t", utils.ShellQuoteArg(pgbackrest.NormalizeRestoreTime(opts.Time)))
	case opts.Name != "":
		return append(args, "--name", utils.ShellQuoteArg(opts.Name))
	case opts.LSN != "":
		return append(args, "--lsn", utils.ShellQuoteArg(opts.LSN))
	case opts.XID != "":
		return append(args, "--xid", utils.ShellQuoteArg(opts.XID))
	}
	return args
}

func appendPITROptions(args []string, opts *Options) []string {
	if opts.Set != "" {
		args = append(args, "-b", utils.ShellQuoteArg(opts.Set))
	}
	if opts.NoRestart {
		args = append(args, "--no-restart")
	}
	if opts.Exclusive {
		args = append(args, "-X")
	}
	if opts.TargetAction != "" {
		args = append(args, "--target-action", utils.ShellQuoteArg(opts.TargetAction))
	}
	if opts.TargetTimeline != "" {
		args = append(args, "-T", utils.ShellQuoteArg(opts.TargetTimeline))
	}
	if opts.ForceStop {
		args = append(args, "--force-stop")
	}
	if opts.Timeout > 0 && recoveryWaitTimeout(opts) != pgRecoveryWaitTimeout {
		args = append(args, "--timeout", strconv.Itoa(opts.Timeout))
	}
	if opts.Stanza != "" {
		args = append(args, "-s", utils.ShellQuoteArg(opts.Stanza))
	}
	if opts.ConfigPath != "" {
		args = append(args, "-c", utils.ShellQuoteArg(opts.ConfigPath))
	}
	if opts.Repo != "" {
		args = append(args, "-r", utils.ShellQuoteArg(opts.Repo))
	}
	args = append(args, "-U", utils.ShellQuoteArg(utils.GetDBSU(opts.DbSU)))
	if opts.DataDir != "" {
		args = append(args, "-D", utils.ShellQuoteArg(opts.DataDir))
	}
	return args
}
