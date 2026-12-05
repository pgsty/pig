package pitr

import (
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"pig/cli/pgbackrest"
	"pig/cli/postgres"
	"pig/internal/output"
	"pig/internal/utils"
)

func pitrFailureResult(pitrErr *PITRError, state *SystemState, opts *Options, patroniWasStopped bool, phase string) *output.Result {
	code := output.CodePITRRestoreFailed
	message := "pitr failed"
	if pitrErr != nil {
		code = pitrErr.Code
		message = pitrErr.Error()
	}

	result := output.Fail(code, message)
	if detail := pitrFailureDetail(state, patroniWasStopped, phase); detail != "" {
		result.WithDetail(detail)
	}
	return result.WithNextActions(pitrFailureNextActions(state, opts, patroniWasStopped, phase)...)
}

func pitrFailureDetail(state *SystemState, patroniWasStopped bool, phase string) string {
	dataDir := postgres.DefaultPgData
	if state != nil && state.DataDir != "" {
		dataDir = state.DataDir
	}

	switch phase {
	case pitrFailurePhaseStop:
		return fmt.Sprintf("Patroni remains stopped. PostgreSQL could not be confirmed stopped at %s. The pgBackRest restore has not started.", dataDir)
	case pitrFailurePhaseRestore:
		if patroniWasStopped {
			return fmt.Sprintf("PITR restore failed after Patroni was stopped. Patroni remains stopped; data directory %s may be partially restored. Do NOT start Patroni until PITR is rerun or the recovered state is validated.", dataDir)
		}
		return fmt.Sprintf("PITR restore failed; data directory %s may be partially restored. Validate or rerun PITR before starting PostgreSQL.", dataDir)
	case pitrFailurePhaseStart:
		if patroniWasStopped {
			return fmt.Sprintf("PostgreSQL failed to start after PITR restore. Patroni remains stopped; validate data directory %s before starting Patroni.", dataDir)
		}
		return fmt.Sprintf("PostgreSQL failed to start after PITR restore. Validate data directory %s before declaring recovery complete.", dataDir)
	default:
		if patroniWasStopped {
			return "PITR failed after Patroni was stopped. Patroni remains stopped until the recovered state is validated."
		}
		return ""
	}
}

func pitrFailureNextActions(state *SystemState, opts *Options, patroniWasStopped bool, phase string) []output.NextAction {
	dataDir := postgres.DefaultPgData
	sideRestore := false
	if state != nil {
		if state.DataDir != "" {
			dataDir = state.DataDir
		}
		sideRestore = state.SideRestore
	}

	actions := []output.NextAction{}
	if patroniWasStopped {
		actions = append(actions, output.NextAction{
			Command:  "systemctl status patroni",
			Reason:   "Confirm Patroni remains stopped before deciding how to recover",
			Required: false,
		})
	}
	switch phase {
	case pitrFailurePhaseStop:
		actions = append(actions, output.NextAction{Command: pigPgCommand("status", dataDir), Reason: "Inspect PostgreSQL before retrying the stop"})
	case pitrFailurePhaseRestore:
		actions = append(actions, output.NextAction{
			Command:  pigPBLogShowCommand(statePBConfig(state)),
			Reason:   "Inspect pgBackRest restore failure logs",
			Required: false,
		})
	case pitrFailurePhaseStart:
		actions = append(actions, postgresLogInspectAction(dataDir, sideRestore))
	}
	actions = append(actions, output.NextAction{
		Command:  buildCommandWith(withSelectedStanza(opts, statePBConfig(state)), false, true),
		Reason:   "After fixing the failure, rerun PITR to restore a clean target state before starting Patroni",
		Required: false,
	})
	return actions
}

func writePITRFailureGuidance(w io.Writer, state *SystemState, opts *Options, patroniWasStopped bool, phase string) {
	detail := pitrFailureDetail(state, patroniWasStopped, phase)
	actions := pitrFailureNextActions(state, opts, patroniWasStopped, phase)
	if detail == "" && len(actions) == 0 {
		return
	}
	if detail != "" {
		fmt.Fprintf(w, "\n%sWARNING: %s%s\n", utils.ColorYellow, detail, utils.ColorReset)
	}
	if len(actions) > 0 {
		fmt.Fprintf(w, "\nSuggested next actions:\n")
		for _, action := range actions {
			if action.Command != "" {
				fmt.Fprintf(w, "  %s\n", action.Command)
			}
		}
	}
}

func postRestoreTo(w io.Writer, state *SystemState, opts *Options, patroniWasStopped bool, postgresStarted bool) *PITRError {
	if shouldPrintPostRestoreStatus(opts, postgresStarted) {
		if err := printPostRestoreStatus(state); err != nil {
			return &PITRError{Code: output.CodePITRPostFailed, Err: fmt.Errorf("failed to print post-restore PostgreSQL status: %w", err)}
		}
	}
	if err := writePostRestoreGuidance(w, state, opts, patroniWasStopped); err != nil {
		return &PITRError{Code: output.CodePITRPostFailed, Err: fmt.Errorf("failed to write post-restore guidance: %w", err)}
	}
	return nil
}

