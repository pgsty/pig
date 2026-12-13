package cmd

import (
	"errors"
	"fmt"
	"os"
	"pig/cli/ext"
	"pig/cli/postgres"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

// ============================================================================
// Global Flags (shared by all pg subcommands)
// ============================================================================

var pgConfig = postgres.DefaultConfig()

// Additional flags for specific commands
var (
	// init flags
	pgInitEncoding string
	pgInitLocale   string
	pgInitChecksum bool
	pgInitNoChecks bool
	pgInitForce    bool
	pgInitYes      bool

	// start flags
	pgStartLog     string
	pgStartTimeout int
	pgStartNoWait  bool
	pgStartOptions string

	// stop flags
	pgStopMode    string
	pgStopTimeout int
	pgStopNoWait  bool
	pgStopPlan    bool

	// restart flags
	pgRestartMode    string
	pgRestartTimeout int
	pgRestartNoWait  bool
	pgRestartOptions string
	pgRestartPlan    bool

	// promote flags
	pgPromoteTimeout int
	pgPromoteNoWait  bool
	pgPromoteYes     bool
	pgPromotePlan    bool

	// log flags
	pgLogNum            int
	pgLogFollow         bool
	pgLogGrepIgnoreCase bool
	pgLogGrepContext    int

	// ps flags
	pgPsAll      bool
	pgPsUser     string
	pgPsDatabase string

	// psql flags
	pgPsqlCommand string
	pgPsqlFile    string

	// kill flags
	pgKillExecute bool
	pgKillPid     int
	pgKillUser    string
	pgKillDb      string
	pgKillState   string
	pgKillQuery   string
	pgKillAll     bool
	pgKillCancel  bool
	pgKillWatch   int
	pgKillPlan    bool

	// maintenance flags
	pgMaintAll     bool
	pgMaintSchema  string
	pgMaintTable   string
	pgMaintVerbose bool
	pgMaintFull    bool
	pgMaintYes     bool
	pgMaintJobs    int
	pgMaintPlan    bool

	// role flags
	pgRoleVerbose bool
)

var (
	pgInitCommandExec    = postgres.InitDB
	pgPromoteCommandExec = postgres.Promote
	pgVacuumCommandExec  = postgres.Vacuum
)

// ============================================================================
// Main Command: pig pg
// ============================================================================

var pgCmd = &cobra.Command{
	Use:         "postgres",
	Args:        commandGroupArgs,
	RunE:        showCommandHelp,
	Short:       "Manage local PostgreSQL server & databases",
	Aliases:     []string{"pg"},
	GroupID:     "pigsty",
	Annotations: ancsAnn("pig postgres", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Long: `Local PostgreSQL primitives (pg_ctl / psql / local files). Cluster-level operations live in "pig pt"; orchestrated point-in-time recovery in "pig pitr".

Manage local PostgreSQL server and databases.

Server Control (via pg_ctl):
  pig pg init     [-v ver] [-D datadir]     initialize data directory
  pig pg start    [-D datadir]              start PostgreSQL server
  pig pg stop     [-D datadir] [-m fast]    stop PostgreSQL server
  pig pg restart  [-D datadir] [-m fast]    restart PostgreSQL server
  pig pg reload   [-D datadir]              reload configuration
  pig pg status   [-D datadir]              show server status
  pig pg promote  [-D datadir]              promote standby to primary
  pig pg role     [-D datadir] [-V]         detect instance role (primary/replica)

Service Management (via systemctl):
  pig pg svc start                          start postgres systemd service
  pig pg svc stop                           stop postgres systemd service
  pig pg svc restart                        restart postgres systemd service
  pig pg svc reload                         reload postgres systemd service
  pig pg svc status                         show postgres service status

Connection & Query:
  pig pg psql     [db] [-c cmd]             connect to database via psql
  pig pg ps       [-a] [-u user]            show current connections
  pig pg kill     [-x] [-u user]            terminate connections (dry-run by default)
  pig pg clone    <src> [dst]               clone database with CREATE DATABASE TEMPLATE

Instance Fork:
  pig pg fork init <name> [-D datadir]      fork PGDATA into /pg/data-<name>
  pig pg fork list                          list managed forks
  pig pg fork start|stop|rm <name>          manage fork lifecycle

Database Maintenance:
  pig pg vacuum   [db] [-a] [-t table]      vacuum tables
  pig pg analyze  [db] [-a] [-t table]      analyze tables
  pig pg freeze   [db] [-a] [-t table]      vacuum freeze tables
  pig pg repack   [db] [-a] [-t table]      repack tables (online rebuild)

Tuning:
  pig pg tune     [-p profile]              generate optimized parameters

Utilities:
  pig pg log <list|tail|cat|less|grep>      view PostgreSQL logs
`,
}

// ============================================================================
// Subcommand: pig pg init
// ============================================================================

var pgInitCmd = &cobra.Command{
	Use:         "init [-- initdb-options...]",
	Short:       "Initialize PostgreSQL data directory",
	Aliases:     []string{"initdb", "i"},
	Annotations: ancsAnn("pig postgres init", "action", "volatile", "unsafe", false, "high", "recommended", "dbsu", 30000),
	Args:        pgInitExtraArgs,
	Example: `  pig pg init                      # use default settings
  pig pg init -v 18                # use PostgreSQL 18
  pig pg init -D /data/pg18        # specify datadir with default checksums
  pig pg init -K                   # disable data checksums
  pig pg init -o json              # structured output (JSON)
  pig pg init -- --waldir=/wal     # pass extra options to initdb`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if pgInitChecksum && pgInitNoChecks {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres init",
				"invalid pg init parameters",
				"--data-checksum and --no-data-checksums cannot be used together",
				nil,
				map[string]interface{}{
					"data_checksum":     pgInitChecksum,
					"no_data_checksums": pgInitNoChecks,
				},
			)
		}
		opts := &postgres.InitOptions{
			Encoding:        pgInitEncoding,
			Locale:          pgInitLocale,
			Checksum:        pgInitChecksum,
			NoDataChecksums: pgInitNoChecks,
			Force:           pgInitForce,
			Yes:             pgInitYes,
			ExtraArgs:       args,
		}
		if err := postgres.ValidateInitOptions(opts); err != nil {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres init",
				"invalid pg init parameters",
				err.Error(),
				nil,
				map[string]interface{}{
					"data_checksum":     pgInitChecksum,
					"no_data_checksums": pgInitNoChecks,
				},
			)
		}

		if config.IsStructuredOutput() {
			result := postgres.InitResult(pgConfig, opts)
			if result.Code == output.CodePgConfirmationRequired {
				return requireStructuredConfirmation(structuredConfirmSpec{
					Module:         "pg",
					Code:           output.CodePgConfirmationRequired,
					Message:        "pg init --force requires explicit confirmation",
					Command:        "init",
					Boundary:       "pg:local-instance",
					Risk:           "high",
					ExecuteCommand: postgres.BuildInitCommand(pgConfig, opts, true),
				})
			}
			return handleAuxResult(result)
		}

		err := pgInitCommandExec(pgConfig, opts)
		if !errors.Is(err, postgres.ErrInitConfirmationRequired) {
			return err
		}
		if err := requireTextHighRiskConfirmation(false,
			fmt.Sprintf("This will overwrite the initialized PostgreSQL data directory %s", postgres.GetPgData(pgConfig)),
			"pg init --force",
		); err != nil {
			return runtimeCommandError(cmd, err)
		}
		opts.Yes = true
		return pgInitCommandExec(pgConfig, opts)
	},
}

func pgInitExtraArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if cmd == nil || cmd.ArgsLenAtDash() != 0 {
		return fmt.Errorf("invalid argument: initdb options must follow --")
	}
	return nil
}

// ============================================================================
// Subcommand: pig pg start
// ============================================================================

var pgStartCmd = &cobra.Command{
	Use:         "start",
	Short:       "Start PostgreSQL server",
	Aliases:     []string{"boot", "up"},
	Annotations: ancsAnn("pig postgres start", "action", "volatile", "unsafe", true, "medium", "none", "dbsu", 10000),
	Args:        cobra.NoArgs,
	Example: `  pig pg start                     # start with defaults (no-op if already running)
  pig pg start -D /data/pg18       # specify data directory
  pig pg start -l /pg/log/pg.log   # redirect output to log file
  pig pg start -O "-p 5433"        # pass options to postgres
  pig pg start -o json             # structured output (JSON)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.StartOptions{
			LogFile: pgStartLog,
			Timeout: pgStartTimeout,
			NoWait:  pgStartNoWait,
			Options: pgStartOptions,
		}
		return runNativeOrResult(cmd, pgConfig, opts, postgres.Start, postgres.StartResult)
	},
}

// ============================================================================
// Subcommand: pig pg stop
// ============================================================================

var pgStopCmd = &cobra.Command{
	Use:     "stop",
	Short:   "Stop PostgreSQL server",
	Aliases: []string{"halt", "down"},
	Args:    cobra.NoArgs,
	Annotations: mergeAnn(
		ancsAnn("pig postgres stop", "action", "volatile", "unsafe", true, "high", "recommended", "dbsu", 10000),
		map[string]string{
			"flags.mode.choices": "smart,fast,immediate",
		},
	),
	Example: `  pig pg stop                      # fast stop (default)
  pig pg stop -m smart             # wait for clients to disconnect
  pig pg stop -m immediate         # immediate shutdown
  pig pg stop --plan               # preview stop plan without executing
  pig pg stop -o json              # structured output (JSON)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.StopOptions{
			Mode:    pgStopMode,
			Timeout: pgStopTimeout,
			NoWait:  pgStopNoWait,
		}
		if pgStopPlan {
			return handlePlanOutput(postgres.BuildStopPlan(pgConfig, opts))
		}
		return runNativeOrResult(cmd, pgConfig, opts, postgres.Stop, postgres.StopResult)
	},
}

