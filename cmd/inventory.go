package cmd

import (
	"context"
	"fmt"
	inventorycli "pig/cli/inventory"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	inv "pig/inventory"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

var (
	inventoryValidateStrict  bool
	inventoryValidateAnsible bool
	inventoryValidateTimeout time.Duration
	inventoryListDepth       int
	inventoryEditFrom        string
	inventoryCMDBDatabase    string
	inventoryCMDBInitYes     bool
	inventoryCMDBInitPlan    bool
	inventoryCMDBLoadYes     bool
	inventoryCMDBLoadPlan    bool
	inventoryCMDBLoadStrict  bool
	inventoryCMDBDumpForce   bool
	inventoryCMDBEnablePlan  bool
	inventoryCMDBDisablePlan bool
)

var inventoryCmd = &cobra.Command{
	Use:     "inventory",
	Aliases: []string{"inv"},
	Short:   "Inspect, edit, validate, and compare Pigsty Inventory files",
	Example: `  pig inv i              # identify the active source
  pig inv desc           # see declared instances on each node
  pig inv d PGSQL        # inspect PostgreSQL clusters
  pig inv de pg-meta     # describe a named cluster
  pig inv ls pg-meta     # list YAML paths and value types
  pig inv s pg-meta      # print raw YAML, including any passwords
  pig inv v              # validate the file
  pig inv df other.yml   # compare with another Inventory
  pig sty ck             # check deployment readiness on the controller`,
	Annotations: ancsAnn("pig inventory", "query", "stable", "safe", true, "safe", "none", "current", 100),
	GroupID:     "pigsty",
	Args:        cobra.NoArgs,
	RunE:        showCommandHelp,
}

// An omitted selector can name the entire inventory or the default database.
// Never give an explicitly blank argument that meaning.
func inventoryArgs(count cobra.PositionalArgs) cobra.PositionalArgs {
	return cobra.MatchAll(projectArgs(output.MODULE_INVENTORY, count, "home", "inventory", "database", "from"),
		func(cmd *cobra.Command, args []string) error {
			for _, arg := range args {
				if strings.TrimSpace(arg) == "" {
					return projectInputError(cmd, output.MODULE_INVENTORY, "empty inventory argument")
				}
			}
			if err := config.CheckProjectPaths(args...); err != nil {
				return projectInputError(cmd, output.MODULE_INVENTORY, err.Error())
			}
			return nil
		})
}

var inventoryInfoCmd = &cobra.Command{
	Use:     "info",
	Aliases: []string{"i"},
	Short:   "Show the active Inventory source, path and readability",
	Long: `Show how PIG selected the active Inventory, its type, path and readability.
This reports missing sources too. It never runs a dynamic Inventory.
Use pig inv desc for declared instances or pig inv validate for file checks.`,
	Example:     "  pig inv i\n  pig inv info -H /srv/pigsty -o json",
	Annotations: ancsAnn("pig inventory info", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Args:        inventoryArgs(cobra.NoArgs),
	RunE: func(_ *cobra.Command, _ []string) error {
		return handleAuxResult(inventoryInfoExec(config.PigstyInventorySource))
	},
}

func completeInventory(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	summary := cmd.Name() == "desc"
	if !summary && len(args) != 0 || !loadCompletionProject(cmd) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return inventorycli.Complete(config.PigstyInventorySource, summary, prefix), cobra.ShellCompDirectiveNoFileComp
}

var inventoryDescCmd = &cobra.Command{
	Use:               "desc [MODULE|CLUSTER]...",
	Aliases:           []string{"d", "de"},
	ValidArgsFunction: completeInventory,
	Short:             "Describe declared instances by node, module or cluster",
	Long: `Read a static Inventory without running Ansible or contacting hosts.
The node table always shows PGSQL, INFRA, ETCD and MINIO. Other modules
appear when declared. PostgreSQL primaries are orange and replicas green.

Pass modules and cluster names in any order. Uppercase module names
always select the module. Otherwise PIG looks for an exact cluster
name first, then tries the uppercase module name. For example, etcd
selects the cluster named etcd if present. ETCD lists all etcd clusters.

Named clusters show details such as databases, service names, buckets,
topics and mount settings. JUICEFS is an alias for JUICE.

Each cluster lists its instances first, then its settings.
Group settings override all.vars by key. Host overrides stay on each
instance. PIG omits undeclared defaults and hides sensitive values.

Supported modules
  ` + strings.Join(inventorycli.SummaryModuleNames(), ", ") + `

Redis uses node names in the table and expands declared ports in detail.
JSON and YAML omit variable values. Use pig sty check for deployment readiness.`,
	Example: `  pig inv desc
  pig inv d PGSQL
  pig inv de pg-meta pg-test ETCD
  pig inv d INFRA MINIO
  pig inv d infra etcd minio
  pig inventory desc kf-main redis-ms jfs -i candidate.yml`,
	Annotations: ancsAnn("pig inventory desc", "query", "stable", "safe", true, "safe", "none", "current", 500),
	Args: cobra.MatchAll(projectArgs(output.MODULE_INVENTORY, nil, "home", "inventory"),
		func(cmd *cobra.Command, args []string) error {
			for i, arg := range args {
				if !inv.ValidSummarySelector(arg) {
					return projectInputError(cmd, output.MODULE_INVENTORY, fmt.Sprintf("invalid argument %d, expected %s", i+1, cmd.UseLine()))
				}
			}
			return nil
		}),
	RunE: func(cmd *cobra.Command, args []string) error {
		return silentRuntimeError(cmd, handleAuxResult(inventorycli.Summary(config.PigstyConfig, args...)))
	},
}

var inventoryListCmd = &cobra.Command{
	ValidArgsFunction: completeInventory,
	Use:               "list [selector]",
	Aliases:           []string{"ls"},
	Short:             "List YAML paths and types without displaying values",
	Annotations:       ancsAnn("pig inventory list", "query", "stable", "safe", true, "safe", "none", "current", 500),
	Args:              inventoryArgs(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		var depth *int
		if cmd.Flags().Changed("depth") {
			value := inventoryListDepth
			depth = &value
		}
		return handleAuxResult(inventoryListExec(inventorycli.InventoryOptions{
			Path: config.PigstyConfig, Selector: firstArg(args), Depth: depth,
		}))
	},
}

var inventoryShowCmd = &cobra.Command{
	ValidArgsFunction: completeInventory,
	Use:               "show [selector]",
	Aliases:           []string{"s"},
	Short:             "Show verbatim Inventory YAML (may contain secrets)",
	Annotations:       ancsAnn("pig inventory show", "query", "stable", "safe", true, "low", "none", "current", 500),
	Args:              inventoryArgs(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		body, failure := inventoryShowExec(inventorycli.InventoryOptions{
			Path: config.PigstyConfig, Selector: firstArg(args),
		})
		if failure != nil {
			return handleAuxResult(failure)
		}
		if _, err := cmd.OutOrStdout().Write(body); err != nil {
			return handleAuxResult(output.Fail(output.CodeInventoryReadFailed, "failed to write inventory output"))
		}
		return nil
	},
}

const inventoryEditLong = `Edit the active static Inventory through a private, revision-checked fragment.

The committed file is replaced atomically and is owned by the user running Pig.
Group/other permissions are removed; stricter owner-only permissions are kept.`

var inventoryEditCmd = &cobra.Command{
	ValidArgsFunction: completeInventory,
	Use:               "edit [selector]",
	Aliases:           []string{"e"},
	Short:             "Edit Inventory or one selected YAML fragment",
	Annotations:       ancsAnn("pig inventory edit", "action", "volatile", "unsafe", false, "medium", "none", "current", 30000),
	Args:              inventoryArgs(cobra.MaximumNArgs(1)),
	Long:              inventoryEditLong,
	Example: `  pig inventory edit
  pig inv e vars
  pig inv e pg-meta
  pig inv e pg-meta.vars.pg_databases
  pig inv e 'pg-meta.hosts["10.10.10.10"]'`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(inventoryEditExec(inventorycli.EditOptions{
			Path: config.PigstyConfig, Selector: firstArg(args),
			From: inventoryEditFrom, FromSet: cmd.Flags().Changed("from"), Stdin: cmd.InOrStdin(),
		}))
	},
}

const inventoryValidateLong = `Validate one complete static Pigsty Inventory with deterministic native rules.

The validator analyzes declarations only; it does not resolve Ansible effective
variables. --ansible adds a bounded compatibility parse whose stdout is discarded.`

var inventoryValidateCmd = &cobra.Command{
	Use:         "validate [file]",
	Aliases:     []string{"v"},
	Short:       "Validate one complete static Pigsty Inventory",
	Annotations: ancsAnn("pig inventory validate", "query", "stable", "safe", true, "safe", "none", "current", 1000),
	Args:        inventoryArgs(cobra.MaximumNArgs(1)),
	Long:        inventoryValidateLong,
	Example: `  pig inventory validate
  pig inv v ./pigsty.yml
  pig inv v --ansible
  pig inv v --strict -o json`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if cmd.Flags().Changed("timeout") && !inventoryValidateAnsible {
			return handleAuxResult(output.Fail(output.CodeInventoryValidateInvalidArgs, "--timeout requires --ansible"))
		}
		if inventoryValidateTimeout <= 0 {
			return handleAuxResult(output.Fail(output.CodeInventoryValidateInvalidArgs, "--timeout must be positive"))
		}
		path := config.PigstyConfig
		if len(args) == 1 {
			path = args[0]
		}
		timeout := time.Duration(0)
		if inventoryValidateAnsible {
			timeout = inventoryValidateTimeout
		}
		return silentRuntimeError(cmd, handleAuxResult(inventoryValidateExec(inventorycli.ValidateOptions{
			Path: path, Strict: inventoryValidateStrict, Ansible: inventoryValidateAnsible,
			Timeout: timeout,
		})))
	},
}

