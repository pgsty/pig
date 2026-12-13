/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Plan building for pg restart/stop commands.
*/
package postgres

import (
	"fmt"
	"strconv"

	"pig/internal/output"
	"pig/internal/utils"
)

const patroniPgCtlPrimitiveRisk = "This pg_ctl primitive does not coordinate Patroni, DCS, failover, or client routing; use pig pt or pig pitr when Patroni manages this PGDATA"

// BuildRestartPlan previews a restart, including the options used to start again.
func BuildRestartPlan(cfg *Config, opts *RestartOptions) *output.Plan {
	if opts == nil {
		opts = &RestartOptions{}
	}
	return shutdownPlan{action: "restart", mode: opts.Mode, timeout: opts.Timeout, noWait: opts.NoWait, options: opts.Options}.build(cfg)
}

// BuildStopPlan previews a stop. Stopping a stopped instance is idempotent.
func BuildStopPlan(cfg *Config, opts *StopOptions) *output.Plan {
	if opts == nil {
		opts = &StopOptions{}
	}
	return shutdownPlan{action: "stop", mode: opts.Mode, timeout: opts.Timeout, noWait: opts.NoWait}.build(cfg)
}

// Generate the preview and the suggested execution from the same arguments.
type shutdownPlan struct {
	action, mode, options string
	timeout               int
	noWait                bool
}

func (p shutdownPlan) command(cfg *Config) string {
	args := appendPgTargetCommandFlags([]string{"pig", "pg", p.action}, cfg)
	args = append(args, "-m", p.mode)
	if p.timeout > 0 {
		args = append(args, "-t", strconv.Itoa(p.timeout))
	}
	if p.noWait {
		args = append(args, "--no-wait")
	}
	if p.options != "" {
		args = append(args, "-O", p.options)
	}
	return utils.ShellQuoteArgs(args)
}

func (p shutdownPlan) build(cfg *Config) *output.Plan {
	mode, err := NormalizeStopMode(p.mode)
	if err != nil {
		return &output.Plan{Expected: err.Error(), Preconditions: []output.Check{{Name: "mode", Status: "failed", Detail: err.Error()}}}
	}
	p.mode = mode
	dataDir := GetPgData(cfg)
	running, pid, _, probeErr := checkPostgresRunningAsDBSUWithError(GetDbSU(cfg), dataDir)
	plan := p.fromState(cfg, dataDir, running, pid)
	command := plan.Command
	plan.Command += " --plan"
	plan.Boundary = pgLocalBoundary
	plan.Confirmation = "recommended"
	plan.Preconditions = []output.Check{
		{Name: "data_dir", Status: "planned", Detail: dataDir},
		postgresRunningCheck(running, pid, probeErr),
		{Name: "boundary", Status: "local-only", Detail: "does not manage Patroni, DCS, VIP, or client routing"},
	}
	next := output.NextAction{Command: command, Reason: "execute " + p.action + " after reviewing the plan", Required: running}
	patroni := output.NextAction{Command: "pig pt pause --help", Reason: "review native Patroni pause syntax when Patroni owns this instance"}
	var req ctlRequirements
	if p.action == "restart" {
		req = restartRequirements(&RestartOptions{Options: p.options})
		patroni = output.NextAction{Command: "pig pt restart --help", Reason: "review native Patroni-managed restart syntax when Patroni owns this instance"}
		if !running {
			next.Reason = "not running; restart execution will be refused until PostgreSQL is started"
		}
	}
	if probeErr != nil {
		plan.Expected = "PostgreSQL running state is unknown; " + p.action + " will be refused until it can be determined"
		next.Reason = plan.Expected
	} else if running {
		checkLifecycleTools(plan, cfg, &next, req)
	}
	plan.NextActions = []output.NextAction{next, patroni}
	return plan
}

func (p shutdownPlan) fromState(cfg *Config, dataDir string, running bool, pid int) *output.Plan {
	plan := &output.Plan{
		Command: p.command(cfg),
		Affects: buildLifecycleAffects(p.action, dataDir, running, pid),
		Actions: buildStopActions(running, p.mode),
	}
	if p.action == "restart" {
		if running {
			plan.Actions = append(plan.Actions, output.Action{Step: 2, Description: "Start PostgreSQL server"})
		}
		plan.Expected = buildRestartExpected(dataDir, running)
		plan.Risks = buildRestartRisks(running)
	} else {
		plan.Expected = buildStopExpected(dataDir, running)
		plan.Risks = buildStopRisks(running, p.mode)
	}
	return plan
}

