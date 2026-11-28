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
	pg, err := GetPgInstall(cfg)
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
	pg, err := GetPgInstall(cfg)
	if err != nil {
		return nil, err
	}

	// Build command args
	cmdArgs, err := appendDataDirConnArgs([]string{pg.Psql()}, cfg)
	if err != nil {
		return nil, err
	}
	cmdArgs = append(cmdArgs, "-X", "-d", "postgres", "-t", "-A", "-c",
		"SELECT datname FROM pg_database WHERE datistemplate = false ORDER BY datname")

	// Capture stdout only so diagnostics cannot become database names.
	output, err := utils.DBSUCommandStdout(dbsu, cmdArgs)
	if err != nil {
		return nil, err
	}

	var dbs []string
	for _, line := range strings.Split(strings.TrimSpace(output), "\n") {
		if line != "" {
			dbs = append(dbs, line)
		}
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
		table := task.table
		if task.schema != "" {
			table = task.schema + "." + task.table
		}
		return joinSQLParts(baseCommand, table)
	}

	if task.schema != "" {
		return fmt.Sprintf(`DO $$ DECLARE r RECORD; BEGIN
FOR r IN SELECT schemaname, tablename FROM pg_tables WHERE schemaname = '%s'
LOOP EXECUTE '%s ' || quote_ident(r.schemaname) || '.' || quote_ident(r.tablename);
END LOOP; END $$`, utils.EscapeSQLString(task.schema), utils.EscapeSQLString(baseCommand))
	}

	return baseCommand
}

// runMaintTask executes a maintenance task on a single database
func runMaintTask(cfg *Config, dbname string, task *maintTask) error {
	return maintRunPsqlMaintenance(cfg, dbname, buildMaintSQL(task))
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
		return fmt.Errorf("database must be a literal name, not a connection string; use the native client for connection strings")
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
	if err := validateMaintOptions("", schema, table); err != nil {
		return err
	}
	if schema != "" && table == "" {
		return fmt.Errorf("--schema requires --table; for a whole schema, use native vacuumdb --schema")
	}
	return nil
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
	// Get effective options
	var schema, table string
	var all, verbose, full bool
	if opts != nil {
		schema, table = opts.Schema, opts.Table
		all, verbose, full = opts.All, opts.Verbose, opts.Full
	}

	// Validate identifiers
	if err := ValidateMaintenanceDatabase(dbname); err != nil {
		return err
	}
	if err := ValidateVacuumOptions(schema, table); err != nil {
		return err
	}

	// Build VACUUM options
	var vacOpts []string
	if verbose {
		vacOpts = append(vacOpts, "VERBOSE")
	}
	if full {
		vacOpts = append(vacOpts, "FULL")
	}
	optStr := ""
	if len(vacOpts) > 0 {
		optStr = "(" + strings.Join(vacOpts, ", ") + ")"
	}

	task := &maintTask{
		command:  "VACUUM",
		options:  optStr,
		taskName: "Vacuuming",
		schema:   schema,
		table:    table,
	}

	if all {
		return runMaintAllDatabases(cfg, task)
	}

	if dbname == "" {
		dbname = "postgres"
	}
	return runMaintTask(cfg, dbname, task)
}

// ============================================================================
// Analyze
// ============================================================================

// Analyze runs ANALYZE on database tables
func Analyze(cfg *Config, dbname string, opts *MaintOptions) error {
	// Get effective options
	var schema, table string
	var all, verbose bool
	if opts != nil {
		schema, table = opts.Schema, opts.Table
		all, verbose = opts.All, opts.Verbose
	}

	// Validate identifiers
	if err := validateMaintOptions(dbname, schema, table); err != nil {
		return err
	}

	optStr := ""
	if verbose {
		optStr = "(VERBOSE)"
	}

	task := &maintTask{
		command:  "ANALYZE",
		options:  optStr,
		taskName: "Analyzing",
		schema:   schema,
		table:    table,
	}

	if all {
		return runMaintAllDatabases(cfg, task)
	}

	if dbname == "" {
		dbname = "postgres"
	}
	return runMaintTask(cfg, dbname, task)
}

// ============================================================================
// Freeze
// ============================================================================

// FreezeOptions contains options for Freeze command
type FreezeOptions struct {
	All     bool
	Schema  string
	Table   string
	Verbose bool
}

// Freeze runs VACUUM FREEZE on database
func Freeze(cfg *Config, dbname string, opts *FreezeOptions) error {
	// Get effective options
	var schema, table string
	var all, verbose bool
	if opts != nil {
		schema, table = opts.Schema, opts.Table
		all, verbose = opts.All, opts.Verbose
	}

	// Validate identifiers
	if err := ValidateMaintenanceDatabase(dbname); err != nil {
		return err
	}
	if err := ValidateVacuumOptions(schema, table); err != nil {
		return err
	}

	// Build VACUUM FREEZE options
	vacOpts := []string{"FREEZE"}
	if verbose {
		vacOpts = append(vacOpts, "VERBOSE")
	}
	optStr := "(" + strings.Join(vacOpts, ", ") + ")"

	task := &maintTask{
		command:  "VACUUM",
		options:  optStr,
		taskName: "Freezing",
		schema:   schema,
		table:    table,
	}

	if all {
		return runMaintAllDatabases(cfg, task)
	}

	if dbname == "" {
		dbname = "postgres"
	}
	return runMaintTask(cfg, dbname, task)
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

// Repack runs pg_repack on database tables
func Repack(cfg *Config, dbname string, opts *RepackOptions) error {
	// Get effective options
	var schema, table string
	var all bool
	var jobs int
	var plan bool
	if opts != nil {
		schema, table = opts.Schema, opts.Table
		all = opts.All
		jobs = opts.Jobs
		plan = opts.Plan
	}

	// Validate identifiers
	if err := validateMaintOptions(dbname, schema, table); err != nil {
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

	if plan {
		cmdArgs = append(cmdArgs, "-N") // pg_repack dry-run flag
	}
	if jobs > 1 {
		cmdArgs = append(cmdArgs, "-j", strconv.Itoa(jobs))
	}

	if all {
		cmdArgs = append(cmdArgs, "-a")
	} else {
		if dbname == "" {
			dbname = "postgres"
		}
		cmdArgs = append(cmdArgs, "-d", dbname)

		if table != "" {
			t := table
			if schema != "" {
				t = schema + "." + table
			}
			cmdArgs = append(cmdArgs, "-t", t)
		} else if schema != "" {
			cmdArgs = append(cmdArgs, "-c", schema)
		}
	}

	utils.PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}