var inventoryDiffCmd = &cobra.Command{
	Use:         "diff <other-file>",
	Aliases:     []string{"df"},
	Short:       "Compare declarations without emitting Inventory values",
	Example:     "  pig inv diff other.yml\n  pig inv df -i current.yml candidate.yml -o json",
	Annotations: ancsAnn("pig inventory diff", "query", "stable", "safe", true, "safe", "none", "current", 1000),
	Args:        inventoryArgs(cobra.ExactArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		return silentRuntimeError(cmd, handleAuxResult(inventoryDiffExec(inventorycli.DiffOptions{Path: config.PigstyConfig, OtherPath: args[0]})))
	},
}

func inventoryCMDBAnnotations(name, typ, volatility, parallel string, idempotent bool, risk, confirm string, cost int) map[string]string {
	return mergeAnn(ancsAnn(name, typ, volatility, parallel, idempotent, risk, confirm, "current", cost), map[string]string{"maturity": "experimental"})
}

var inventoryCMDBCmd = &cobra.Command{
	Use:         "cmdb",
	Aliases:     []string{"c"},
	Args:        commandGroupArgs,
	RunE:        showCommandHelp,
	Short:       "Exchange Inventory with Pigsty's existing PostgreSQL CMDB (experimental)",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb", "query", "volatile", "restricted", true, "low", "none", 100),
	Long: `Use the existing files/cmdb.sql schema and Inventory projections.

This command group is EXPERIMENTAL: interfaces and behavior may change.

Check is read-only. Init, load, and dump are the data primitives. Enable and
disable only guard and switch the [defaults] inventory directive between
inventory.sh and pigsty.yml. Init applies the cmdb.sql baseline directly, may
replace the existing pigsty and pglog schemas, and does not take a backup first.`,
}