// ============================================================================
// Subcommand: pig pg restart
// ============================================================================

var pgRestartCmd = &cobra.Command{
	Use:     "restart",
	Short:   "Restart PostgreSQL server",
	Aliases: []string{"reboot"},
	Args:    cobra.NoArgs,
	Annotations: mergeAnn(
		ancsAnn("pig postgres restart", "action", "volatile", "unsafe", false, "high", "recommended", "dbsu", 30000),
		map[string]string{
			"flags.mode.choices": "smart,fast,immediate",
		},
	),
	Example: `  pig pg restart                   # fast restart
  pig pg restart -m immediate      # immediate restart
  pig pg restart -O "-p 5433"      # restart with new options
  pig pg restart --plan            # preview restart plan without executing
  pig pg restart -o json           # structured output (JSON)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.RestartOptions{
			Mode:    pgRestartMode,
			Timeout: pgRestartTimeout,
			NoWait:  pgRestartNoWait,
			Options: pgRestartOptions,
		}
		if pgRestartPlan {
			return handlePlanOutput(postgres.BuildRestartPlan(pgConfig, opts))
		}
		return runNativeOrResult(cmd, pgConfig, opts, postgres.Restart, postgres.RestartResult)
	},
}

// ============================================================================
// Subcommand: pig pg reload
// ============================================================================

var pgReloadCmd = &cobra.Command{
	Use:         "reload",
	Short:       "Reload PostgreSQL configuration",
	Aliases:     []string{"hup"},
	Annotations: ancsAnn("pig postgres reload", "action", "volatile", "restricted", true, "low", "none", "dbsu", 1000),
	Args:        cobra.NoArgs,
	Example: `  pig pg reload                    # reload config (SIGHUP)
  pig pg reload -D /data/pg18      # specify data directory
  pig pg reload -o json            # structured output (JSON)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if config.IsStructuredOutput() {
			return handleAuxResult(postgres.ReloadResult(pgConfig))
		}
		return runtimeCommandError(cmd, postgres.Reload(pgConfig))
	},
}

// ============================================================================
// Subcommand: pig pg status
// ============================================================================

var pgStatusCmd = &cobra.Command{
	Use:         "status",
	Short:       "Show PostgreSQL server status",
	Aliases:     []string{"st", "stat"},
	Annotations: ancsAnn("pig postgres status", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
	Example: `  pig pg status                    # check server status
  pig pg status -D /data/pg18      # specify data directory
  pig pg status -o json            # structured output (JSON)
  pig pg status -o yaml            # structured output (YAML)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if config.IsStructuredOutput() {
			return handleAuxResult(postgres.StatusResult(pgConfig))
		}
		return silentRuntimeError(cmd, postgres.Status(pgConfig))
	},
}

// ============================================================================
// Subcommand: pig pg promote
// ============================================================================

var pgPromoteCmd = &cobra.Command{
	Use:         "promote",
	Short:       "Promote standby to primary",
	Aliases:     []string{"pro"},
	Annotations: ancsAnn("pig postgres promote", "action", "volatile", "unsafe", false, "critical", "required", "dbsu", 10000),
	Args:        cobra.NoArgs,
	Example: `  pig pg promote                   # promote standby
  pig pg promote -D /data/pg18     # specify data directory
  pig pg promote -o json           # structured output (JSON)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.PromoteOptions{
			Timeout: pgPromoteTimeout,
			NoWait:  pgPromoteNoWait,
		}

		if pgPromotePlan {
			return handlePlanOutput(postgres.BuildPromotePlan(pgConfig, opts))
		}

		if config.IsStructuredOutput() && !pgPromoteYes {
			return requireStructuredConfirmation(structuredConfirmSpec{
				Module:         "pg",
				Code:           output.CodePgConfirmationRequired,
				Message:        "pg promote requires explicit confirmation",
				Command:        "promote",
				Boundary:       "pg:local-instance",
				Risk:           "critical",
				ExecuteCommand: postgres.BuildPromoteCommand(pgConfig, opts, false),
				ExecuteReason:  "execute local-only promotion after explicit confirmation",
				PlanCommand:    postgres.BuildPromoteCommand(pgConfig, opts, true),
				PlanReason:     "preview local-only promotion",
				ExtraActions: []output.NextAction{
					{Command: "pig pt switchover --help", Reason: "review native Patroni-managed switchover syntax", Required: false},
				},
			})
		}
		if err := requireTextHighRiskConfirmation(pgPromoteYes,
			"This will promote the local PostgreSQL standby outside cluster orchestration",
			"pg promote",
		); err != nil {
			return runtimeCommandError(cmd, err)
		}
		return runNativeOrResult(cmd, pgConfig, opts, pgPromoteCommandExec, postgres.PromoteResult)
	},
}

// ============================================================================
// Subcommand: pig pg role
// ============================================================================

var pgRoleCmd = &cobra.Command{
	Use:         "role",
	Short:       "Detect PostgreSQL instance role (primary or replica)",
	Aliases:     []string{"r"},
	Annotations: ancsAnn("pig postgres role", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
	Example: `  pig pg role                     # output: primary, replica, or unknown
  pig pg role -V                  # verbose output with detection details
  pig pg role -D /data/pg18       # specify data directory`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.RoleOptions{
			Verbose: pgRoleVerbose,
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres role", args, map[string]interface{}{
			"verbose": pgRoleVerbose,
		}, func() error {
			return postgres.PrintRole(pgConfig, opts)
		})
	},
}

// ============================================================================
// Command Registration
// ============================================================================

func registerPostgresCommand() *cobra.Command {
	pgCmd.PersistentPreRunE = func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("data") && strings.TrimSpace(pgConfig.PgData) == "" {
			return preRunParamError(output.MODULE_PG, cmd, "invalid PostgreSQL data directory", "--data/-D must not be empty or whitespace")
		}
		if cmd == pgStopCmd || cmd == pgRestartCmd {
			if _, err := postgres.NormalizeStopMode(cmd.Flag("mode").Value.String()); err != nil {
				return preRunParamError(output.MODULE_PG, cmd, "invalid shutdown mode", err.Error())
			}
		}
		if err := normalizePgPathOptions(cmd); err != nil {
			return preRunParamError(output.MODULE_PG, cmd, "invalid PostgreSQL path", err.Error())
		}
		if err := commandModulePreRun(cmd, args); err != nil {
			return err
		}
		if err := ext.DetectPostgres(); err != nil {
			logrus.Debugf("DetectPostgres: %v", err)
		}
		return nil
	}

	// Global flags for all pg subcommands
	pgCmd.PersistentFlags().IntVarP(&pgConfig.PgVersion, "version", "v", 0, "PostgreSQL major version")
	pgCmd.PersistentFlags().StringVarP(&pgConfig.PgData, "data", "D", "", "data directory (instance default: /pg/data; SQL commands use this target only with explicit -D)")
	pgCmd.PersistentFlags().StringVarP(&pgConfig.DbSU, "dbsu", "U", "", "PostgreSQL operating-system user (default: $PIG_DBSU or postgres)")

	registerPgControlCommands()
	registerPgLogCommands()
	registerPgConnectionCommands()
	registerPgMaintenanceCommands()
	registerPgServiceCommands()
	registerPgTuneCommands()
	registerPgForkCommands()
	return pgCmd
}

// Resolve PIG-owned path flags before a login-shell DBSU switch changes cwd.
// Keep omitted values empty so SQL commands retain native connection defaults.
func normalizePgPathOptions(cmd *cobra.Command) error {
	paths := []pathOption{
		{"data", &pgConfig.PgData},
		{"log-dir", &pgConfig.LogDir},
	}
	if cmd == pgStartCmd {
		paths = append(paths, pathOption{"log", &pgStartLog})
	}
	return resolveCallerPaths(paths...)
}

