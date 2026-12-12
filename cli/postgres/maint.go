/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

PostgreSQL maintenance operations: vacuum, analyze, freeze, repack
*/
package postgres

import (
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"pig/internal/utils"

	"github.com/sirupsen/logrus"
)

var (
	maintGetAllDatabases    = GetAllDatabases
	maintRunPsqlMaintenance = RunPsqlMaintenance
)

// ============================================================================
// Common Maintenance Options
// ============================================================================

// MaintOptions contains common options for maintenance commands
type MaintOptions struct {
	All     bool   // process all databases
	Schema  string // schema name
	Table   string // table name
	Verbose bool   // verbose output
}

// ============================================================================
// SQL Execution Helpers
// ============================================================================

// RunPsqlMaintenance runs a maintenance SQL command
func RunPsqlMaintenance(cfg *Config, dbname, sql string) error {
	if err := ValidateMaintenanceDatabase(dbname); err != nil {
		return err
	}
	dbsu := GetDbSU(cfg)
	pg, err := GetPgClient(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	if dbname == "" {
		dbname = "postgres"
	}

	cmdArgs, err := appendDataDirConnArgs([]string{pg.Psql()}, cfg)
	if err != nil {
		return err
	}
	cmdArgs = append(cmdArgs, "-d", dbname, "-c", sql)
	utils.PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// GetAllDatabases returns list of all user databases
func GetAllDatabases(cfg *Config) ([]string, error) {
	dbsu := GetDbSU(cfg)
	pg, err := GetPgClient(cfg)
	if err != nil {
		return nil, err
	}

	// Build command args
	cmdArgs, err := appendDataDirConnArgs([]string{pg.Psql()}, cfg)
	if err != nil {
		return nil, err
	}
	cmdArgs = append(cmdArgs, "-X", "-d", "postgres", "-t", "-A", "-0", "-c",
		"SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname")

	// Capture stdout only so diagnostics cannot become database names.
	output, err := utils.DBSUCommandStdout(dbsu, cmdArgs)
	if err != nil {
		return nil, err
	}

	// psql -0 separates records with NUL. Spaces and newlines are part of names.
	var dbs []string
	for output != "" {
		name, rest, ok := strings.Cut(output, "\x00")
		if !ok || name == "" {
			return nil, fmt.Errorf("invalid database list from psql")
		}
		dbs = append(dbs, name)
		output = rest
	}
	return dbs, nil
}

// ============================================================================
// Common Maintenance Executor
// ============================================================================

// maintTask represents a maintenance task configuration
type maintTask struct {
	command  string // SQL command name (VACUUM, ANALYZE)
	options  string // SQL options string (e.g., "(VERBOSE, FREEZE)")
	taskName string // Display name for logging
	schema   string // Target schema (optional)
	table    string // Target table (optional)
}

func joinSQLParts(parts ...string) string {
	segments := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		segments = append(segments, part)
	}
	return strings.Join(segments, " ")
}

func buildMaintSQL(task *maintTask) string {
	if task == nil {
		return ""
	}

	baseCommand := joinSQLParts(task.command, task.options)
	if task.table != "" {
		return joinSQLParts(baseCommand, joinTableRef(task.schema, task.table))
	}

	if task.schema != "" {
		return fmt.Sprintf(`DO $$ DECLARE r RECORD; BEGIN
FOR r IN SELECT schemaname, tablename FROM pg_tables WHERE schemaname = '%s'
LOOP EXECUTE '%s ' || quote_ident(r.schemaname) || '.' || quote_ident(r.tablename);
END LOOP; END $$`, utils.EscapeSQLString(task.schema), utils.EscapeSQLString(baseCommand))
	}

	return baseCommand
}

// runMaintAllDatabases executes a maintenance task on all databases
func runMaintAllDatabases(cfg *Config, task *maintTask) error {
	dbs, err := maintGetAllDatabases(cfg)
	if err != nil {
		return fmt.Errorf("failed to get databases: %w", err)
	}
	// Validate the entire list before logging names or changing any database.
	for _, db := range dbs {
		if err := ValidateMaintenanceDatabase(db); err != nil {
			return err
		}
	}
	var failures []string
	for _, db := range dbs {
		fmt.Printf("\n%s=== %s database: %s ===%s\n", utils.ColorCyan, task.taskName, db, utils.ColorReset)
		sql := buildMaintSQL(task)
		if err := maintRunPsqlMaintenance(cfg, db, sql); err != nil {
			logrus.Warnf("%s %s failed: %v", strings.ToLower(task.taskName), db, err)
			failures = append(failures, fmt.Sprintf("%s: %v", db, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%s failed for %d/%d database(s): %s",
			strings.ToLower(task.taskName), len(failures), len(dbs), strings.Join(failures, "; "))
	}
	return nil
}

// ValidateMaintenanceDatabase accepts literal database names, not libpq
// connection strings, which can override -h/-p and contain credentials.
func ValidateMaintenanceDatabase(dbname string) error {
	lower := strings.ToLower(strings.TrimSpace(dbname))
	if strings.Contains(dbname, "=") || strings.HasPrefix(lower, "postgresql://") || strings.HasPrefix(lower, "postgres://") {
		return fmt.Errorf("expected a literal database name (use the native client for connection strings)")
	}
	return nil
}

// validateMaintOptions validates common maintenance options.
func validateMaintOptions(dbname, schema, table string) error {
	if err := ValidateMaintenanceDatabase(dbname); err != nil {
		return err
	}
	if !utils.ValidateIdentifier(schema) {
		return fmt.Errorf("invalid schema name: %s", schema)
	}
	if !utils.ValidateIdentifier(table) {
		return fmt.Errorf("invalid table name: %s", table)
	}
	return nil
}

// ValidateVacuumOptions validates options for VACUUM and VACUUM FREEZE, which
// cannot run per-schema inside a PL/pgSQL DO block.
func ValidateVacuumOptions(schema, table string) error {
	return validateVacuumTarget("", schema, table)
}

// ============================================================================
// Vacuum
// ============================================================================

// VacuumOptions contains options for Vacuum command
type VacuumOptions struct {
	MaintOptions
	Full bool // VACUUM FULL (requires exclusive lock)
}

// Vacuum runs VACUUM on database tables
func Vacuum(cfg *Config, dbname string, opts *VacuumOptions) error {
	var maint MaintOptions
	var full bool
	if opts != nil {
		maint, full = opts.MaintOptions, opts.Full
	}

	var vacOpts []string
	if maint.Verbose {
		vacOpts = append(vacOpts, "VERBOSE")
	}
	if full {
		vacOpts = append(vacOpts, "FULL")
	}
	optStr := ""
	if len(vacOpts) > 0 {
		optStr = "(" + strings.Join(vacOpts, ", ") + ")"
	}
	if err := validateVacuumTarget(dbname, maint.Schema, maint.Table); err != nil {
		return err
	}
	return runMaintenance(cfg, dbname, maint, maintTask{command: "VACUUM", options: optStr, taskName: "Vacuuming"})
}

// ============================================================================
// Analyze
// ============================================================================

// Analyze runs ANALYZE on database tables
func Analyze(cfg *Config, dbname string, opts *MaintOptions) error {
	var maint MaintOptions
	if opts != nil {
		maint = *opts
	}
	optStr := ""
	if maint.Verbose {
		optStr = "(VERBOSE)"
	}
	if err := validateMaintOptions(dbname, maint.Schema, maint.Table); err != nil {
		return err
	}
	return runMaintenance(cfg, dbname, maint, maintTask{command: "ANALYZE", options: optStr, taskName: "Analyzing"})
}

// ============================================================================
// Freeze
// ============================================================================

// FreezeOptions contains options for Freeze command.
type FreezeOptions = MaintOptions

// Freeze runs VACUUM FREEZE on database
func Freeze(cfg *Config, dbname string, opts *FreezeOptions) error {
	var maint MaintOptions
	if opts != nil {
		maint = MaintOptions(*opts)
	}
	vacOpts := []string{"FREEZE"}
	if maint.Verbose {
		vacOpts = append(vacOpts, "VERBOSE")
	}
	if err := validateVacuumTarget(dbname, maint.Schema, maint.Table); err != nil {
		return err
	}
	return runMaintenance(cfg, dbname, maint, maintTask{command: "VACUUM", options: "(" + strings.Join(vacOpts, ", ") + ")", taskName: "Freezing"})
}

// ============================================================================
// Repack
// ============================================================================

// RepackOptions contains options for Repack command
type RepackOptions struct {
	MaintOptions
	Jobs int  // number of parallel jobs
	Plan bool // show what would be repacked without executing
}

// ValidateRepackOptions enforces the same target restrictions for plans and execution.
func ValidateRepackOptions(dbname string, opts MaintOptions) error {
	if err := validateMaintOptions(dbname, opts.Schema, opts.Table); err != nil {
		return err
	}
	if opts.All && (dbname != "" || opts.Schema != "" || opts.Table != "") {
		return fmt.Errorf("repack --all cannot be combined with a database name, --schema or --table")
	}
	return nil
}

// Repack runs pg_repack on database tables.
func Repack(cfg *Config, dbname string, opts *RepackOptions) error {
	if opts == nil {
		opts = &RepackOptions{}
	}
	if err := ValidateRepackOptions(dbname, opts.MaintOptions); err != nil {
		return err
	}

	dbsu := GetDbSU(cfg)

	// Resolve before changing OS identity so sudo's secure_path cannot select a
	// different binary or hide the installation found for the invoking user.
	repackPath, err := exec.LookPath("pg_repack")
	if err != nil {
		return fmt.Errorf("pg_repack not found in PATH (install with: pig ext add pg_repack)")
	}

	// Build pg_repack command
	cmdArgs, err := appendDataDirConnArgs([]string{repackPath}, cfg)
	if err != nil {
		return err
	}

	if opts.Plan {
		cmdArgs = append(cmdArgs, "-N")
	}
	if opts.Jobs > 1 {
		cmdArgs = append(cmdArgs, "-j", strconv.Itoa(opts.Jobs))
	}
	if opts.Verbose {
		cmdArgs = append(cmdArgs, "--elevel=DEBUG")
	}
	if opts.All {
		cmdArgs = append(cmdArgs, "-a")
	} else {
		if dbname == "" {
			dbname = "postgres"
		}
		cmdArgs = append(cmdArgs, "-d", dbname)
		if opts.Table != "" {
			cmdArgs = append(cmdArgs, "-t", joinTableRef(opts.Schema, opts.Table))
		} else if opts.Schema != "" {
			cmdArgs = append(cmdArgs, "-c", opts.Schema)
		}
	}

	utils.PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

func joinTableRef(schema, table string) string {
	if schema != "" {
		return schema + "." + table
	}
	return table
}

func validateVacuumTarget(dbname, schema, table string) error {
	if err := validateMaintOptions(dbname, schema, table); err != nil {
		return err
	}
	if schema != "" && table == "" {
		return fmt.Errorf("--schema requires --table; for a whole schema, use native vacuumdb --schema")
	}
	return nil
}

func runMaintenance(cfg *Config, dbname string, opts MaintOptions, task maintTask) error {
	task.schema, task.table = opts.Schema, opts.Table
	if opts.All {
		if dbname != "" {
			return fmt.Errorf("use either a database name or --all")
		}
		return runMaintAllDatabases(cfg, &task)
	}
	if dbname == "" {
		dbname = "postgres"
	}
	return maintRunPsqlMaintenance(cfg, dbname, buildMaintSQL(&task))
}