var inventoryCMDBCheckCmd = &cobra.Command{
	Use:         "check [file]",
	Aliases:     []string{"ck"},
	Short:       "Verify CMDB projections and optional Inventory equivalence",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb check", "query", "stable", "restricted", true, "low", "none", 10000),
	Args:        inventoryArgs(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		options := inventoryCMDBOptions("")
		if len(args) == 1 {
			options.Path, options.ExplicitPath = args[0], true
		}
		return handleAuxResult(inventoryCMDBCheckExec(cmd.Context(), options))
	},
}

var inventoryCMDBInitCmd = &cobra.Command{
	Use:         "init",
	Short:       "Apply the version-matched Pigsty files/cmdb.sql",
	Annotations: mergeAnn(inventoryCMDBAnnotations("pig inventory cmdb init", "action", "volatile", "unsafe", false, "critical", "required", 30000), map[string]string{"plan": "reports replacement scope before confirmation"}),
	Args:        inventoryArgs(cobra.NoArgs),
	RunE: func(cmd *cobra.Command, _ []string) error {
		options := inventoryCMDBOptions("")
		options.Yes, options.Plan = inventoryCMDBInitYes, inventoryCMDBInitPlan
		return runInventoryCMDBConfirmed(cmd, options, inventoryCMDBInitExec,
			"This replaces the existing pigsty and pglog schemas.", "pig inventory cmdb init --yes")
	},
}

var inventoryCMDBLoadCmd = &cobra.Command{
	Use:         "load [file]",
	Short:       "Replace existing CMDB declaration rows from static Inventory",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb load", "action", "volatile", "unsafe", false, "high", "required", 30000),
	Args:        inventoryArgs(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		path := config.PigstyConfig
		explicit := false
		if len(args) == 1 {
			path, explicit = args[0], true
		}
		options := inventoryCMDBOptions(path)
		options.ExplicitPath = explicit
		options.Yes, options.Plan, options.Strict = inventoryCMDBLoadYes, inventoryCMDBLoadPlan, inventoryCMDBLoadStrict
		return runInventoryCMDBConfirmed(cmd, options, inventoryCMDBLoadExec,
			"This replaces all five Pigsty CMDB declaration tables.", "pig inventory cmdb load --yes")
	},
}