func registerPgControlCommands() {
	// init subcommand flags
	pgInitCmd.Flags().StringVarP(&pgInitEncoding, "encoding", "E", "", "database encoding (advanced; use initdb directly for custom encoding)")
	pgInitCmd.Flags().StringVar(&pgInitLocale, "locale", "", "locale setting (advanced; use initdb directly for custom locale)")
	pgInitCmd.Flags().BoolVarP(&pgInitChecksum, "data-checksum", "k", false, "deprecated: data checksums are enabled by default")
	pgInitCmd.Flags().BoolVarP(&pgInitNoChecks, "no-data-checksums", "K", false, "disable data checksums")
	pgInitCmd.Flags().BoolVarP(&pgInitForce, "force", "f", false, "force init, remove existing data directory (DANGEROUS)")
	pgInitCmd.Flags().BoolVarP(&pgInitYes, "yes", "y", false, "skip confirmation when --force overwrites a data directory")
	_ = pgInitCmd.Flags().MarkHidden("encoding")
	_ = pgInitCmd.Flags().MarkHidden("locale")
	_ = pgInitCmd.Flags().MarkHidden("data-checksum")
	_ = pgInitCmd.Flags().MarkDeprecated("encoding", "advanced encoding customization is not exposed by pig pg init; use initdb directly")
	_ = pgInitCmd.Flags().MarkDeprecated("locale", "advanced locale customization is not exposed by pig pg init; use initdb directly")
	_ = pgInitCmd.Flags().MarkDeprecated("data-checksum", "data checksums are enabled by default; omit this flag")

	// start subcommand flags
	pgStartCmd.Flags().StringVarP(&pgStartLog, "log", "l", "", "redirect stdout/stderr to log file")
	pgStartCmd.Flags().IntVarP(&pgStartTimeout, "timeout", "t", 0, "wait timeout in seconds")
	pgStartCmd.Flags().BoolVar(&pgStartNoWait, "no-wait", false, "do not wait for startup")
	pgStartCmd.Flags().StringVarP(&pgStartOptions, "options", "O", "", "options passed to postgres")

	// stop subcommand flags
	pgStopCmd.Flags().StringVarP(&pgStopMode, "mode", "m", "fast", "shutdown mode: smart/fast/immediate")
	pgStopCmd.Flags().IntVarP(&pgStopTimeout, "timeout", "t", 0, "wait timeout in seconds")
	pgStopCmd.Flags().BoolVar(&pgStopNoWait, "no-wait", false, "do not wait for shutdown")
	pgStopCmd.Flags().BoolVar(&pgStopPlan, "plan", false, "preview stop plan without executing")

	// restart subcommand flags
	pgRestartCmd.Flags().StringVarP(&pgRestartMode, "mode", "m", "fast", "shutdown mode: smart/fast/immediate")
	pgRestartCmd.Flags().IntVarP(&pgRestartTimeout, "timeout", "t", 0, "wait timeout in seconds")
	pgRestartCmd.Flags().BoolVar(&pgRestartNoWait, "no-wait", false, "do not wait for restart")
	pgRestartCmd.Flags().StringVarP(&pgRestartOptions, "options", "O", "", "options passed to postgres")
	pgRestartCmd.Flags().BoolVar(&pgRestartPlan, "plan", false, "preview restart plan without executing")

	// promote subcommand flags
	pgPromoteCmd.Flags().IntVarP(&pgPromoteTimeout, "timeout", "t", 0, "wait timeout in seconds")
	pgPromoteCmd.Flags().BoolVar(&pgPromoteNoWait, "no-wait", false, "do not wait for promotion")
	pgPromoteCmd.Flags().BoolVarP(&pgPromoteYes, "yes", "y", false, "skip confirmation prompt")
	pgPromoteCmd.Flags().BoolVar(&pgPromotePlan, "plan", false, "preview promote plan without executing")

	// role subcommand flags
	pgRoleCmd.Flags().BoolVarP(&pgRoleVerbose, "verbose", "V", false, "show detailed detection process")

	// Register subcommands - Phase 1
	pgCmd.AddCommand(
		pgInitCmd,
		pgStartCmd,
		pgStopCmd,
		pgRestartCmd,
		pgReloadCmd,
		pgStatusCmd,
		pgPromoteCmd,
		pgRoleCmd,
	)
}

func registerPgLogCommands() {
	// Log command flags
	pgLogCmd.PersistentFlags().StringVar(&pgConfig.LogDir, "log-dir", "", "log directory (default: /pg/log/postgres)")
	pgLogCmd.Flags().BoolVarP(&pgLogFollow, "follow", "f", false, "follow log output")
	pgLogCmd.PersistentFlags().IntVarP(&pgLogNum, "lines", "n", 50, "number of lines")
	pgLogTailCmd.Flags().BoolP("follow", "f", false, "(no-op: tail always follows)")
	pgLogGrepCmd.Flags().BoolVar(&pgLogGrepIgnoreCase, "ignore-case", false, "ignore case")
	pgLogGrepCmd.Flags().IntVarP(&pgLogGrepContext, "context", "C", 0, "show N lines of context")

	// Log subcommands
	pgLogCmd.AddCommand(pgLogListCmd, pgLogTailCmd, pgLogCatCmd, pgLogLessCmd, pgLogGrepCmd)
	pgCmd.AddCommand(pgLogCmd)
}

func registerPgConnectionCommands() {
	// psql command flags
	pgPsqlCmd.Flags().StringVarP(&pgPsqlCommand, "command", "c", "", "run single SQL command")
	pgPsqlCmd.Flags().StringVarP(&pgPsqlFile, "file", "f", "", "run commands from file")
	pgCmd.AddCommand(pgPsqlCmd)

	// ps command flags
	pgPsCmd.Flags().BoolVarP(&pgPsAll, "all", "a", false, "show all connections (including system)")
	pgPsCmd.Flags().StringVarP(&pgPsUser, "user", "u", "", "filter by user")
	pgPsCmd.Flags().StringVarP(&pgPsDatabase, "database", "d", "", "filter by database")
	pgCmd.AddCommand(pgPsCmd)

	// kill command flags
	pgKillCmd.Flags().BoolVarP(&pgKillExecute, "execute", "x", false, "actually kill (default is dry-run)")
	pgKillCmd.Flags().IntVar(&pgKillPid, "pid", 0, "kill specific PID")
	pgKillCmd.Flags().StringVarP(&pgKillUser, "user", "u", "", "filter by user")
	pgKillCmd.Flags().StringVarP(&pgKillDb, "database", "d", "", "filter by database")
	pgKillCmd.Flags().StringVarP(&pgKillState, "state", "s", "", "filter by state (idle/active/idle in transaction)")
	pgKillCmd.Flags().StringVarP(&pgKillQuery, "query", "q", "", "filter by query pattern")
	pgKillCmd.Flags().BoolVarP(&pgKillAll, "all", "a", false, "include non-client background processes")
	pgKillCmd.Flags().BoolVarP(&pgKillCancel, "cancel", "c", false, "cancel query instead of terminate")
	pgKillCmd.Flags().IntVar(&pgKillWatch, "watch", 0, "repeat every N seconds")
	pgKillCmd.Flags().BoolVar(&pgKillPlan, "plan", false, "preview kill plan without executing")
	pgCmd.AddCommand(pgKillCmd)
}

func addPgMaintFlags(cmd *cobra.Command) {
	cmd.Flags().BoolVarP(&pgMaintAll, "all", "a", false, "process all databases")
	cmd.Flags().StringVar(&pgMaintSchema, "schema", "", "schema name")
	cmd.Flags().StringVarP(&pgMaintTable, "table", "t", "", "table name")
	cmd.Flags().BoolVarP(&pgMaintVerbose, "verbose", "V", false, "verbose output")
}

func registerPgMaintenanceCommands() {
	// vacuum command
	addPgMaintFlags(pgVacuumCmd)
	pgVacuumCmd.Flags().BoolVarP(&pgMaintFull, "full", "F", false, "VACUUM FULL (requires exclusive lock)")
	pgVacuumCmd.Flags().BoolVarP(&pgMaintYes, "yes", "y", false, "skip VACUUM FULL confirmation prompt")
	pgVacuumCmd.Flags().BoolVar(&pgMaintPlan, "plan", false, "preview vacuum plan without executing")
	pgCmd.AddCommand(pgVacuumCmd)

	// analyze command
	addPgMaintFlags(pgAnalyzeCmd)
	pgCmd.AddCommand(pgAnalyzeCmd)

	// freeze command
	addPgMaintFlags(pgFreezeCmd)
	pgCmd.AddCommand(pgFreezeCmd)

	// repack command
	addPgMaintFlags(pgRepackCmd)
	pgRepackCmd.Flags().IntVarP(&pgMaintJobs, "jobs", "j", 1, "number of parallel jobs")
	pgRepackCmd.Flags().BoolVar(&pgMaintPlan, "plan", false, "show repack plan without executing")
	pgCmd.AddCommand(pgRepackCmd)
}

func registerPgServiceCommands() {
	pgSvcCmd.AddCommand(pgSvcStartCmd, pgSvcStopCmd, pgSvcRestartCmd, pgSvcReloadCmd, pgSvcStatusCmd)
	pgCmd.AddCommand(pgSvcCmd)
}

func registerPgForkCommands() {
	pgCmd.AddCommand(
		newPgForkCommand(),
		newPgCloneCommand(),
	)
}

type cloneCLIOptions struct {
	plan      bool
	yes       bool
	port      int
	connDB    string
	owner     string
	connLimit int
}

