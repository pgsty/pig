/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

PostgreSQL connection management: ps, kill
*/
package postgres

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"pig/internal/config"
	"pig/internal/utils"
)

// ============================================================================
// Connection List (ps)
// ============================================================================

// PsOptions contains options for Ps command
type PsOptions struct {
	All      bool   // show all connections (including system)
	User     string // filter by user
	Database string // filter by database
}

// ValidateConnectionIdentifiers checks database and user names used in session filters.
func ValidateConnectionIdentifiers(user, database string) error {
	if !utils.ValidateIdentifier(user) {
		return errors.New("invalid username")
	}
	if !utils.ValidateIdentifier(database) {
		return errors.New("invalid database name")
	}
	return nil
}

// Ps shows PostgreSQL connections
func Ps(cfg *Config, opts *PsOptions) error {
	if opts != nil {
		if err := ValidateConnectionIdentifiers(opts.User, opts.Database); err != nil {
			return err
		}
	}
	dbsu := GetDbSU(cfg)
	pg, err := GetPgClient(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	// Build SQL query
	sql := `SELECT pid, usename AS user, datname AS db,
       CASE WHEN client_addr IS NULL THEN 'local' ELSE client_addr::text END AS client,
       state, COALESCE(LEFT(query, 50), '') AS query
  FROM pg_stat_activity WHERE pid <> pg_backend_pid()`

	if opts == nil || !opts.All {
		sql += " AND backend_type = 'client backend'"
	}
	if opts != nil && opts.User != "" {
		sql += fmt.Sprintf(" AND usename = '%s'", opts.User)
	}
	if opts != nil && opts.Database != "" {
		sql += fmt.Sprintf(" AND datname = '%s'", opts.Database)
	}
	sql += " ORDER BY state, pid"

	cmdArgs, err := appendDataDirConnArgs([]string{pg.Psql()}, cfg)
	if err != nil {
		return err
	}
	cmdArgs = append(cmdArgs, "-d", "postgres", "-c", sql)
	utils.PrintHint(cmdArgs)
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// ============================================================================
// Connection Kill
// ============================================================================

// KillOptions contains options for Kill command
type KillOptions struct {
	Execute bool   // actually kill (default is dry-run)
	Pid     int    // kill specific PID
	PidSet  bool   // whether --pid was explicitly provided
	User    string // filter by user
	Db      string // filter by database
	State   string // filter by state (idle/active/idle in transaction)
	Query   string // filter by query pattern
	All     bool   // include replication connections
	Cancel  bool   // cancel query instead of terminate
	Watch   int    // repeat every N seconds
}

func validateKillOptions(opts *KillOptions) error {
	// Validate inputs to prevent SQL injection.
	if opts == nil {
		return nil
	}
	if (opts.PidSet && opts.Pid <= 0) || opts.Pid < 0 {
		return fmt.Errorf("invalid pid: %d (must be a positive integer)", opts.Pid)
	}
	if opts.Watch < 0 {
		return fmt.Errorf("invalid watch interval: %d (must be >= 0)", opts.Watch)
	}

	if err := ValidateConnectionIdentifiers(opts.User, opts.Db); err != nil {
		return err
	}
	// State can contain spaces (e.g., "idle in transaction"), validate against known values.
	if !utils.ValidateConnectionState(opts.State) {
		return errors.New("invalid session state (examples: active, idle, idle in transaction)")
	}
	// Query pattern: allow alphanumeric, spaces, and wildcards; escape SQL special chars.
	if !utils.ValidateSQLLikePattern(opts.Query) {
		return errors.New("invalid query pattern (use alphanumeric characters, spaces, and wildcards)")
	}
	return nil
}

func pickKillFunc(opts *KillOptions) string {
	// Choose function: pg_cancel_backend or pg_terminate_backend.
	if opts != nil && opts.Cancel {
		return "pg_cancel_backend"
	}
	return "pg_terminate_backend"
}

func buildKillWhereClause(opts *KillOptions) string {
	conditions := []string{"pid <> pg_backend_pid()"}
	if opts == nil || !opts.All {
		conditions = append(conditions, "backend_type = 'client backend'")
	}
	if opts != nil && opts.User != "" {
		conditions = append(conditions, fmt.Sprintf("usename = '%s'", opts.User))
	}
	if opts != nil && opts.Db != "" {
		conditions = append(conditions, fmt.Sprintf("datname = '%s'", opts.Db))
	}
	if opts != nil && opts.State != "" {
		conditions = append(conditions, fmt.Sprintf("state = '%s'", utils.EscapeSQLString(opts.State)))
	}
	if opts != nil && opts.Query != "" {
		// Escape LIKE wildcards and single quotes for safe pattern matching.
		escapedQuery := utils.EscapeSQLLikePattern(opts.Query)
		conditions = append(conditions, fmt.Sprintf("query ILIKE '%%%s%%' ESCAPE '\\'", escapedQuery))
	}
	return strings.Join(conditions, " AND ")
}

func buildKillSQL(killFunc string, opts *KillOptions) string {
	if opts != nil && opts.Pid > 0 {
		if opts.Execute {
			return fmt.Sprintf("SELECT %s(%d)", killFunc, opts.Pid)
		}
		return fmt.Sprintf("SELECT pid, usename, datname, client_addr, state, LEFT(query, 40) AS query FROM pg_stat_activity WHERE pid = %d", opts.Pid)
	}

	whereClause := buildKillWhereClause(opts)
	if opts != nil && opts.Execute {
		return fmt.Sprintf("SELECT %s(pid), pid, usename, datname, state FROM pg_stat_activity WHERE %s", killFunc, whereClause)
	}

	// Dry-run: just show what would be killed.
	return fmt.Sprintf("SELECT pid, usename, datname, client_addr, state, LEFT(query, 40) AS query FROM pg_stat_activity WHERE %s", whereClause)
}

func shouldShowKillDryRunBanner(opts *KillOptions) bool {
	return opts == nil || !opts.Execute
}

// Kill kills PostgreSQL connections (dry-run by default)
func Kill(cfg *Config, opts *KillOptions) error {
	dbsu := GetDbSU(cfg)
	pg, err := GetPgClient(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	if err := validateKillOptions(opts); err != nil {
		return err
	}

	killFunc := pickKillFunc(opts)

	for {
		sql := buildKillSQL(killFunc, opts)
		showDryRunBanner := shouldShowKillDryRunBanner(opts)

		if showDryRunBanner {
			fmt.Printf("%s[DRY-RUN] Connections that would be killed:%s\n", utils.ColorYellow, utils.ColorReset)
		}

		cmdArgs, err := appendDataDirConnArgs([]string{pg.Psql()}, cfg)
		if err != nil {
			return err
		}
		cmdArgs = append(cmdArgs, "-d", "postgres", "-c", sql)
		utils.PrintHint(cmdArgs)
		if err := utils.DBSUCommand(dbsu, cmdArgs); err != nil {
			return err
		}

		if showDryRunBanner {
			fmt.Printf("\n%sUse -x/--execute to actually kill these connections%s\n", utils.ColorYellow, utils.ColorReset)
		}

		// Watch mode
		if opts == nil || opts.Watch <= 0 {
			break
		}
		fmt.Printf("\n%sWaiting %d seconds... (Ctrl+C to stop)%s\n", utils.ColorCyan, opts.Watch, utils.ColorReset)
		time.Sleep(time.Duration(opts.Watch) * time.Second)
	}

	return nil
}

// ============================================================================
// Interactive psql Session
// ============================================================================

// PsqlOptions contains options for Psql command
type PsqlOptions struct {
	Command string // -c: run single command
	File    string // -f: run commands from file
}

// Psql starts an interactive psql session
func Psql(cfg *Config, dbname string, opts *PsqlOptions) error {
	dbsu := GetDbSU(cfg)
	pg, err := GetPgClient(cfg)
	if err != nil {
		return fmt.Errorf("postgresql not found: %w", err)
	}

	cmdArgs, err := buildPsqlArgs(pg.Psql(), cfg, dbname, opts)
	if err != nil {
		return err
	}

	if opts == nil || opts.Command == "" {
		utils.PrintHint([]string{utils.ShellQuoteArgs(cmdArgs)})
	}
	if !config.IsStructuredOutput() && os.Getenv("PIG_NON_INTERACTIVE") == "" {
		return utils.DBSUCommandPassthrough(dbsu, cmdArgs)
	}
	if opts != nil && opts.File == "-" {
		return utils.DBSUCommandWithStdin(dbsu, cmdArgs, os.Stdin)
	}
	return utils.DBSUCommand(dbsu, cmdArgs)
}

// LocalClientCommand isolates a socket-bound client from libpq hostaddr,
// including a service selected by the DBSU's login profile. Run env inside
// the privilege switch. Never change the caller's process environment.
func LocalClientCommand(args []string) []string {
	return append([]string{"/usr/bin/env", "-u", "PGHOSTADDR", "-u", "PGSERVICE", "-u", "PGSERVICEFILE"}, args...)
}

func appendDataDirConnArgs(cmdArgs []string, cfg *Config) ([]string, error) {
	if cfg == nil || cfg.PgData == "" {
		return cmdArgs, nil
	}
	info, err := ReadPostmasterPidInfoAsDBSU(GetDbSU(cfg), cfg.PgData)
	if err != nil {
		return nil, fmt.Errorf("read postmaster info for %s: %w", cfg.PgData, err)
	}
	if !info.HasLocalSocket() {
		return nil, fmt.Errorf("cannot determine socket for explicit data directory %s", cfg.PgData)
	}
	cmdArgs = append(cmdArgs, "-p", fmt.Sprintf("%d", info.Port), "-h", info.SocketDir)
	return LocalClientCommand(cmdArgs), nil
}

func buildPsqlArgs(psqlPath string, cfg *Config, dbname string, opts *PsqlOptions) ([]string, error) {
	if dbname == "" {
		dbname = "postgres"
	}
	if err := ValidateMaintenanceDatabase(dbname); err != nil {
		return nil, err
	}

	cmdArgs, err := appendDataDirConnArgs([]string{psqlPath}, cfg)
	if err != nil {
		return nil, err
	}
	cmdArgs = append(cmdArgs, "-d", dbname)

	if opts != nil && opts.Command != "" {
		cmdArgs = append(cmdArgs, "-c", opts.Command)
	}
	if opts != nil && opts.File != "" {
		file := opts.File
		if file != "-" {
			// su - changes directory to the DBSU's home. Resolve the caller's
			// file before switching users, without changing the login environment.
			file, err = filepath.Abs(file)
			if err != nil {
				return nil, fmt.Errorf("resolve SQL file: %w", err)
			}
		}
		cmdArgs = append(cmdArgs, "-v", "ON_ERROR_STOP=1", "-f", file)
	}
	return cmdArgs, nil
}
