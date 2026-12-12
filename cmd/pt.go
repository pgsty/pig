package cmd

import (
	"pig/cli/patroni"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"

	"github.com/spf13/cobra"
)

var (
	patroniDBSU       string
	patroniSetYes     bool
	patroniSetPlan    bool
	patroniLogFollow  bool
	patroniLogLines   int
	patroniLogDir     string
	patroniConfigFile string
	patroniDCSURL     string
	patroniInsecure   bool
)

var (
	patroniPassthroughExec = patroni.CommandOptions.Passthrough
	patroniSetExec         = patroni.CommandOptions.ApplySet
	patroniSystemctlExec   = patroni.Systemctl
)

// patroniCmd is deliberately a runnable parent. Once pflag encounters the
// first non-option token, every remaining token belongs to patronictl.
var patroniCmd = &cobra.Command{
	Use:         "patroni [command] [arguments...]",
	Aliases:     []string{"pt"},
	Short:       "Run patronictl with Pigsty service and config helpers",
	GroupID:     "pigsty",
	Annotations: ancsAnn("pig patroni", "action", "volatile", "unsafe", false, "high", "recommended", "dbsu", 300000),
	Long: `pig pt transparently launches the installed patronictl binary.

Pig only owns config-file selection and these local helpers:
  pig pt set KEY=VALUE...       update PostgreSQL or scalar Patroni settings
  pig pt start|stop             manage the local patroni service
  pig pt service <action>       start, stop, restart, reload, or show service
  pig pt status                 show local and cluster status
  pig pt log ...                view local Patroni logs

Every other command and all arguments after it are passed unchanged to
patronictl. Use "pig pt -- COMMAND ..." to bypass a local-name collision.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return cmd.Help()
		}
		return runtimeCommandError(cmd, patroniPassthroughExec(patroniOptions(), utils.GetDBSU(patroniDBSU), args))
	},
}

func registerPatroniCommand() *cobra.Command {
	patroniCmd.PersistentPreRunE = patroniCommandPreRun
	patroniCmd.Flags().SetInterspersed(false)

	patroniCmd.PersistentFlags().StringVarP(&patroniConfigFile, "config-file", "c", "", "Patroni/patronictl configuration file")
	patroniCmd.PersistentFlags().StringVar(&patroniDBSU, "dbsu", "", "OS user used to execute patronictl (default: postgres)")
	patroniCmd.PersistentFlags().StringVarP(&patroniDCSURL, "dcs-url", "d", "", "override the Patroni DCS URL")
	patroniCmd.PersistentFlags().StringVar(&patroniDCSURL, "dcs", "", "alias for --dcs-url")
	patroniCmd.PersistentFlags().BoolVarP(&patroniInsecure, "insecure", "k", false, "allow TLS without certificate verification")

	patroniSetCmd.Flags().BoolVarP(&patroniSetYes, "yes", "y", false, "skip patronictl confirmation")
	patroniSetCmd.Flags().BoolVar(&patroniSetPlan, "plan", false, "show the translated command without changing configuration")

	patroniLogCmd.PersistentFlags().StringVar(&patroniLogDir, "log-dir", "", "log directory (default: selected config log.dir, then /pg/log/patroni)")
	patroniLogCmd.Flags().BoolVarP(&patroniLogFollow, "follow", "f", false, "follow log output")
	patroniLogCmd.Flags().IntVarP(&patroniLogLines, "lines", "n", 50, "number of lines to show")
	patroniLogTailCmd.Flags().IntVarP(&patroniLogLines, "lines", "n", 50, "number of lines to show")
	patroniLogTailCmd.Flags().BoolP("follow", "f", false, "(no-op: tail always follows)")
	patroniLogCatCmd.Flags().IntVarP(&patroniLogLines, "lines", "n", 50, "number of lines to show")
	patroniLogGrepCmd.Flags().IntP("lines", "n", 0, "search only the last N lines")

	patroniLogCmd.AddCommand(patroniLogCatCmd, patroniLogTailCmd, patroniLogGrepCmd)
	patroniSvcCmd.AddCommand(
		patroniSvcStartCmd,
		patroniSvcStopCmd,
		patroniSvcRestartCmd,
		patroniSvcReloadCmd,
		patroniSvcStatusCmd,
	)
	patroniCmd.AddCommand(
		patroniSetCmd,
		patroniLogCmd,
		patroniStatusCmd,
		patroniStartCmd,
		patroniStopCmd,
		patroniSvcCmd,
	)
	return patroniCmd
}

func patroniCommandPreRun(cmd *cobra.Command, args []string) error {
	if err := commandModulePreRun(cmd, args); err != nil {
		return err
	}
	if patroniEmptyFlagProvided(cmd, "dcs-url", patroniDCSURL) || patroniEmptyFlagProvided(cmd, "dcs", patroniDCSURL) {
		return structuredParamError(
			output.MODULE_PT,
			"pig patroni",
			"invalid --dcs-url",
			"--dcs-url must not be empty or whitespace-only",
			nil,
			nil,
		)
	}
	// A native passthrough has no Pig structured representation. Reject it
	// before config probing or process execution.
	if cmd == patroniCmd && len(args) > 0 && config.IsStructuredOutput() {
		return structuredParamError(
			output.MODULE_PT,
			"pig patroni",
			"native patronictl forwarding supports text output only",
			"use Patronictl's native output option after its command token",
			nil,
			nil,
		)
	}

	return nil
}

func patroniOptions() patroni.CommandOptions {
	return patroni.CommandOptions{ConfigFile: patroniConfigFile, DCSURL: patroniDCSURL, Insecure: patroniInsecure, DBSU: patroniDBSU}
}

func patroniEmptyFlagProvided(cmd *cobra.Command, name, value string) bool {
	if cmd == nil {
		return false
	}
	flag := cmd.Flag(name)
	return flag != nil && flag.Changed && strings.TrimSpace(value) == ""
}

func patroniLogNeedsConfig() bool { return patroniLogDir == "" }

func resolvedPatroniOptions() (patroni.CommandOptions, error) {
	opts, err := patroniOptions().Resolved(utils.GetDBSU(patroniDBSU))
	if err != nil && config.IsStructuredOutput() {
		code := output.StatusCodeOf(err, output.CodePtConfigResolveFailed)
		return opts, handleAuxResult(output.Fail(code, "failed to resolve Patroni configuration").WithDetail(err.Error()))
	}
	return opts, err
}

// Each config-aware helper selects its configuration once. Native execution
// resolves it after looking up patronictl, and service commands run directly.
func withPatroniConfig(needsConfig func() bool, run func(*cobra.Command, []string, patroni.CommandOptions) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if needsConfig != nil && !needsConfig() {
			return run(cmd, args, patroniOptions())
		}
		opts, err := resolvedPatroniOptions()
		if err != nil {
			return err
		}
		return run(cmd, args, opts)
	}
}

var patroniSetCmd = &cobra.Command{
	Use:         "set <key=value>...",
	Short:       "Set PostgreSQL parameters or scalar Patroni controls",
	Args:        cobra.ArbitraryArgs,
	Annotations: ancsAnn("pig patroni set", "action", "volatile", "restricted", false, "medium", "recommended", "dbsu", 3000),
	Example: `
  pig pt set max_connections=200
  pig pt set ttl=60 synchronous_mode=on --yes
  pig pt set shared_buffers=4GB --plan`,
	RunE: func(cmd *cobra.Command, args []string) error {
		redactedArgs := patroni.RedactSetArgs(args)
		pairs, err := patroni.ParseSetPairs(args)
		if err != nil {
			return structuredParamError(
				output.MODULE_PT,
				"pig patroni set",
				"invalid configuration arguments",
				err.Error(),
				redactedArgs,
				nil,
			)
		}

		if patroniSetPlan {
			opts, err := resolvedPatroniOptions()
			if err != nil {
				return err
			}
			return handlePlanOutput(opts.BuildSetPlan(pairs))
		}
		if config.IsStructuredOutput() && !patroniSetYes {
			return requireStructuredConfirmation(structuredConfirmSpec{
				Module:   "pt",
				Code:     output.CodePtConfirmationRequired,
				Message:  "pig patroni set requires --yes (-y)",
				Command:  "pig patroni set",
				Boundary: "pt:dcs-config",
				Risk:     "medium",
			})
		}

		dbsu := utils.GetDBSU(patroniDBSU)
		pgPairs := patroni.PostgreSQLSetTokens(pairs)
		structured := config.IsStructuredOutput()
		var target patroni.CommandOptions
		return runtimeCommandError(cmd, runLegacyStructuredSensitiveWithNextActions(
			output.MODULE_PT,
			"pig patroni set",
			redactedArgs,
			map[string]interface{}{"count": len(pairs)},
			func() []output.NextAction { return target.SetNextActions(pgPairs) },
			func() error {
				target, err = patroniSetExec(patroniOptions(), dbsu, pairs, patroniSetYes)
				if err != nil {
					return err
				}
				if !structured {
					target.PrintSetHints(pgPairs)
				}
				return nil
			},
		))
	},
}

var patroniLogCmd = &cobra.Command{
	Use:         "log",
	Aliases:     []string{"l"},
	Short:       "View patroni logs",
	Annotations: ancsAnn("pig patroni log", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
	RunE: withPatroniConfig(patroniLogNeedsConfig, func(cmd *cobra.Command, args []string, opts patroni.CommandOptions) error {
		if patroniLogFollow {
			return runLogStream(output.MODULE_PT, "pig patroni log", "pig pt log show", patroniLogLines, args,
				map[string]interface{}{"follow": true, "lines": patroniLogLines}, func() error {
					return opts.LogTail(patroniLogDir, utils.GetDBSU(patroniDBSU), patroniLogLines)
				})
		}
		return runLogSnapshot("pig pt log", patroniLogLines,
			func() error { return opts.LogShowJSONL(patroniLogDir, utils.GetDBSU(patroniDBSU), patroniLogLines) },
			func() error {
				logDir := opts.LogDir(patroniLogDir, utils.GetDBSU(patroniDBSU))
				return opts.LogCat(logDir, utils.GetDBSU(patroniDBSU), patroniLogLines)
			})
	}),
}

var patroniLogCatCmd = &cobra.Command{
	Use:         "show",
	Aliases:     []string{"cat", "c", "s"},
	Short:       "Output recent patroni logs",
	Annotations: ancsAnn("pig patroni log show", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
	RunE: withPatroniConfig(patroniLogNeedsConfig, func(cmd *cobra.Command, args []string, opts patroni.CommandOptions) error {
		return runLogSnapshot("pig pt log show", patroniLogLines,
			func() error { return opts.LogShowJSONL(patroniLogDir, utils.GetDBSU(patroniDBSU), patroniLogLines) },
			func() error {
				logDir := opts.LogDir(patroniLogDir, utils.GetDBSU(patroniDBSU))
				return opts.LogCat(logDir, utils.GetDBSU(patroniDBSU), patroniLogLines)
			})
	}),
}

var patroniLogTailCmd = &cobra.Command{
	Use:         "tail",
	Aliases:     []string{"t", "f", "follow"},
	Short:       "Tail patroni logs",
	Annotations: ancsAnn("pig patroni log tail", "query", "volatile", "safe", true, "safe", "none", "dbsu", 0),
	Args:        cobra.NoArgs,
	RunE: withPatroniConfig(patroniLogNeedsConfig, func(cmd *cobra.Command, args []string, opts patroni.CommandOptions) error {
		return runLogStream(output.MODULE_PT, "pig patroni log tail", "pig pt log show", patroniLogLines, args,
			map[string]interface{}{"lines": patroniLogLines}, func() error {
				return opts.LogTail(patroniLogDir, utils.GetDBSU(patroniDBSU), patroniLogLines)
			})
	}),
}

var patroniLogGrepCmd = &cobra.Command{
	Use:         "grep <pattern>",
	Aliases:     []string{"g", "search"},
	Short:       "Search patroni log files",
	Annotations: ancsAnn("pig patroni log grep", "query", "volatile", "safe", true, "safe", "none", "dbsu", 5000),
	Args:        cobra.ExactArgs(1),
	RunE: withPatroniConfig(patroniLogNeedsConfig, func(cmd *cobra.Command, args []string, opts patroni.CommandOptions) error {
		lines := 0
		if cmd.Flags().Changed("lines") {
			lines, _ = cmd.Flags().GetInt("lines")
			if err := validateLogLines(lines); err != nil {
				return err
			}
		}
		logDir := opts.LogDir(patroniLogDir, utils.GetDBSU(patroniDBSU))
		if config.IsStructuredOutput() {
			return structuredParamError(
				output.MODULE_PT,
				"pig patroni log grep",
				"log grep is not supported in structured output",
				"use VictoriaLogs for structured log filtering",
				args,
				map[string]interface{}{"log_dir": logDir, "lines": lines},
			)
		}
		return opts.LogGrep(logDir, utils.GetDBSU(patroniDBSU), args[0], lines)
	}),
}

var patroniStatusCmd = &cobra.Command{
	Use:         "status",
	Aliases:     []string{"st"},
	Short:       "Show local Patroni and cluster status",
	Annotations: ancsAnn("pig patroni status", "query", "stable", "safe", true, "safe", "none", "dbsu", 3000),
	Args:        cobra.NoArgs,
	RunE: withPatroniConfig(nil, func(cmd *cobra.Command, args []string, opts patroni.CommandOptions) error {
		dbsu := utils.GetDBSU(patroniDBSU)
		if config.IsStructuredOutput() {
			return handleAuxResult(opts.StatusResult(dbsu))
		}
		return opts.Status(dbsu)
	}),
}

var patroniStartCmd = &cobra.Command{
	Use:          "start",
	Aliases:      []string{"up"},
	Hidden:       true,
	SilenceUsage: true,
	Short:        "Start patroni service",
	Args:         cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runPatroniSvcAction("start", args)
	},
}

var patroniStopCmd = &cobra.Command{
	Use:          "stop",
	Aliases:      []string{"dn"},
	Hidden:       true,
	SilenceUsage: true,
	Short:        "Stop patroni service",
	Args:         cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runPatroniSvcAction("stop", args)
	},
}

var patroniSvcCmd = &cobra.Command{
	Use:         "service",
	Args:        commandGroupArgs,
	RunE:        showCommandHelp,
	Aliases:     []string{"svc"},
	Short:       "Manage the local patroni systemd service",
	Annotations: ancsAnn("pig patroni service", "query", "stable", "safe", true, "safe", "none", "root", 100),
}

var (
	patroniSvcStartCmd   = newServiceActionCommand(output.MODULE_PT, "pig patroni service", "patroni service", "start", []string{"up"}, "", runPatroniSystemctl)
	patroniSvcStopCmd    = newServiceActionCommand(output.MODULE_PT, "pig patroni service", "patroni service", "stop", []string{"dn"}, "", runPatroniSystemctl)
	patroniSvcRestartCmd = newServiceActionCommand(output.MODULE_PT, "pig patroni service", "patroni service", "restart", []string{"rs"}, "", runPatroniSystemctl)
	patroniSvcReloadCmd  = newServiceActionCommand(output.MODULE_PT, "pig patroni service", "patroni service", "reload", []string{"rl"}, "", runPatroniSystemctl)
	patroniSvcStatusCmd  = newServiceActionCommand(output.MODULE_PT, "pig patroni service", "patroni service", "status", []string{"st"}, "", runPatroniSystemctl)
)

func runPatroniSystemctl(action string) error { return patroniSystemctlExec(action) }

func runPatroniSvcAction(action string, args []string) error {
	return runLegacyStructured(output.MODULE_PT, "pig patroni service "+action, args, nil, func() error {
		return patroniSystemctlExec(action)
	})
}