func shouldPrintPostRestoreStatus(opts *Options, postgresStarted bool) bool {
	return postgresStarted && (opts == nil || !opts.Quiet)
}

func printPostRestoreStatus(state *SystemState) error {
	cfg := &postgres.Config{}
	if state != nil {
		cfg.PgData = state.DataDir
		cfg.DbSU = state.DbSU
	}
	pitrPostgresCompactStatus(cfg)
	return nil
}

func writePostRestoreGuidance(w io.Writer, state *SystemState, opts *Options, patroniWasStopped bool) error {
	// Fail fast if output writer is unavailable so post-restore errors can be surfaced.
	if _, err := fmt.Fprint(w, ""); err != nil {
		return err
	}

	fmt.Fprintf(w, "\n%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
	fmt.Fprintf(w, "%s PITR Complete%s\n", utils.ColorBold, utils.ColorReset)
	fmt.Fprintf(w, "%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)

	actions := buildPostRestoreNextActions(state, opts, patroniWasStopped)
	for i, action := range actions {
		reason := action.Reason
		if reason == "" {
			reason = "Next action"
		}
		fmt.Fprintf(w, "\n%s[%d] %s:%s\n", utils.ColorBold, i+1, reason, utils.ColorReset)
		if action.Command != "" {
			fmt.Fprintf(w, "   %s\n", action.Command)
		}
	}

	fmt.Fprintf(w, "\n%s══════════════════════════════════════════════════════════════════%s\n", utils.ColorCyan, utils.ColorReset)
	return nil
}

func buildPostRestoreNextActions(state *SystemState, opts *Options, patroniWasStopped bool) []output.NextAction {
	if opts == nil {
		opts = &Options{}
	}
	dataDir := postgres.DefaultPgData
	managedDir := postgres.DefaultPgData
	sideRestore := false
	if state != nil {
		if state.DataDir != "" {
			dataDir = state.DataDir
		}
		if state.ManagedDataDir != "" {
			managedDir = state.ManagedDataDir
		}
		sideRestore = state.SideRestore
	} else if opts.DataDir != "" {
		dataDir = opts.DataDir
		sideRestore, _ = classifyPITRSideRestore(dataDir, managedDir, nil)
	}
	if managedDir == "" {
		managedDir = postgres.DefaultPgData
	}

	targetAction := opts.TargetAction
	shutdownTarget := targetAction == "shutdown"
	needsManualPromote := targetAction != "promote" && !opts.Default && !shutdownTarget

	if sideRestore {
		return buildSideRestoreNextActions(dataDir, statePBConfig(state), opts, shutdownTarget, needsManualPromote)
	}
	return buildManagedRestoreNextActions(dataDir, statePBConfig(state), opts, patroniWasStopped, shutdownTarget, needsManualPromote)
}

func buildSideRestoreNextActions(dataDir string, pbConfig *pgbackrest.Config, opts *Options, shutdownTarget bool, needsManualPromote bool) []output.NextAction {
	actions := []output.NextAction{}
	quotedDataDir := utils.ShellQuoteArg(dataDir)
	if shutdownTarget {
		if opts.NoRestart {
			actions = append(actions, output.NextAction{
				Command:  fmt.Sprintf("pg_ctl -D %s -o \"-p 5433\" start", quotedDataDir),
				Reason:   "Start PostgreSQL to complete recovery shutdown; port 5433 is an example, replace it if occupied",
				Required: true,
			})
		}
		actions = append(actions,
			output.NextAction{Command: fmt.Sprintf("pg_ctl -D %s status", quotedDataDir), Reason: "Verify recovery shutdown", Required: false},
			postgresLogInspectAction(dataDir, true),
			output.NextAction{Command: pgbackrest.SideRestoreStanzaCreateCommand(pbConfig, dataDir), Reason: "Only if converting this side directory into a managed cluster, re-create pgBackRest stanza", Required: false},
		)
		return actions
	}

	if opts.NoRestart {
		actions = append(actions, output.NextAction{
			Command:  fmt.Sprintf("pg_ctl -D %s -o \"-p 5433\" start", quotedDataDir),
			Reason:   "Start PostgreSQL on an alternate port because restored config keeps the original port; 5433 is an example, replace it if occupied",
			Required: true,
		})
	}
	actions = append(actions, output.NextAction{
		Command: fmt.Sprintf("pg_ctl -D %s status", quotedDataDir), Reason: "Verify recovered data", Required: false,
	})
	if needsManualPromote {
		actions = append(actions, output.NextAction{
			Command: fmt.Sprintf("pg_ctl -D %s promote", quotedDataDir), Reason: "If satisfied, promote to primary", Required: false,
		})
	}
	actions = append(actions, output.NextAction{
		Command: pgbackrest.SideRestoreStanzaCreateCommand(pbConfig, dataDir), Reason: "Only if converting this side directory into a managed cluster, re-create pgBackRest stanza", Required: false,
	})
	return actions
}

func buildManagedRestoreNextActions(dataDir string, _ *pgbackrest.Config, opts *Options, patroniWasStopped bool, shutdownTarget bool, needsManualPromote bool) []output.NextAction {
	actions := []output.NextAction{}
	if shutdownTarget {
		if opts.NoRestart {
			actions = append(actions, output.NextAction{
				Command:  pigPgCommand("start", dataDir),
				Reason:   "Start PostgreSQL to complete recovery shutdown; PostgreSQL reaches the recovery target and exits because target-action=shutdown",
				Required: true,
			})
		}
		actions = append(actions, postgresLogInspectAction(dataDir, false))
		if patroniWasStopped {
			actions = append(actions, output.NextAction{Command: "systemctl status patroni", Reason: "Keep Patroni stopped until the recovered state is validated", Required: false})
		}
		return actions
	}

	if opts.NoRestart {
		actions = append(actions, output.NextAction{Command: pigPgCommand("start", dataDir), Reason: "Start PostgreSQL", Required: true})
	}
	actions = append(actions, output.NextAction{Command: psqlCommand(dataDir), Reason: "Verify recovered data", Required: false})
	if needsManualPromote {
		actions = append(actions, output.NextAction{Command: pigPgCommand("promote", dataDir), Reason: "If satisfied, promote to primary", Required: false})
	}
	if patroniWasStopped {
		actions = append(actions, output.NextAction{
			Command: "pig pt start",
			Reason:  "Launch Patroni to resume HA; ensure data is correct before starting Patroni",
		})
	}
	actions = append(actions, output.NextAction{Command: pigPBBackupFullCommand(), Reason: "Recreate a full backup if necessary", Required: false})
	return actions
}

func statePBConfig(state *SystemState) *pgbackrest.Config {
	if state == nil {
		return nil
	}
	return state.PBConfig
}

func pigPgCommand(subcommand string, dataDir string) string {
	parts := []string{"pig", "pg", subcommand}
	if !isDefaultManagedDataDir(dataDir) {
		parts = append(parts, "-D", utils.ShellQuoteArg(dataDir))
	}
	return strings.Join(parts, " ")
}

func psqlCommand(dataDir string) string {
	if isDefaultManagedDataDir(dataDir) {
		return "psql"
	}
	return pigPgCommand("psql", dataDir)
}

func pigPBBackupFullCommand() string {
	return "pig pb backup full"
}

func pigPBLogShowCommand(cfg *pgbackrest.Config) string {
	return pigPBCommand("log show", cfg)
}

func pigPBInfoCommand(cfg *pgbackrest.Config) string {
	return pigPBCommand("info", cfg)
}

func pigPBCommand(subcommand string, cfg *pgbackrest.Config) string {
	parts := []string{"pig", "pb", subcommand}
	if cfg != nil {
		if cfg.Stanza != "" {
			parts = append(parts, "-s", utils.ShellQuoteArg(cfg.Stanza))
		}
		if cfg.ConfigPath != "" && cfg.ConfigPath != pgbackrest.DefaultConfigPath {
			parts = append(parts, "-c", utils.ShellQuoteArg(cfg.ConfigPath))
		}
		if cfg.Repo != "" {
			parts = append(parts, "-r", utils.ShellQuoteArg(cfg.Repo))
		}
		if cfg.DbSU != "" {
			parts = append(parts, "-U", utils.ShellQuoteArg(cfg.DbSU))
		}
	}
	return strings.Join(parts, " ")
}

func postgresLogInspectAction(dataDir string, sideRestore bool) output.NextAction {
	if dataDir == "" {
		dataDir = postgres.DefaultPgData
	}
	if sideRestore {
		logDir := filepath.Join(dataDir, "log")
		quotedLogDir := utils.ShellQuoteArg(logDir)
		return output.NextAction{
			Command:  fmt.Sprintf("tail -100 %s/*.csv %s/*.log", quotedLogDir, quotedLogDir),
			Reason:   "Inspect PostgreSQL logs in the side restore data directory",
			Required: false,
		}
	}
	if isDefaultManagedDataDir(dataDir) {
		return output.NextAction{Command: "pig pg log show", Reason: "Inspect PostgreSQL logs before next start", Required: false}
	}
	return output.NextAction{
		Command:  "pig pg log show --log-dir " + utils.ShellQuoteArg(filepath.Join(dataDir, "log")),
		Reason:   "Inspect PostgreSQL logs before next start; adjust --log-dir if restored config uses an absolute log_directory",
		Required: false,
	}
}

func pitrPBRestorePlanCommand(opts *Options) string {
	if opts == nil {
		opts = &Options{}
	}
	return pgbackrest.RestoreCommand(pgbackrestConfigFromPITR(opts), restoreOptionsFromPITR(opts), true, false)
}

func isDefaultManagedDataDir(dataDir string) bool {
	return dataDir == "" || filepath.Clean(dataDir) == filepath.Clean(postgres.DefaultPgData)
}