func newPgCloneCommand() *cobra.Command {
	opts := &cloneCLIOptions{}
	cmd := &cobra.Command{
		Use:         "clone <source-db> [dest-db]",
		Short:       "Clone a PostgreSQL database with CREATE DATABASE TEMPLATE",
		Args:        cobra.RangeArgs(1, 2),
		Annotations: ancsAnn("pig postgres clone", "action", "volatile", "unsafe", false, "high", "recommended", "dbsu", 60000),
		Long: `Clone a database inside the current PostgreSQL instance.

This wraps CREATE DATABASE ... TEMPLATE, using STRATEGY FILE_COPY on PostgreSQL
15 and later. PostgreSQL 14 uses the native template-copy behavior. It terminates
existing source-database sessions immediately before cloning, matching Pigsty's
pgsql-db clone workflow. Select the instance with --port (default: $PG_PORT or
5432); this command does not use -D to select its SQL connection.`,
		Example: `  pig pg clone meta                       # clone meta to meta_1/meta_2/...
  pig pg clone meta meta_fork             # clone meta to meta_fork
  pig pg clone meta meta_dev --owner dba  # set owner on cloned database
  pig pg clone meta fork3    --port 5433  # source instance on another local port
  pig pg clone meta metadb4  --plan       # preview clone plan`,
		RunE: func(cmd *cobra.Command, args []string) error {
			destDB := ""
			if len(args) > 1 {
				destDB = args[1]
			}
			return runClone(cmd, buildCloneOptions(opts, args[0], destDB, cmd.Flags().Changed("conn-limit")))
		},
	}
	addPlanFlags(cmd, &opts.plan, &opts.yes)
	addPgCloneFlags(cmd, opts)
	return cmd
}

func addPgCloneFlags(cmd *cobra.Command, opts *cloneCLIOptions) {
	cmd.Flags().IntVar(&opts.port, "port", 0, "source instance port (default: 5432 or $PG_PORT)")
	cmd.Flags().StringVar(&opts.connDB, "conn-db", "", "database used to run CREATE DATABASE (default: postgres, or template1 when cloning postgres)")
	cmd.Flags().StringVar(&opts.owner, "owner", "", "best-effort owner change after clone")
	cmd.Flags().IntVar(&opts.connLimit, "conn-limit", 0, "connection limit for cloned database (-1 = no limit, 0 = disallow)")
}

func buildCloneOptions(cli *cloneCLIOptions, sourceDB, destDB string, connLimitSet bool) *postgres.CloneOptions {
	return &postgres.CloneOptions{
		DbSU:         pgConfig.DbSU,
		Plan:         cli.plan,
		Yes:          cli.yes,
		SourceDB:     sourceDB,
		DestDB:       destDB,
		Owner:        cli.owner,
		Port:         cli.port,
		ConnDB:       cli.connDB,
		ConnLimit:    cli.connLimit,
		ConnLimitSet: connLimitSet,
	}
}

func runClone(cmd *cobra.Command, opts *postgres.CloneOptions) error {
	if opts == nil {
		return handleCodedCommandError[*postgres.CloneError](cmd, &postgres.CloneError{Code: output.CodeForkInvalidArgs, Err: errors.New("clone options are required")}, "database clone failed", output.CodeForkPrecheckFailed)
	}
	if opts.Plan {
		plan, err := postgres.PlanClone(opts)
		if err != nil {
			return handleCodedCommandError[*postgres.CloneError](cmd, err, "database clone failed", output.CodeForkPrecheckFailed)
		}
		return handlePlanOutput(plan)
	}

	if config.IsStructuredOutput() {
		if !opts.Yes {
			normalized, err := postgres.NormalizeCloneOptions(opts)
			if err != nil {
				return handleAuxResult(output.Fail(output.CodeForkInvalidArgs, err.Error()))
			}
			return requireStructuredConfirmation(structuredConfirmSpec{
				Module:         "pg",
				Code:           output.CodeForkConfirmationRequired,
				Message:        "pg clone requires explicit confirmation",
				Command:        "clone",
				Boundary:       "pg:local-instance",
				Risk:           "high",
				ExecuteCommand: postgres.BuildCloneConfirmationCommand(normalized, true, false),
				PlanCommand:    postgres.BuildCloneConfirmationCommand(normalized, false, true),
			})
		}
		return handleAuxResult(postgres.ExecuteCloneResult(opts))
	}

	if err := postgres.ExecuteClone(opts); err != nil {
		return runtimeCommandError(cmd, wrapCodedError[*postgres.CloneError](err, "database clone failed", output.CodeForkPrecheckFailed))
	}
	return nil
}

// ============================================================================
// Connection Commands
// ============================================================================

func pgConnectionArgError(cmd *cobra.Command, err error) error {
	if err == nil {
		return nil
	}
	return preRunParamError(output.MODULE_PG, cmd, "invalid "+cmd.Name()+" parameters", err.Error())
}

var pgPsqlCmd = &cobra.Command{
	Use:         "psql [dbname]",
	Short:       "Connect to PostgreSQL database via psql",
	Aliases:     []string{"sql", "connect"},
	Annotations: ancsAnn("pig postgres psql", "action", "volatile", "safe", false, "medium", "none", "dbsu", 0),
	Args: cobra.MatchAll(cobra.MaximumNArgs(1), func(cmd *cobra.Command, args []string) error {
		return pgConnectionArgError(cmd, postgres.ValidateMaintenanceDatabase(firstArg(args)))
	}),
	Example: `  pig pg psql                    # connect to postgres database
  pig pg psql mydb               # connect to specific database
  pig pg psql mydb -c "SELECT 1" # run single command
  pig pg psql -f script.sql      # run SQL script file`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dbname := firstArg(args)
		opts := &postgres.PsqlOptions{
			Command: pgPsqlCommand,
			File:    pgPsqlFile,
		}
		if config.IsStructuredOutput() && pgPsqlCommand == "" && pgPsqlFile == "" {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres psql",
				"interactive psql session is not supported in structured output",
				"use -c/--command or -f/--file when using -o json/-o yaml",
				args,
				map[string]interface{}{"database": dbname},
			)
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres psql", args, map[string]interface{}{
			"database": dbname,
			"file":     pgPsqlFile,
		}, func() error {
			return postgres.Psql(pgConfig, dbname, opts)
		})
	},
}

var pgPsCmd = &cobra.Command{
	Use:         "ps",
	Short:       "Show PostgreSQL connections",
	Aliases:     []string{"activity", "act"},
	Annotations: ancsAnn("pig postgres ps", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args: cobra.MatchAll(cobra.ExactArgs(0), func(cmd *cobra.Command, _ []string) error {
		return pgConnectionArgError(cmd, postgres.ValidateConnectionIdentifiers(pgPsUser, pgPsDatabase))
	}),
	Example: `  pig pg ps                      # show client connections
  pig pg ps -a                   # show all connections
  pig pg ps -u admin             # filter by user
  pig pg ps -d mydb              # filter by database`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.PsOptions{
			All:      pgPsAll,
			User:     pgPsUser,
			Database: pgPsDatabase,
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres ps", args, map[string]interface{}{
			"all":      pgPsAll,
			"user":     pgPsUser,
			"database": pgPsDatabase,
		}, func() error {
			return postgres.Ps(pgConfig, opts)
		})
	},
}

var pgKillCmd = &cobra.Command{
	Use:         "kill",
	Short:       "Kill PostgreSQL connections (dry-run by default)",
	Aliases:     []string{"k"},
	Annotations: ancsAnn("pig postgres kill", "action", "volatile", "unsafe", false, "high", "recommended", "dbsu", 1000),
	Args: cobra.MatchAll(cobra.ExactArgs(0),
		rejectEmptySelectors(output.MODULE_PG, "database", "user", "state", "query"),
		func(cmd *cobra.Command, _ []string) error {
			return pgConnectionArgError(cmd, postgres.ValidateKillOptions(pgKillOptions(cmd)))
		}),
	Example: `  pig pg kill                    # show what would be killed (dry-run)
  pig pg kill -x                 # actually kill connections
  pig pg kill --pid 12345 -x     # kill specific PID
  pig pg kill -u admin -x        # kill connections by user
  pig pg kill -d mydb -x         # kill connections to database
  pig pg kill -s idle -x         # kill idle connections
  pig pg kill --cancel -x        # cancel queries instead of terminate
  pig pg kill --watch 5 -x       # repeat every 5 seconds`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := pgKillOptions(cmd)
		if pgKillPlan {
			return handlePlanOutput(postgres.BuildKillPlan(pgConfig, opts))
		}
		if config.IsStructuredOutput() && pgKillWatch > 0 {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres kill",
				"watch mode is not supported in structured output",
				"remove --watch/-w when using -o json/-o yaml",
				args,
				map[string]interface{}{"watch": pgKillWatch},
			)
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres kill", args, map[string]interface{}{
			"execute":  opts.Execute,
			"pid":      opts.Pid,
			"user":     opts.User,
			"database": opts.Db,
			"state":    opts.State,
			"query":    opts.Query,
			"all":      opts.All,
			"cancel":   opts.Cancel,
			"watch":    opts.Watch,
		}, func() error {
			return postgres.Kill(pgConfig, opts)
		})
	},
}

type forkCLIOptions struct {
	plan  bool
	yes   bool
	list  bool
	force bool
	start bool

	sourceData string
	destData   string
	sourcePort int
	destPort   int
	timeout    int
	stopMode   string
	stopBefore bool
}

func (o *forkCLIOptions) syncCommon(parent *forkCLIOptions) {
	if parent == nil {
		return
	}
	o.plan = parent.plan
	o.yes = parent.yes
}