var inventoryCMDBDumpCmd = &cobra.Command{
	Use:         "dump [file]",
	Short:       "Generate canonical YAML from pigsty.raw_config",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb dump", "action", "volatile", "restricted", true, "medium", "none", 30000),
	Args:        inventoryArgs(cobra.MaximumNArgs(1)),
	RunE: func(cmd *cobra.Command, args []string) error {
		options := inventoryCMDBOptions(firstArg(args))
		options.Force = inventoryCMDBDumpForce
		return runInventoryCMDBDump(cmd, options)
	},
}

var inventoryCMDBEnableCmd = &cobra.Command{
	Use:         "enable",
	Short:       "Activate inventory.sh backed by pigsty.inventory",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb enable", "action", "volatile", "unsafe", true, "medium", "none", 10000),
	Args:        inventoryArgs(cobra.NoArgs),
	RunE: func(cmd *cobra.Command, _ []string) error {
		options := inventoryCMDBOptions("")
		options.Plan = inventoryCMDBEnablePlan
		return handleAuxResult(inventoryCMDBEnableExec(cmd.Context(), options))
	},
}

var inventoryCMDBDisableCmd = &cobra.Command{
	Use:         "disable",
	Short:       "Restore the ansible.cfg Inventory source to pigsty.yml",
	Annotations: inventoryCMDBAnnotations("pig inventory cmdb disable", "action", "volatile", "unsafe", true, "medium", "none", 10000),
	Args:        inventoryArgs(cobra.NoArgs),
	RunE: func(_ *cobra.Command, _ []string) error {
		options := inventoryCMDBOptions("")
		options.Plan = inventoryCMDBDisablePlan
		return handleAuxResult(inventoryCMDBDisableExec(options))
	},
}

func inventoryCMDBOptions(path string) inventorycli.InventoryCMDBOptions {
	return inventorycli.InventoryCMDBOptions{
		Home: config.PigstyHome, Database: inventoryCMDBDatabase, Path: path,
		OSCode: config.OSCode, OSArch: config.OSArch, Source: config.PigstyInventorySource,
	}
}

func runInventoryCMDBConfirmed(
	cmd *cobra.Command,
	options inventorycli.InventoryCMDBOptions,
	execute func(context.Context, inventorycli.InventoryCMDBOptions) *output.Result,
	warning, confirmationCommand string,
) error {
	result := execute(cmd.Context(), options)
	if result != nil && result.Code == output.CodeInventoryCMDBConfirmationRequired && !options.Yes && !options.Plan &&
		!config.IsStructuredOutput() && inventoryCMDBTextInputIsTerminal() {
		if !pinInventoryCMDBConfirmation(result, &options) {
			return handleAuxResult(result)
		}
		if err := highRiskTextConfirm(warning, confirmationCommand); err != nil {
			return err
		}
		options.Yes = true
		result = execute(cmd.Context(), options)
	}
	return handleAuxResult(result)
}

func pinInventoryCMDBConfirmation(result *output.Result, target *inventorycli.InventoryCMDBOptions) bool {
	if result == nil || target == nil {
		return false
	}
	data, ok := result.Data.(*inventorycli.InventoryCMDBData)
	if !ok || data == nil {
		return false
	}
	digest := data.ConfirmationDigest()
	if digest == "" {
		return false
	}
	target.ExpectedPlanDigest = digest
	return true
}

func runInventoryCMDBDump(cmd *cobra.Command, options inventorycli.InventoryCMDBOptions) error {
	body, result := inventoryCMDBDumpExec(cmd.Context(), options)
	if result == nil || !result.Success || body == nil {
		return handleAuxResult(result)
	}
	if _, err := cmd.OutOrStdout().Write(body); err != nil {
		return handleAuxResult(output.Fail(output.CodeInventoryCMDBOutputFailed, "CMDB dump stdout write failed"))
	}
	return nil
}

var inventoryCMDBTextInputIsTerminal = utils.StdinIsTerminal

func addCMDBDatabaseFlags(target *string, commands ...*cobra.Command) {
	for _, command := range commands {
		command.Flags().StringVarP(target, "database", "d", "", "target database name, URI, or libpq conninfo (default: METADB_URL, then service=meta)")
	}
}

