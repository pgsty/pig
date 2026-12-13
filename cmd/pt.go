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
	registerLogReader(patroniLogCmd, patroniLogCatCmd, patroniLogTailCmd, output.MODULE_PT, "pig pt log show", readPtLog)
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
	if patroniEmptyFlagProvided(cmd, "dcs-url", patroniDCSURL) || patroniEmptyFlagProvided(cmd, "dcs", patroniDCSURL) {
		return preRunParamError(output.MODULE_PT, cmd, "invalid --dcs-url", "--dcs-url must not be empty or whitespace-only")
	}
	// Only PIG flags before the native boundary participate in this check.
	if cmd == patroniCmd && len(args) > 0 && validateOutputFormat(outputFormat) != config.OUTPUT_TEXT {
		return preRunParamError(output.MODULE_PT, cmd, "native patronictl forwarding supports text output only",
			"use Patronictl's native output option after its command token")
	}
	return commandModulePreRun(cmd, args)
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

func resolvedPatroniOptions() (patroni.CommandOptions, error) {
	opts, err := patroniOptions().Resolved(utils.GetDBSU(patroniDBSU))
	if err != nil && config.IsStructuredOutput() {
		code := output.StatusCodeOf(err, output.CodePtConfigResolveFailed)
		return opts, handleAuxResult(output.Fail(code, "failed to resolve Patroni configuration").WithDetail(err.Error()))
	}
	return opts, err
}

func patroniLogOptions() (patroni.CommandOptions, error) {
	if patroniLogDir != "" {
		return patroniOptions(), nil
	}
	return resolvedPatroniOptions()
}

func readPtLog(mode logMode, _ string, lines int) error {
	opts, err := patroniLogOptions()
	if err != nil {
		return err
	}
	dbsu := utils.GetDBSU(patroniDBSU)
	switch mode {
	case logFollow:
		return opts.LogTail(patroniLogDir, dbsu, lines)
	case logJSONL:
		return opts.LogShowJSONL(patroniLogDir, dbsu, lines)
	default:
		return opts.LogCat(opts.LogDir(patroniLogDir, dbsu), dbsu, lines)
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
}

var patroniLogCatCmd = &cobra.Command{
	Use:         "show",
	Aliases:     []string{"cat", "c", "s"},
	Short:       "Output recent patroni logs",
	Annotations: ancsAnn("pig patroni log show", "query", "volatile", "safe", true, "safe", "none", "dbsu", 500),
	Args:        cobra.NoArgs,
}

var patroniLogTailCmd = &cobra.Command{
	Use:         "tail",
	Aliases:     []string{"t", "f", "follow"},
	Short:       "Tail patroni logs",
	Annotations: ancsAnn("pig patroni log tail", "query", "volatile", "safe", true, "safe", "none", "dbsu", 0),
	Args:        cobra.NoArgs,
}

var patroniLogGrepCmd = &cobra.Command{
	Use:         "grep <pattern>",
	Aliases:     []string{"g", "search"},
	Short:       "Search patroni log files",
	Annotations: ancsAnn("pig patroni log grep", "query", "volatile", "safe", true, "safe", "none", "dbsu", 5000),
	Args:        cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		lines := 0
		if cmd.Flags().Changed("lines") {
			lines, _ = cmd.Flags().GetInt("lines")
			if err := validateLogLines(lines); err != nil {
				return err
			}
		}
		if err := rejectStructuredLogGrep(cmd, output.MODULE_PT); err != nil {
			return err
		}
		opts, err := patroniLogOptions()
		if err != nil {
			return err
		}
		dbsu := utils.GetDBSU(patroniDBSU)
		return opts.LogGrep(opts.LogDir(patroniLogDir, dbsu), dbsu, args[0], lines)
	},
}

var patroniStatusCmd = &cobra.Command{
	Use:         "status",
	Aliases:     []string{"st"},
	Short:       "Show local Patroni and cluster status",
	Annotations: ancsAnn("pig patroni status", "query", "stable", "safe", true, "safe", "none", "dbsu", 3000),
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		opts, err := resolvedPatroniOptions()
		if err != nil {
			return err
		}
		dbsu := utils.GetDBSU(patroniDBSU)
		if config.IsStructuredOutput() {
			return handleAuxResult(opts.StatusResult(dbsu))
		}
		return opts.Status(dbsu)
	},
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