func newPgForkCommand() *cobra.Command {
	opts := &forkCLIOptions{}
	cmd := &cobra.Command{
		Use:          "fork [name|command]",
		Short:        "Manage local disposable PostgreSQL physical forks",
		Args:         forkArgs(opts),
		SilenceUsage: true,
		Annotations: mergeAnn(ancsAnn("pig postgres fork", "action", "volatile", "unsafe", false, "critical", "required", "dbsu", 600000), map[string]string{
			"args.name|command.required_unless": "--list", "args.name|command.desc": "Fork name or subcommand. Omit with --list.",
		}),
		Long: `Manage local disposable PostgreSQL physical forks.

Use "pig pg fork init <name>" to create a managed fork under /pg/data-<name>.
The shorthand "pig pg fork <name>" is kept as an alias for init. An explicit
--dst-data creates an unmanaged fork outside the enumerated /pg/data-* set.`,
		Example: `  pig pg fork init dev                  # /pg/data -> /pg/data-dev
  pig pg fork dev                       # shorthand for "pig pg fork init dev"
  pig pg fork init dev -D /pg/data2 --src-port 15431
  pig pg fork init dev --start --dst-port 15440 # start fork on a specific destination port
  pig pg fork init dev --dst-data /tmp/dev      # unmanaged destination escape hatch
  pig pg fork list                      # list managed /pg/data-* forks
  pig pg fork stop dev                  # stop a managed fork
  pig pg fork rm dev --stop             # stop and remove a running fork`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if opts.list {
				return runForkList(cmd)
			}
			return runFork(cmd, buildInstanceOptions(opts, args[0]))
		},
	}
	setPgForkUseLine(cmd, "pig pg fork [name|command] (omit with --list)")
	addForkCommonFlags(cmd, opts)
	addPgForkFlags(cmd, opts)
	cmd.AddCommand(newPgForkInitCommand(opts))
	cmd.AddCommand(newPgForkListCommand())
	cmd.AddCommand(newPgForkStartCommand(opts))
	cmd.AddCommand(newPgForkStopCommand(opts))
	cmd.AddCommand(newPgForkRemoveCommand(opts))
	return cmd
}

func addForkCommonFlags(cmd *cobra.Command, opts *forkCLIOptions) {
	addPlanFlags(cmd, &opts.plan, &opts.yes)
}

func addPgForkFlags(cmd *cobra.Command, opts *forkCLIOptions) {
	cmd.Flags().BoolVar(&opts.list, "list", false, "list local forks under /pg/data-*")
	addPgForkCreateFlags(cmd, opts)
}

func newPgForkInitCommand(parentOpts *forkCLIOptions) *cobra.Command {
	opts := &forkCLIOptions{}
	cmd := &cobra.Command{
		Use:          "init <name>",
		Aliases:      []string{"create"},
		Short:        "Create a PostgreSQL physical fork",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		Annotations:  ancsAnn("pig postgres fork init", "action", "volatile", "unsafe", false, "critical", "required", "dbsu", 600000),
		Example: `  pig pg fork init dev
  pig pg fork init dev --start
  pig pg fork init dev -D /pg/data2 --src-port 15431
  pig pg fork init dev --dst-data /tmp/dev-fork --dst-port 15440`,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.syncCommon(parentOpts)
			return runFork(cmd, buildInstanceOptions(opts, args[0]))
		},
	}
	setPgForkUseLine(cmd, "pig pg fork init <name>")
	addPgForkCreateFlags(cmd, opts)
	return cmd
}

func addPgForkCreateFlags(cmd *cobra.Command, opts *forkCLIOptions) {
	cmd.Flags().BoolVarP(&opts.force, "force", "f", false, "replace existing stopped fork data directory and skip confirmation")
	addForkStartFlag(cmd, opts)
	cmd.Flags().StringVar(&opts.sourceData, "src-data", "", "source PostgreSQL data directory (also set by pg -D/--data; default: $PG_DATA or /pg/data)")
	cmd.Flags().IntVar(&opts.sourcePort, "src-port", 0, "source PostgreSQL port (default: 5432 or $PG_PORT)")
	cmd.Flags().StringVar(&opts.destData, "dst-data", "", "unmanaged destination data directory escape hatch")
	cmd.Flags().IntVar(&opts.destPort, "dst-port", 0, "destination PostgreSQL port (default: first free port from 15432)")
	cmd.Flags().IntVarP(&opts.timeout, "timeout", "t", 0, "startup timeout in seconds")
}

func newPgForkListCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:          "list",
		Short:        "List managed PostgreSQL forks",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		Annotations:  ancsAnn("pig postgres fork list", "query", "volatile", "safe", true, "safe", "none", "dbsu", 1000),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runForkList(cmd)
		},
	}
	setPgForkUseLine(cmd, "pig pg fork list")
	return cmd
}

func newPgForkStartCommand(parentOpts *forkCLIOptions) *cobra.Command {
	opts := &forkCLIOptions{}
	cmd := &cobra.Command{
		Use:          "start [name]",
		Short:        "Start a PostgreSQL fork",
		Args:         forkTargetArgs(opts),
		SilenceUsage: true,
		Annotations: mergeAnn(ancsAnn("pig postgres fork start", "action", "volatile", "unsafe", true, "medium", "none", "dbsu", 10000), map[string]string{
			"args.name.required_unless": "--dst-data", "args.name.desc": "Managed fork name. Omit with --dst-data.",
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.syncCommon(parentOpts)
			if len(args) > 0 {
				opts.destData = ""
			}
			if opts.plan {
				return runForkTargetPlan("start", opts, firstArg(args), "Start PostgreSQL fork")
			}
			return runForkAction(cmd, "fork start", func() (postgres.ResultData, error) {
				return postgres.StartFork(buildForkTargetOptions(opts, firstArg(args)))
			})
		},
	}
	setPgForkUseLine(cmd, "pig pg fork start <name>|--dst-data <dir>")
	cmd.Flags().StringVar(&opts.destData, "dst-data", "", "unmanaged fork data directory")
	cmd.Flags().IntVar(&opts.destPort, "dst-port", 0, "destination PostgreSQL port override")
	cmd.Flags().IntVarP(&opts.timeout, "timeout", "t", 0, "startup timeout in seconds")
	return cmd
}

func newPgForkStopCommand(parentOpts *forkCLIOptions) *cobra.Command {
	opts := &forkCLIOptions{}
	cmd := &cobra.Command{
		Use:          "stop [name]",
		Short:        "Stop a PostgreSQL fork",
		Args:         forkTargetArgs(opts),
		SilenceUsage: true,
		Annotations: mergeAnn(ancsAnn("pig postgres fork stop", "action", "volatile", "unsafe", true, "high", "recommended", "dbsu", 10000), map[string]string{
			"args.name.required_unless": "--dst-data", "args.name.desc": "Managed fork name. Omit with --dst-data.",
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.syncCommon(parentOpts)
			if len(args) > 0 {
				opts.destData = ""
			}
			if opts.plan {
				return runForkTargetPlan("stop", opts, firstArg(args), "Stop PostgreSQL fork")
			}
			return runForkAction(cmd, "fork stop", func() (postgres.ResultData, error) {
				return postgres.StopFork(buildForkTargetOptions(opts, firstArg(args)))
			})
		},
	}
	setPgForkUseLine(cmd, "pig pg fork stop <name>|--dst-data <dir>")
	cmd.Flags().StringVar(&opts.destData, "dst-data", "", "unmanaged fork data directory")
	cmd.Flags().StringVarP(&opts.stopMode, "mode", "m", "", "shutdown mode: smart, fast, or immediate")
	cmd.Flags().IntVarP(&opts.timeout, "timeout", "t", 0, "shutdown timeout in seconds")
	return cmd
}

func newPgForkRemoveCommand(parentOpts *forkCLIOptions) *cobra.Command {
	opts := &forkCLIOptions{}
	cmd := &cobra.Command{
		Use:          "rm [name]",
		Aliases:      []string{"remove", "delete"},
		Short:        "Remove a PostgreSQL fork",
		Args:         forkTargetArgs(opts),
		SilenceUsage: true,
		Annotations: mergeAnn(ancsAnn("pig postgres fork rm", "action", "volatile", "unsafe", false, "critical", "required", "dbsu", 30000), map[string]string{
			"args.name.required_unless": "--dst-data", "args.name.desc": "Managed fork name. Omit with --dst-data.",
		}),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.syncCommon(parentOpts)
			if len(args) > 0 {
				opts.destData = ""
			}
			if opts.plan {
				return runForkTargetPlan("rm", opts, firstArg(args), "Remove PostgreSQL fork")
			}
			if err := requireForkRemoveStructuredConfirmation(opts, firstArg(args)); err != nil {
				return err
			}
			return runForkAction(cmd, "fork remove", func() (postgres.ResultData, error) {
				return postgres.RemoveFork(buildForkTargetOptions(opts, firstArg(args)))
			})
		},
	}
	setPgForkUseLine(cmd, "pig pg fork rm <name>|--dst-data <dir>")
	cmd.Flags().StringVar(&opts.destData, "dst-data", "", "unmanaged fork data directory")
	cmd.Flags().BoolVarP(&opts.force, "force", "f", false, "skip confirmation for stopped forks")
	cmd.Flags().BoolVar(&opts.stopBefore, "stop", false, "stop a running fork before removing it")
	cmd.Flags().StringVarP(&opts.stopMode, "mode", "m", "", "shutdown mode when --stop is used: smart, fast, or immediate")
	cmd.Flags().IntVarP(&opts.timeout, "timeout", "t", 0, "shutdown timeout in seconds")
	return cmd
}

func addForkStartFlag(cmd *cobra.Command, opts *forkCLIOptions) {
	cmd.Flags().BoolVarP(&opts.start, "start", "s", false, "start forked instance after copy")
	cmd.Flags().BoolVarP(&opts.start, "run", "r", false, "deprecated alias for --start")
	_ = cmd.Flags().MarkHidden("run")
}

func setPgForkUseLine(cmd *cobra.Command, useLine string) {
	// SetUsageTemplate pulls in reflective method lookup across the binary.
	// Render a copy so the alias only affects text, leaving machine help intact.
	defaultUsage := (&cobra.Command{}).UsageFunc()
	cmd.SetUsageFunc(func(c *cobra.Command) error {
		view := *c
		view.SetUsageFunc(defaultUsage)
		usage := view.UsageString()
		usage = strings.Replace(usage, view.UseLine(), useLine, 1)
		usage = strings.ReplaceAll(usage, view.CommandPath()+" [command]", "pig pg fork [command]")
		_, err := fmt.Fprint(c.OutOrStderr(), usage)
		return err
	})
}

func buildInstanceOptions(cli *forkCLIOptions, name string) *postgres.Options {
	sourceData := cli.sourceData
	if sourceData == "" {
		sourceData = pgConfig.PgData
	}
	return &postgres.Options{
		Kind:    postgres.KindInstance,
		DbSU:    pgConfig.DbSU,
		Plan:    cli.plan,
		Yes:     cli.yes || cli.force,
		Start:   cli.start,
		Replace: cli.force,
		Instance: postgres.InstanceOptions{
			Name:       name,
			SourceData: sourceData,
			SourcePort: cli.sourcePort,
			DestData:   cli.destData,
			DestPort:   cli.destPort,
			Timeout:    cli.timeout,
		},
	}
}

func buildForkTargetOptions(cli *forkCLIOptions, name string) postgres.ForkTargetOptions {
	return postgres.ForkTargetOptions{
		DbSU:       pgConfig.DbSU,
		Name:       name,
		DestData:   cli.destData,
		DestPort:   cli.destPort,
		Timeout:    cli.timeout,
		StopMode:   cli.stopMode,
		Force:      cli.force,
		StopBefore: cli.stopBefore,
		Yes:        cli.yes || cli.force,
		Progress:   !config.IsStructuredOutput(),
	}
}

func forkArgs(opts *forkCLIOptions) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if opts.list {
			if len(args) != 0 {
				return forkOperandError(cmd, errors.New("--list does not accept a fork name"))
			}
			return nil
		}
		return forkOperandError(cmd, cobra.ExactArgs(1)(cmd, args))
	}
}