func init() {
	inventoryListCmd.Flags().IntVar(&inventoryListDepth, "depth", 0, "limit traversal depth from the selected node (non-negative)")
	inventoryEditCmd.Flags().StringVar(&inventoryEditFrom, "from", "", "replace the selected fragment from a regular file or stdin (-)")
	inventoryValidateCmd.Flags().BoolVar(&inventoryValidateStrict, "strict", false, "treat warnings as validation failures")
	inventoryValidateCmd.Flags().BoolVar(&inventoryValidateAnsible, "ansible", false, "also parse with a bounded ansible-inventory adapter")
	inventoryValidateCmd.Flags().DurationVar(&inventoryValidateTimeout, "timeout", 10*time.Second, "timeout for --ansible compatibility validation")
	addCMDBDatabaseFlags(&inventoryCMDBDatabase, inventoryCMDBCheckCmd, inventoryCMDBInitCmd, inventoryCMDBLoadCmd, inventoryCMDBDumpCmd, inventoryCMDBEnableCmd)
	inventoryCMDBInitCmd.Flags().BoolVarP(&inventoryCMDBInitYes, "yes", "y", false, "confirm replacement of existing pigsty and pglog schemas")
	inventoryCMDBInitCmd.Flags().BoolVar(&inventoryCMDBInitPlan, "plan", false, "inspect and report the init plan without mutation")
	inventoryCMDBInitCmd.MarkFlagsMutuallyExclusive("plan", "yes")
	inventoryCMDBLoadCmd.Flags().BoolVarP(&inventoryCMDBLoadYes, "yes", "y", false, "confirm replacement of all CMDB declaration rows")
	inventoryCMDBLoadCmd.Flags().BoolVar(&inventoryCMDBLoadPlan, "plan", false, "validate and report the load plan without mutation")
	inventoryCMDBLoadCmd.Flags().BoolVar(&inventoryCMDBLoadStrict, "strict", false, "treat Inventory validation warnings as failures")
	inventoryCMDBLoadCmd.MarkFlagsMutuallyExclusive("plan", "yes")
	inventoryCMDBDumpCmd.Flags().BoolVarP(&inventoryCMDBDumpForce, "force", "f", false, "replace a differing regular destination")
	inventoryCMDBEnableCmd.Flags().BoolVar(&inventoryCMDBEnablePlan, "plan", false, "inspect the guarded source switch without writing files")
	inventoryCMDBDisableCmd.Flags().BoolVar(&inventoryCMDBDisablePlan, "plan", false, "inspect the guarded source switch without writing files")
	inventoryCMDBCmd.AddCommand(inventoryCMDBCheckCmd, inventoryCMDBInitCmd, inventoryCMDBLoadCmd, inventoryCMDBDumpCmd, inventoryCMDBEnableCmd, inventoryCMDBDisableCmd)
	inventoryCmd.AddCommand(inventoryInfoCmd, inventoryDescCmd, inventoryListCmd, inventoryShowCmd, inventoryEditCmd, inventoryValidateCmd, inventoryDiffCmd, inventoryCMDBCmd)

	// Keep the original paths callable without advertising them in either help tree.
	legacyCheck := newStyCheckCommand("pig inventory check")
	legacyCheck.Hidden = true
	inventoryCmd.AddCommand(legacyCheck, &cobra.Command{
		Use:         "status",
		Aliases:     []string{"st"},
		Hidden:      true,
		Short:       "Compatibility name for pig inventory info",
		Annotations: ancsAnn("pig inventory status", "query", "stable", "safe", true, "safe", "none", "current", 100),
		Args:        inventoryInfoCmd.Args,
		RunE:        inventoryInfoCmd.RunE,
	})
}

var (
	inventoryInfoExec        = inventorycli.InventoryStatus
	inventoryListExec        = inventorycli.ListInventory
	inventoryShowExec        = inventorycli.ShowInventory
	inventoryEditExec        = inventorycli.Edit
	inventoryDiffExec        = inventorycli.DiffInventory
	inventoryValidateExec    = inventorycli.ValidateInventory
	inventoryCMDBCheckExec   = inventorycli.InventoryCMDBCheck
	inventoryCMDBInitExec    = inventorycli.InventoryCMDBInit
	inventoryCMDBLoadExec    = inventorycli.InventoryCMDBLoad
	inventoryCMDBDumpExec    = inventorycli.InventoryCMDBDump
	inventoryCMDBEnableExec  = inventorycli.InventoryCMDBEnable
	inventoryCMDBDisableExec = inventorycli.InventoryCMDBDisable
)