func buildLifecycleAffects(impact, dataDir string, running bool, pid int) []output.Resource {
	affects := []output.Resource{}

	affects = append(affects, output.Resource{
		Type:   "directory",
		Name:   dataDir,
		Impact: impact,
		Detail: "data directory",
	})

	if running {
		affects = append(affects, output.Resource{
			Type:   "service",
			Name:   "postgresql",
			Impact: impact,
			Detail: fmt.Sprintf("PID %d will be terminated", pid),
		})
		affects = append(affects, output.Resource{
			Type:   "connection",
			Name:   "active sessions",
			Impact: "terminate",
			Detail: "all client connections will be disconnected",
		})
	}

	return affects
}

func buildRestartExpected(dataDir string, running bool) string {
	if running {
		return fmt.Sprintf("PostgreSQL restarted (data_dir: %s)", dataDir)
	}
	return fmt.Sprintf("PostgreSQL is not running; restart will be refused (data_dir: %s; use 'pig pg start' to start a stopped server)", dataDir)
}

func buildRestartRisks(running bool) []string {
	if !running {
		return nil
	}
	return []string{
		"All active connections will be terminated",
		"In-flight transactions will be rolled back",
		"Write operations will be temporarily unavailable",
		patroniPgCtlPrimitiveRisk,
	}
}

func checkLifecycleTools(plan *output.Plan, cfg *Config, next *output.NextAction, req ctlRequirements) {
	check := output.Check{Name: "pg_ctl", Status: "ok"}
	pg, err := getPgCtlInstall(cfg, req)
	if err != nil {
		check.Status, check.Detail = "failed", err.Error()
		plan.Expected = err.Error()
		plan.Actions = []output.Action{}
		next.Required, next.Reason = false, plan.Expected
	} else {
		check.Detail = pg.PgCtl()
	}
	plan.Preconditions = append(plan.Preconditions, check)
}

func postgresRunningCheck(running bool, pid int, err error) output.Check {
	check := output.Check{Name: "postgres running", Status: boolStatus(running), Detail: "not running"}
	if err != nil {
		check.Status, check.Detail = "unknown", "running state is unknown: "+err.Error()
	} else if running {
		check.Detail = fmt.Sprintf("pid=%d", pid)
	}
	return check
}

func buildStopActions(running bool, mode string) []output.Action {
	if !running {
		// Instance already stopped, no actions needed
		return []output.Action{}
	}

	return []output.Action{
		{
			Step:        1,
			Description: fmt.Sprintf("Stop PostgreSQL server (mode: %s)", mode),
		},
	}
}

func buildStopExpected(dataDir string, running bool) string {
	if !running {
		return fmt.Sprintf("PostgreSQL already stopped (data_dir: %s)", dataDir)
	}
	return fmt.Sprintf("PostgreSQL stopped (data_dir: %s)", dataDir)
}

func buildStopRisks(running bool, mode string) []string {
	if !running {
		return nil
	}

	risks := []string{
		"All active connections will be terminated",
		"Write operations will become unavailable",
		patroniPgCtlPrimitiveRisk,
	}

	switch mode {
	case "smart":
		risks = append(risks, "Server waits for clients to disconnect (may take time)")
	case "immediate":
		risks = append(risks, "Immediate shutdown may require recovery on next start")
	}

	return risks
}

func appendPgTargetCommandFlags(args []string, cfg *Config) []string {
	if cfg == nil {
		return args
	}
	if cfg.PgVersion > 0 {
		args = append(args, "--version", strconv.Itoa(cfg.PgVersion))
	}
	if cfg.PgData != "" {
		args = append(args, "-D", cfg.PgData)
	}
	if cfg.DbSU != "" {
		args = append(args, "--dbsu", cfg.DbSU)
	}
	return args
}

// BuildInitCommand preserves the selected target and initdb options when
// suggesting a retry after explicit confirmation.
func BuildInitCommand(cfg *Config, opts *InitOptions, includeYes bool) string {
	if opts.hasPrivateArgs() {
		return ""
	}
	args := appendPgTargetCommandFlags([]string{"pig", "pg", "init"}, cfg)
	if cfg == nil || cfg.DbSU == "" {
		args = append(args, "--dbsu", GetDbSU(cfg))
	}
	if opts == nil {
		opts = &InitOptions{}
	}
	if opts.Encoding != "" {
		args = append(args, "--encoding", opts.Encoding)
	}
	if opts.Locale != "" {
		args = append(args, "--locale", opts.Locale)
	}
	if opts.Checksum {
		args = append(args, "--data-checksum")
	}
	if opts.NoDataChecksums {
		args = append(args, "--no-data-checksums")
	}
	if opts.Force {
		args = append(args, "--force")
	}
	if includeYes {
		args = append(args, "--yes")
	}
	if len(opts.ExtraArgs) > 0 {
		args = append(args, "--")
		args = append(args, opts.ExtraArgs...)
	}
	return utils.ShellQuoteArgs(args)
}