func forkTargetArgs(opts *forkCLIOptions) cobra.PositionalArgs {
	return func(cmd *cobra.Command, args []string) error {
		if opts.destData != "" {
			if len(args) != 0 {
				return forkOperandError(cmd, errors.New("fork name and --dst-data are mutually exclusive"))
			}
			target, err := postgres.ResolveForkTarget(postgres.ForkTargetOptions{DestData: opts.destData})
			if err != nil {
				return forkOperandError(cmd, err)
			}
			opts.destData = target
			return nil
		}
		if err := cobra.ExactArgs(1)(cmd, args); err != nil {
			return forkOperandError(cmd, err)
		}
		return forkOperandError(cmd, postgres.ValidateForkName(args[0]))
	}
}

func forkOperandError(cmd *cobra.Command, err error) error {
	return handleCodedCommandError[*postgres.ForkError](cmd, err, "", output.CodeForkInvalidArgs)
}

func runForkList(cmd *cobra.Command) error {
	forks, err := postgres.ListForks(pgConfig.DbSU)
	if err != nil {
		return handleCodedCommandError[*postgres.ForkError](cmd, err, "fork failed", output.CodeForkPrecheckFailed)
	}
	if config.IsStructuredOutput() {
		return handleAuxResult(output.OK("fork list", forks))
	}
	_, err = fmt.Fprint(cmd.OutOrStdout(), postgres.RenderForkList(forks, time.Now()))
	return err
}

func runFork(cmd *cobra.Command, opts *postgres.Options) error {
	if opts == nil {
		return handleCodedCommandError[*postgres.ForkError](cmd, &postgres.ForkError{Code: output.CodeForkInvalidArgs, Err: errors.New("fork options are required")}, "fork failed", output.CodeForkPrecheckFailed)
	}
	if opts.Instance.DestData != "" && !config.IsStructuredOutput() {
		utils.PrintWarn("--dst-data creates an unmanaged fork; it will not appear in `pig pg fork list`")
	}
	if opts.Plan {
		plan, err := postgres.Plan(opts)
		if err != nil {
			return handleCodedCommandError[*postgres.ForkError](cmd, err, "fork failed", output.CodeForkPrecheckFailed)
		}
		return handlePlanOutput(plan)
	}

	if config.IsStructuredOutput() {
		if !opts.Yes && !opts.Replace {
			normalized, err := postgres.NormalizeOptions(opts)
			if err != nil {
				return handleAuxResult(output.Fail(output.CodeForkInvalidArgs, err.Error()))
			}
			return requireStructuredConfirmation(structuredConfirmSpec{
				Module:         "pg",
				Code:           output.CodeForkConfirmationRequired,
				Message:        "pg fork init requires explicit confirmation",
				Command:        "fork init",
				Boundary:       "pg:local-instance",
				Risk:           "critical",
				ExecuteCommand: postgres.BuildForkConfirmationCommand(normalized, true, false),
				PlanCommand:    postgres.BuildForkConfirmationCommand(normalized, false, true),
			})
		}
		return handleAuxResult(postgres.ExecuteResult(opts))
	}

	if err := postgres.Execute(opts); err != nil {
		return runtimeCommandError(cmd, wrapCodedError[*postgres.ForkError](err, "fork failed", output.CodeForkPrecheckFailed))
	}
	return nil
}

func runForkAction(cmd *cobra.Command, message string, action func() (postgres.ResultData, error)) error {
	result, err := action()
	if err != nil {
		return handleCodedCommandError[*postgres.ForkError](cmd, err, "fork failed", output.CodeForkPrecheckFailed)
	}
	if config.IsStructuredOutput() {
		return handleAuxResult(output.OK(message, result))
	}
	fmt.Fprint(os.Stderr, postgres.ForkActionHint(message, result))
	return nil
}

func requireForkRemoveStructuredConfirmation(cli *forkCLIOptions, name string) error {
	if !config.IsStructuredOutput() || cli == nil || cli.yes || cli.force {
		return nil
	}
	executeCmd := postgres.BuildForkTargetCommand("rm", buildForkTargetOptions(cli, name))
	return requireStructuredConfirmation(structuredConfirmSpec{
		Module:         "pg",
		Code:           output.CodeForkConfirmationRequired,
		Message:        "pg fork rm requires explicit confirmation",
		Command:        "fork rm",
		Boundary:       "pg:local-instance",
		Risk:           "critical",
		ExecuteCommand: executeCmd + " --yes",
		PlanCommand:    executeCmd + " --plan",
	})
}

func runForkTargetPlan(verb string, cli *forkCLIOptions, name string, description string) error {
	return handlePlanOutput(postgres.BuildForkTargetPlan(verb, buildForkTargetOptions(cli, name), description))
}

// ============================================================================
// Log Commands
// ============================================================================

var pgLogCmd = &cobra.Command{
	Use:         "log",
	Short:       "View PostgreSQL log files",
	Aliases:     []string{"l"},
	Annotations: ancsAnn("pig postgres log", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Long: `View and search PostgreSQL log files in /pg/log/postgres directory.

	  pig pg log                   # show latest log lines
	  pig pg log -f                # tail -f latest log
	  pig pg log list              # list log files
	  pig pg log tail              # tail -f latest log
	  pig pg log show [-n 50]      # show last N lines
	  pig pg log less              # open in less
	  pig pg log grep <pattern>    # search logs`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if pgLogFollow {
			return runLogStream(output.MODULE_PG, "pig postgres log", "pig pg log show", pgLogNum, args,
				map[string]interface{}{"follow": pgLogFollow, "lines": pgLogNum}, func() error {
					return postgres.LogTail(postgres.GetLogDir(pgConfig), "", pgLogNum, postgres.GetDbSU(pgConfig))
				})
		}
		return runPgLogSnapshot("pig pg log", "pig postgres log", "", args, map[string]interface{}{
			"log_dir": postgres.GetLogDir(pgConfig),
			"follow":  pgLogFollow,
			"lines":   pgLogNum,
		})
	},
}

var pgLogListCmd = &cobra.Command{
	Use:         "list",
	Short:       "List log files",
	Aliases:     []string{"ls"},
	Annotations: ancsAnn("pig postgres log list", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_PG, "pig postgres log list", args, map[string]interface{}{
			"log_dir": postgres.GetLogDir(pgConfig),
		}, func() error {
			return postgres.LogList(postgres.GetLogDir(pgConfig), postgres.GetDbSU(pgConfig))
		})
	},
}

var pgLogTailCmd = &cobra.Command{
	Use:         "tail [file]",
	Short:       "Tail log file (follow mode)",
	Aliases:     []string{"t", "f"},
	Annotations: ancsAnn("pig postgres log tail", "query", "volatile", "safe", true, "safe", "none", "dbsu", 0),
	Args:        cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		file := firstArg(args)
		return runLogStream(output.MODULE_PG, "pig postgres log tail", "pig pg log show", pgLogNum, args,
			map[string]interface{}{"file": file, "lines": pgLogNum}, func() error {
				return postgres.LogTail(postgres.GetLogDir(pgConfig), file, pgLogNum, postgres.GetDbSU(pgConfig))
			})
	},
}

var pgLogCatCmd = &cobra.Command{
	Use:         "show [file]",
	Short:       "Show log file content",
	Aliases:     []string{"cat", "c"},
	Annotations: ancsAnn("pig postgres log show", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		file := firstArg(args)
		return runPgLogSnapshot("pig pg log show", "pig postgres log show", file, args, map[string]interface{}{
			"log_dir": postgres.GetLogDir(pgConfig),
			"file":    file,
			"lines":   pgLogNum,
		})
	},
}

var pgLogLessCmd = &cobra.Command{
	Use:         "less [file]",
	Short:       "Open log file in less",
	Aliases:     []string{"vi", "v"},
	Annotations: ancsAnn("pig postgres log less", "query", "volatile", "safe", true, "safe", "none", "dbsu", 0),
	Args:        cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		file := firstArg(args)
		if config.IsStructuredOutput() {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres log less",
				"interactive log viewer is not supported in structured output",
				"use 'pig pg log show -n N -o json' for structured snapshot",
				args,
				map[string]interface{}{"file": file},
			)
		}
		return postgres.LogLess(postgres.GetLogDir(pgConfig), file, postgres.GetDbSU(pgConfig))
	},
}

var pgLogGrepCmd = &cobra.Command{
	Use:         "grep <pattern> [file]",
	Short:       "Search log files",
	Aliases:     []string{"g", "search"},
	Annotations: ancsAnn("pig postgres log grep", "query", "volatile", "safe", true, "safe", "none", "dbsu", 5000),
	Args: func(cmd *cobra.Command, args []string) error {
		cmd.SilenceErrors = false
		cmd.SilenceUsage = false
		return cobra.RangeArgs(1, 2)(cmd, args)
	},
	RunE: func(cmd *cobra.Command, args []string) error {
		file := ""
		if len(args) > 1 {
			file = args[1]
		}
		logDir := postgres.GetLogDir(pgConfig)
		params := map[string]interface{}{
			"log_dir":     logDir,
			"pattern":     args[0],
			"file":        file,
			"ignore_case": pgLogGrepIgnoreCase,
			"context":     pgLogGrepContext,
		}
		if config.IsStructuredOutput() {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres log grep",
				"log grep is not supported in structured output",
				"use VictoriaLogs for structured log filtering",
				args,
				params,
			)
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres log grep", args, params, func() error {
			err := postgres.LogGrep(logDir, args[0], file, pgLogGrepIgnoreCase, pgLogGrepContext, postgres.GetDbSU(pgConfig))
			if utils.IsSilentExit(err) {
				cmd.SilenceErrors = true
				cmd.SilenceUsage = true
			}
			return err
		})
	},
}

// ============================================================================
// Maintenance Commands
// ============================================================================

const pgMaintenanceDatabaseHelp = `

The optional database name defaults to postgres. It is a literal name, not a
libpq connection string: names containing '=' or beginning with postgres:// or
postgresql:// are rejected. Use the native client for connection strings.
For a name beginning with '-', put all options before '--', then the name.
Use --all without a database name. Vacuum, analyze, and freeze enumerate non-template
databases and validate the full list before maintenance starts.`

var pgMaintenanceArgs = cobra.MatchAll(cobra.MaximumNArgs(1),
	rejectEmptySelectors(output.MODULE_PG, "schema", "table"), pgMaintenanceDatabaseArgs)

func pgMaintenanceDatabaseArgs(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if args[0] == "" {
		return preRunParamError(output.MODULE_PG, cmd, "invalid maintenance database", "database name must not be empty")
	}
	if err := postgres.ValidateMaintenanceDatabase(args[0]); err != nil {
		// Args run before module setup. Initialize structured errors here and
		// omit the raw operand, which may contain a password.
		return preRunParamError(output.MODULE_PG, cmd, "invalid maintenance database", err.Error())
	}
	if pgMaintAll {
		return preRunParamError(output.MODULE_PG, cmd, "conflicting targets", "use either a database name or --all")
	}
	return nil
}

var pgVacuumCmd = &cobra.Command{
	Use:         "vacuum [dbname]",
	Short:       "Vacuum database tables",
	Long:        "Vacuum database tables. Combine --schema with --table; for a whole schema, use native vacuumdb --schema." + pgMaintenanceDatabaseHelp,
	Aliases:     []string{"vac", "vc"},
	Annotations: ancsAnn("pig postgres vacuum", "action", "volatile", "restricted", true, "low", "none", "dbsu", 60000),
	Args:        pgMaintenanceArgs,
	Example: `  pig pg vacuum                  # vacuum the postgres database
  pig pg vacuum mydb             # vacuum specific database
  pig pg vacuum -a               # vacuum all databases
  pig pg vacuum mydb -t mytable  # vacuum specific table
  pig pg vacuum mydb --schema myschema -t mytable # vacuum a table in a schema
  pig pg vacuum mydb --full      # VACUUM FULL (exclusive lock)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dbname := firstArg(args)
		opts := &postgres.VacuumOptions{
			MaintOptions: currentPgMaintOptions(),
			Full:         pgMaintFull,
		}
		if err := postgres.ValidateVacuumOptions(pgMaintSchema, pgMaintTable); err != nil {
			return structuredParamError(
				output.MODULE_PG,
				"pig postgres vacuum",
				"invalid vacuum parameters",
				err.Error(),
				args,
				maintenanceParams(dbname, map[string]interface{}{"plan": pgMaintPlan, "full": pgMaintFull}),
			)
		}
		if pgMaintPlan {
			return handlePlanOutput(postgres.BuildVacuumPlan(pgConfig, dbname, opts))
		}
		if config.IsStructuredOutput() && pgMaintFull && !pgMaintYes {
			return requireStructuredConfirmation(structuredConfirmSpec{
				Module:         "pg",
				Code:           output.CodePgConfirmationRequired,
				Message:        "pg vacuum --full requires explicit confirmation",
				Command:        "vacuum",
				Boundary:       "pg:local-instance",
				Risk:           "high",
				ExecuteCommand: postgres.BuildVacuumCommand(pgConfig, dbname, opts, false),
				ExecuteReason:  "execute VACUUM FULL after explicit confirmation",
				PlanCommand:    postgres.BuildVacuumCommand(pgConfig, dbname, opts, true),
				PlanReason:     "preview VACUUM FULL impact",
			})
		}
		if pgMaintFull {
			if err := requireTextHighRiskConfirmation(pgMaintYes,
				"VACUUM FULL rewrites relations and requires exclusive locks",
				"pg vacuum --full",
			); err != nil {
				return runtimeCommandError(cmd, err)
			}
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres vacuum", args,
			maintenanceParams(dbname, map[string]interface{}{"full": pgMaintFull, "yes": pgMaintYes}),
			func() error {
				return pgVacuumCommandExec(pgConfig, dbname, opts)
			})
	},
}

var pgAnalyzeCmd = &cobra.Command{
	Use:         "analyze [dbname]",
	Short:       "Analyze database tables",
	Long:        "Analyze database tables." + pgMaintenanceDatabaseHelp,
	Aliases:     []string{"ana", "az"},
	Annotations: ancsAnn("pig postgres analyze", "action", "volatile", "restricted", true, "safe", "none", "dbsu", 60000),
	Args:        pgMaintenanceArgs,
	Example: `  pig pg analyze                 # analyze the postgres database
  pig pg analyze mydb            # analyze specific database
  pig pg analyze -a              # analyze all databases
  pig pg analyze mydb -t mytable # analyze specific table`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dbname := firstArg(args)
		opts := currentPgMaintOptions()
		params := maintenanceParams(dbname, nil)
		if err := postgres.ValidateMaintenanceOptions(pgMaintSchema, pgMaintTable); err != nil {
			return structuredParamError(
				output.MODULE_PG, "pig postgres analyze", "invalid analyze parameters", err.Error(), args, params,
			)
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres analyze", args, params, func() error {
			return postgres.Analyze(pgConfig, dbname, &opts)
		})
	},
}

var pgFreezeCmd = &cobra.Command{
	Use:         "freeze [dbname]",
	Short:       "Vacuum freeze database",
	Long:        "Vacuum freeze database tables. Combine --schema with --table; for a whole schema, use native vacuumdb --schema." + pgMaintenanceDatabaseHelp,
	Annotations: ancsAnn("pig postgres freeze", "action", "volatile", "restricted", true, "low", "none", "dbsu", 60000),
	Args:        pgMaintenanceArgs,
	Example: `  pig pg freeze                  # vacuum freeze the postgres database
  pig pg freeze mydb             # vacuum freeze specific database
  pig pg freeze -a               # vacuum freeze all databases`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dbname := firstArg(args)
		opts := postgres.FreezeOptions(currentPgMaintOptions())
		params := maintenanceParams(dbname, nil)
		if err := postgres.ValidateVacuumOptions(pgMaintSchema, pgMaintTable); err != nil {
			return structuredParamError(
				output.MODULE_PG, "pig postgres freeze", "invalid freeze parameters", err.Error(), args, params,
			)
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres freeze", args, params, func() error {
			return postgres.Freeze(pgConfig, dbname, &opts)
		})
	},
}

var pgRepackCmd = &cobra.Command{
	Use:         "repack [dbname]",
	Short:       "Repack database tables (requires pg_repack)",
	Long:        "Repack database tables with pg_repack. Use --all without --schema or --table." + pgMaintenanceDatabaseHelp,
	Aliases:     []string{"rp"},
	Annotations: ancsAnn("pig postgres repack", "action", "volatile", "unsafe", true, "medium", "recommended", "dbsu", 300000),
	Args: cobra.MatchAll(pgMaintenanceArgs, func(cmd *cobra.Command, args []string) error {
		return pgConnectionArgError(cmd, postgres.ValidateRepackOptions(firstArg(args), currentPgMaintOptions()))
	}),
	Example: `  pig pg repack mydb             # repack all tables in database
  pig pg repack -a               # repack all databases
  pig pg repack mydb -t mytable  # repack specific table
  pig pg repack mydb --schema myschema # repack tables in schema
  pig pg repack mydb -j 4        # parallel repack
  pig pg repack mydb --plan      # show repack plan without executing (recommended)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		dbname := firstArg(args)
		opts := &postgres.RepackOptions{
			MaintOptions: currentPgMaintOptions(),
			Jobs:         pgMaintJobs,
			Plan:         pgMaintPlan,
		}
		params := maintenanceParams(dbname, map[string]interface{}{"jobs": pgMaintJobs, "plan": pgMaintPlan})
		if pgMaintPlan {
			return handlePlanOutput(postgres.BuildRepackPlan(pgConfig, dbname, opts))
		}
		return runLegacyStructured(output.MODULE_PG, "pig postgres repack", args, params, func() error {
			return postgres.Repack(pgConfig, dbname, opts)
		})
	},
}

func maintenanceParams(dbname string, extra map[string]interface{}) map[string]interface{} {
	params := map[string]interface{}{
		"database": dbname,
		"all":      pgMaintAll,
		"schema":   pgMaintSchema,
		"table":    pgMaintTable,
		"verbose":  pgMaintVerbose,
	}
	for k, v := range extra {
		params[k] = v
	}
	return params
}

// ============================================================================
// Service Management Commands (via systemctl) - pig pg svc
// ============================================================================

var pgSvcCmd = &cobra.Command{
	Use:         "service",
	Args:        commandGroupArgs,
	RunE:        showCommandHelp,
	Aliases:     []string{"svc", "s"},
	Short:       "Manage postgres systemd service",
	Annotations: ancsAnn("pig postgres service", "query", "stable", "safe", true, "safe", "none", "root", 100),
	Long: `Manage the PostgreSQL systemd service.

These commands control the postgres service via systemctl. Unlike the pg_ctl
commands (pig pg start/stop/restart/reload), these operate through systemd.

Use these commands when PostgreSQL is managed as a systemd service.
For direct pg_ctl operations, use the parent commands instead.`,
}

func newPostgresServiceCommand(action string, aliases []string, example string) *cobra.Command {
	return newServiceActionCommand(output.MODULE_PG, "pig postgres service", "postgres systemd service", action, aliases, example, func(action string) error {
		return utils.RunSystemctl(action, postgres.DefaultSystemdService)
	})
}

var (
	pgSvcStartCmd   = newPostgresServiceCommand("start", []string{"boot", "up"}, `  pig pg svc start                 # systemctl start postgres`)
	pgSvcStopCmd    = newPostgresServiceCommand("stop", []string{"halt", "dn", "down"}, `  pig pg svc stop                  # systemctl stop postgres`)
	pgSvcRestartCmd = newPostgresServiceCommand("restart", []string{"reboot", "rt"}, `  pig pg svc restart               # systemctl restart postgres`)
	pgSvcReloadCmd  = newPostgresServiceCommand("reload", []string{"rl", "hup"}, `  pig pg svc reload                # systemctl reload postgres`)
	pgSvcStatusCmd  = newPostgresServiceCommand("status", []string{"st", "stat"}, `  pig pg svc status                # systemctl status postgres`)
)

func addPlanFlags(cmd *cobra.Command, plan *bool, yes *bool) {
	cmd.PersistentFlags().BoolVar(plan, "plan", false, "show execution plan without running")
	cmd.PersistentFlags().BoolVarP(yes, "yes", "y", false, "skip confirmation prompt")
}

// ============================================================================
// Tune Flags
// ============================================================================

var (
	pgTuneProfile string
	pgTuneCPU     int
	pgTuneMem     int
	pgTuneDisk    int
	pgTuneMaxConn int
	pgTuneShmemR  float64
)

// ============================================================================
// Subcommand: pig pg tune
// ============================================================================

var pgTuneCmd = &cobra.Command{
	Use:     "tune",
	Short:   "Generate optimized PostgreSQL parameters",
	Aliases: []string{"tuning"},
	Args: cobra.MatchAll(cobra.NoArgs, func(cmd *cobra.Command, args []string) error {
		if pgTuneCPU < 0 {
			return preRunParamError(output.MODULE_PG, cmd, "invalid tune parameters", "cpu must be >= 0")
		}
		if pgTuneMem < 0 {
			return preRunParamError(output.MODULE_PG, cmd, "invalid tune parameters", "mem must be >= 0")
		}
		if pgTuneDisk < 0 {
			return preRunParamError(output.MODULE_PG, cmd, "invalid tune parameters", "disk must be >= 0")
		}
		if pgTuneMaxConn < 0 {
			return preRunParamError(output.MODULE_PG, cmd, "invalid tune parameters", "max-conn must be >= 0")
		}
		return nil
	}),
	Annotations: ancsAnn("pig postgres tune", "query", "volatile", "safe",
		true, "safe", "none", "current", 5000),
	Example: `  pig pg tune                        # auto-detect, oltp profile, output params
  pig pg tune -p olap                 # use olap profile
  pig pg tune -c 8 -m 32768 -d 500   # override hardware detection
  pig pg tune -C 500                  # override max_connections
  pig pg tune -R 0.3                  # override shared_buffers ratio
  pig pg tune -o text                 # text output
  pig pg tune -o json                 # structured output (JSON)
  pig pg tune -o yaml                 # structured output (YAML)`,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts := &postgres.TuneOptions{
			Profile:    pgTuneProfile,
			CPU:        pgTuneCPU,
			MemMB:      pgTuneMem,
			DiskGB:     pgTuneDisk,
			MaxConn:    pgTuneMaxConn,
			ShmemRatio: pgTuneShmemR,
		}
		result := postgres.TuneResult(pgConfig, opts)
		return handleAuxResult(result)
	},
}

// ============================================================================
// Registration
// ============================================================================

func registerPgTuneCommands() {
	pgTuneCmd.Flags().StringVarP(&pgTuneProfile, "profile", "p", "oltp",
		"tuning profile: oltp, olap, tiny, crit")
	pgTuneCmd.Flags().IntVarP(&pgTuneCPU, "cpu", "c", 0,
		"CPU cores (0 = auto-detect)")
	pgTuneCmd.Flags().IntVarP(&pgTuneMem, "mem", "m", 0,
		"total memory in MB (0 = auto-detect)")
	pgTuneCmd.Flags().IntVarP(&pgTuneDisk, "disk", "d", 0,
		"data disk size in GB (0 = auto-detect)")
	pgTuneCmd.Flags().IntVarP(&pgTuneMaxConn, "max-conn", "C", 0,
		"override max_connections (0 = use default 100)")
	pgTuneCmd.Flags().Float64VarP(&pgTuneShmemR, "shmem-ratio", "R", 0.25,
		"shared_buffers as fraction of memory (0.1-0.4)")

	pgCmd.AddCommand(pgTuneCmd)
}

func pgKillOptions(cmd *cobra.Command) *postgres.KillOptions {
	return &postgres.KillOptions{
		Execute: pgKillExecute,
		Pid:     pgKillPid,
		PidSet:  cmd.Flags().Changed("pid"),
		User:    pgKillUser,
		Db:      pgKillDb,
		State:   pgKillState,
		Query:   pgKillQuery,
		All:     pgKillAll,
		Cancel:  pgKillCancel,
		Watch:   pgKillWatch,
	}
}

func runPgLogSnapshot(cmdLabel, legacyCmd, file string, args []string, params map[string]interface{}) error {
	logDir, dbsu := postgres.GetLogDir(pgConfig), postgres.GetDbSU(pgConfig)
	return runLogSnapshot(cmdLabel, pgLogNum,
		func() error { return postgres.LogShowJSONL(logDir, file, pgLogNum, dbsu) },
		func() error {
			return runLegacyStructured(output.MODULE_PG, legacyCmd, args, params, func() error {
				return postgres.LogCat(logDir, file, pgLogNum, dbsu)
			})
		})
}

func currentPgMaintOptions() postgres.MaintOptions {
	return postgres.MaintOptions{
		All:     pgMaintAll,
		Schema:  pgMaintSchema,
		Table:   pgMaintTable,
		Verbose: pgMaintVerbose,
	}
}
