package cmd

import (
	"fmt"
	"io"
	"os"
	"pig/cli/ext"
	grafanacli "pig/cli/grafana"
	inventorycli "pig/cli/inventory"
	stycli "pig/cli/sty"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/internal/utils"
	"strings"

	"github.com/spf13/cobra"
)

var (
	pigstyInitPath   string
	pigstyInitForce  bool
	pigstyInitMirror bool
	pigstyInitEULA   bool

	pigstyBootRegion  string
	pigstyBootPackage string
	pigstyBootKeep    bool
	pigstyBootMirror  bool

	pigstyConfName            string
	pigstyConfIP              string
	pigstyConfDomain          string
	pigstyConfVer             string
	pigstyConfRegion          string
	pigstyConfOutput          string
	pigstyConfSkip            bool
	pigstyConfProxy           bool
	pigstyConfNonInteractive  bool
	pigstyConfPort            string
	pigstyConfGenerate        bool
	pigstyConfMirror          bool
	pigstyConfForce           bool
	pigstyGrafanaEndpoint     string
	pigstyGrafanaUsername     string
	pigstyGrafanaPassword     string
	pigstyGrafanaPasswordFile string
	pigstyGrafanaDumpDir      string
	pigstyGrafanaAll          bool
	pigstyGrafanaYes          bool
	pigstyGrafanaDryRun       bool

	pigstyDeployProgress string
	pigstyDeployPlaybook string
	pigstyDeployPlan     bool
	pigstyDeployQuiet    int
	pigstyDeployVerbose  int
	pigstyDeployNoLog    bool
	pigstyDeployNoStatus bool

	pigstyDownloadDir string
	pigstyVersion     string
	pigstyGetMirror   bool
	pigstyListMirror  bool
)

var styCmd = &cobra.Command{
	Use:         "sty",
	Short:       "Manage Pigsty installation and controller services",
	Annotations: ancsAnn("pig sty", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Aliases:     []string{"s", "pigsty"},
	GroupID:     "pigsty",
	Args:        cobra.NoArgs,
	RunE:        showCommandHelp,
	Long: `Manage the local Pigsty installation, releases, configuration, deployment,
and controller-side Grafana dashboards.

  pig sty template [NAME] [--pg MAJOR] # compare templates and IP slots
  pig sty setup [CONF [IP...]]         # install, bootstrap and configure without deploying
  pig sty init                         # install Pigsty (~/pigsty by default)
  pig sty boot                         # install Ansible and prepare offline pkg
  pig sty conf                         # generate pigsty.yml through Inventory APIs
  pig sty check                        # check deployment readiness on the controller
  pig sty deploy [--plan]              # preview or run the installation playbook
  pig sty status                       # recheck deployed services (st, verify)
  pig sty list [version]               # list available Pigsty releases
  pig sty get [version]                # download a Pigsty source tarball
  pig sty grafana [info|list|boot|init|load|dump|clean|lang|style]
`,
	Example: `  Get Started: https://pigsty.io/docs/setup/install/
  pig sty template             # compare templates (optional)
  pig sty setup                # prepare the project and controller
  pig inv desc                 # review the declared hosts and roles
  pig sty check                # validate the inventory and controller
  pig sty deploy --plan        # preview the playbook and targets
  pig sty deploy               # start deployment
  pig sty status               # recheck services without redeploying

  For custom projects, run init, boot and conf separately in place of setup:
  pig sty init -H /srv/pigsty
  pig sty boot -H /srv/pigsty
  pig sty conf -H /srv/pigsty -g`,
}

func styConfigureVersionSummary() string {
	active := strings.Join(pgver.ActiveStrings(), "|")
	if pgver.IsBeta(pgver.BetaMajor) {
		return fmt.Sprintf("%s (beta: %d)", active, pgver.BetaMajor)
	}
	return active
}

var styConfigureLong = fmt.Sprintf(`Configure Pigsty through the native Inventory workflow.

Existing files require confirmation or --force, including -O destinations.
Write a candidate with -O candidate.yml to compare it before replacing a file.

MODE is equivalent to --conf MODE. Specify the mode either positionally or with
--conf, not both. Bare names search conf/ first, then ha/, fork/, app/, demo/,
and build/ in that order. Relative paths such as ha/full select that template
directly. The conf/ prefix and .yml suffix are optional.

PostgreSQL major versions: %s. Omit --pg to use the template's default.
Cluster and host pins in mixed inventories stay in place. PG 19 uses the
regular PGDG repository and keeps TimescaleDB and Citus settings.
Named templates reject unsupported majors. demo/kernel uses per-cluster majors
and rejects --pg. OpenHalo and Mimus require PG 19. The vibe, app/discourse,
app/insforge, app/keycloak and Babelfish templates support up to PG 18.

Use --skip without --ip to keep placeholder addresses. Both --skip and build/*
templates skip SSH and sudo probes on localhost and the admin address.
The --ip flag accepts up to %d comma-separated IPv4 addresses
and replaces 10.10.10.10 through 10.10.10.19 in order. --domain replaces the
exact i.pigsty placeholder.

See https://pigsty.io/docs/setup/install/#configure for details.
`, styConfigureVersionSummary(), stycli.MaxConfigureIPs)

const styConfigureExample = `
  pig sty conf                       # native Go configure path (default)
  pig sty configure                  # same as 'pig sty conf' (alias)
  pig sty conf -g                    # generate with random passwords (RECOMMENDED!)
  pig sty conf rich                  # use conf/rich.yml template (with more extensions)
  pig sty conf full                  # find conf/ha/full.yml (same as ha/full)
  pig sty conf slim                  # use conf/slim.yml template (minimal install)
  pig sty conf supabase              # use conf/supabase.yml template (self-hosting)
  pig sty conf rich --pg 19          # use PostgreSQL 19 with TimescaleDB
  pig sty conf -r china -s           # use china mirrors and placeholder primary IP
  pig sty conf -m -s                 # mirror mode without SSH/sudo probes
  pig sty conf -x                    # write proxy env from environment to config
  pig sty conf ha/trio --ip 10.0.0.10,10.0.0.11,10.0.0.12
  pig sty conf --domain infra.example.com
  pig sty conf full -g -O ha.yml     # full HA template with random passwords to ha.yml
`

func completeTemplate(cmd *cobra.Command, args []string, prefix string) ([]string, cobra.ShellCompDirective) {
	if len(args) != 0 || !loadCompletionProject(cmd) {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	pg, _ := cmd.Flags().GetString("pg")
	if cmd.Name() == "conf" && pg == "" {
		pg, _ = cmd.Flags().GetString("version")
	}
	return stycli.TemplateNames(config.PigstyHome, pg, prefix), cobra.ShellCompDirectiveNoFileComp
}

func newStyTemplateCommand() *cobra.Command {
	var major string
	cmd := &cobra.Command{
		Use:               "template [name]",
		ValidArgsFunction: completeTemplate,
		Short:             "Compare configuration templates, host counts and playbooks",
		Long:              "Read this project's conf/ without running Ansible. Before installation, show a short list of built-in examples. IP slots count consecutive host addresses accepted by setup. Use --pg to filter by PostgreSQL major.",
		Example:           "  pig sty template\n  pig sty template trio\n  pig sty template --pg 17 -H ./pigsty",
		Annotations:       ancsAnn("pig sty template", "query", "stable", "safe", true, "safe", "none", "current", 1000),
		Args:              projectArgs(output.MODULE_STY, cobra.MaximumNArgs(1), "home", "pg"),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && strings.TrimSpace(args[0]) == "" {
				return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.CodeStyConfigureInvalidArgs, "expected a template name")))
			}
			return silentRuntimeError(cmd, handleAuxResult(stycli.Templates(config.PigstyHome, firstArg(args), major)))
		},
	}
	cmd.Flags().StringVar(&major, "pg", "", "filter by PostgreSQL major")
	return cmd
}

var pigstySetupCmd = newPigstySetupCommand()

func newPigstySetupCommand() *cobra.Command {
	var opts stycli.SetupOptions
	var plan, yes bool
	cmd := &cobra.Command{
		Use:               "setup [CONF [IP...]]",
		ValidArgsFunction: completeTemplate,
		Short:             "Prepare and verify a Pigsty controller without deploying",
		Long: `Install or reuse one Pigsty project, bootstrap the controller and prepare
<Home>/pigsty.yml. The default template is meta. Supply up to ten IPv4
addresses after the template, separated by spaces or commas. Check the
template's IP slots with pig sty template NAME. Extra addresses are rejected.

Use -v for the Pigsty release and --pg for a new inventory's PostgreSQL major.

Setup rejects -i/--inventory and preserves existing inventories even with
--force. Review the hosts with pig inv desc. Complete drafts with pig inv
edit before deploying. Use sty init, boot and
conf separately for custom sources, offline packages or output files.`,
		Example: `  pig sty setup --plan
  pig sty setup
  pig sty setup rich --pg 17 -v 4.6.0
  pig sty setup trio 10.0.0.10 10.0.0.11 10.0.0.12
  pig sty setup -p /srv/pigsty -n -y -o json`,
		Annotations: ancsAnn("pig sty setup", "action", "volatile", "unsafe", true, "high", "required", "current", 90000),
		Args:        projectArgs(output.MODULE_STY, nil, "path", "home", "dir", "version", "pg", "domain", "port", "progress"),
		RunE: func(cmd *cobra.Command, args []string) error {
			return silentRuntimeError(cmd, runPigstySetup(cmd, args, opts, plan, yes))
		},
	}
	f := cmd.Flags()
	f.StringVarP(&opts.Init.TargetPath, "path", "p", "", "project Home (defaults to configured Home or ~/pigsty)")
	f.StringVarP(&opts.Init.DownloadDir, "dir", "d", "/tmp", "Pigsty source download directory")
	f.StringVarP(&opts.Init.Version, "version", "v", "", "Pigsty release or prefix (default latest for a new project)")
	f.BoolVarP(&opts.Init.Force, "force", "f", false, "refresh project source, preserving inventory, ansible.cfg and PKI")
	f.BoolVarP(&opts.Init.Mirror, "mirror", "m", false, "prefer pigsty.cc and use the china region")
	f.BoolVar(&opts.Init.AcceptEULA, "accept-eula", false, "accept the Pigsty Pro EULA separately")
	f.BoolVarP(&opts.Keep, "keep", "k", false, "keep existing system repositories")
	f.StringVarP(&opts.Conf.PGVersion, "pg", "V", "", "PostgreSQL major version (default from template)")
	f.StringVar(&opts.Conf.Domain, "domain", stycli.DefaultConfigureDomain, "replace the i.pigsty placeholder domain")
	f.BoolVarP(&opts.Conf.Generate, "generate", "g", true, "generate passwords in a new inventory")
	f.BoolVarP(&opts.Conf.NonInteractive, "non-interactive", "n", false, "disable prompts (execution requires --yes)")
	f.StringVar(&opts.Conf.SSHPort, "port", "", "SSH port for configuration preflight only")
	f.BoolVarP(&opts.Conf.UseProxy, "proxy", "x", false, "write proxy environment to a new inventory")
	f.BoolVarP(&opts.Conf.Skip, "skip", "s", false, "keep placeholder IPs in a draft and still prepare the controller")
	f.StringVar(&opts.Progress, "progress", "auto", "progress display: auto, tui or plain")
	f.BoolVar(&plan, "plan", false, "preview local steps without downloads or system changes")
	f.BoolVarP(&yes, "yes", "y", false, "confirm project and controller changes")
	return cmd
}

func runPigstySetup(cmd *cobra.Command, args []string, opts stycli.SetupOptions, plan, yes bool) error {
	if cmd.Flags().Changed("inventory") {
		return handleAuxResult(output.Fail(output.CodeStySetupInvalidArgs, "setup uses <Home>/pigsty.yml. Omit --inventory"))
	}
	if plan && yes {
		return handleAuxResult(output.Fail(output.CodeStySetupInvalidArgs, "--plan and --yes are mutually exclusive"))
	}
	if opts.Init.TargetPath == "" {
		opts.Init.TargetPath = config.PigstyHome
	}
	if cmd.Flags().Changed("home") || cmd.Flags().Changed("path") {
		opts.ExplicitHome = config.PigstyHome
	}
	for _, name := range []string{"pg", "domain", "generate", "port", "proxy", "skip"} {
		opts.ConfigureRequested = opts.ConfigureRequested || cmd.Flags().Changed(name)
	}
	opts.GenerateSet = cmd.Flags().Changed("generate")
	opts.Conf.NonInteractive = opts.Conf.NonInteractive || config.IsStructuredOutput() || os.Getenv("PIG_NON_INTERACTIVE") != "" || !utils.StdinIsTerminal()
	setup, failure := stycli.PrepareSetup(opts, args)
	if failure != nil {
		return handleAuxResult(failure)
	}
	if plan {
		return handlePlanOutput(setup.Plan())
	}
	if !yes && !opts.Conf.NonInteractive {
		warning, action := setup.Confirmation()
		if err := requireTextHighRiskConfirmation(false, warning, action); err != nil {
			// The prompt already reported cancellation. Keep exit 7 without
			// printing the non-interactive --yes diagnostic as well.
			return &utils.ExitCodeError{Code: output.ExitCode(output.CodeStySetupConfirmationRequired), Err: err, Silent: true}
		}
		yes = true
	}
	return handleAuxResult(setup.Execute(cmd.Context(), yes))
}

func newSetupBootWorker() *cobra.Command {
	var region string
	var keep bool
	cmd := &cobra.Command{
		Use: stycli.SetupBootWorkerCommand, Hidden: true, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return handleAuxResult(stycli.BootstrapSetupWorker(cmd.Context(), region, keep))
		},
	}
	cmd.Flags().StringVar(&region, "region", "", "bootstrap region")
	cmd.Flags().BoolVar(&keep, "keep", false, "preserve system repositories")
	return cmd
}

var pigstyInitCmd = &cobra.Command{
	Use:         "init [version]",
	Short:       "Install Pigsty",
	Annotations: ancsAnn("pig sty init", "action", "volatile", "unsafe", false, "medium", "recommended", "root", 30000),
	Aliases:     []string{"i"},
	Args:        releaseArgs,
	Long: `Install a Pigsty release into the target directory.

The version may be supplied positionally or with --version; the default is the
latest release. --home also selects the destination. If both --path and --home
are set they must agree. --force preserves pigsty.yml, ansible.cfg and PKI. Pigsty Pro
requires interactive EULA acceptance or --accept-eula.`,
	Example: `
  pig sty init                   # install to ~/pigsty with the latest version
  pig sty init -f                # refresh the source in an existing project
  pig sty init -m                # install from mirror source
  pig sty init -p /tmp/pigsty    # install to another location /tmp/pigsty
  pig sty init -v 4.7            # install the latest 4.7.x release
  pig sty init 4                 # get & install specific version v4 latest
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		path, home := pigstyInitPath, ""
		if cmd.Flags().Changed("home") {
			home = config.PigstyHome
			if !cmd.Flags().Changed("path") {
				path = ""
			}
		}
		target, err := stycli.InitTarget(path, home)
		if err != nil {
			return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.CodeStyInitInvalidArgs, err.Error())))
		}
		return runLegacyStructuredContract(output.MODULE_STY, "pig sty init", "pig.sty.init/v1", args, map[string]interface{}{
			"path":        target,
			"force":       pigstyInitForce,
			"mirror":      pigstyInitMirror,
			"accept_eula": pigstyInitEULA,
			"version":     pigstyVersion,
			"dir":         pigstyDownloadDir,
		}, func() []output.NextAction { return stycli.InitNextActions(target) }, func() error {
			return pigstyInitExec(stycli.InitOptions{
				TargetPath:  target,
				Force:       pigstyInitForce,
				Mirror:      pigstyInitMirror,
				AcceptEULA:  pigstyInitEULA,
				Version:     pigstyVersion,
				DownloadDir: pigstyDownloadDir,
				Args:        args,
			})
		})
	},
}

var pigstyInitExec = stycli.Init

var (
	pigstyBootNativeExec = stycli.BootstrapNative
	pigstyBootReexec     = stycli.ReexecBootstrapAsRoot
	pigstyBootEUID       = os.Geteuid
)

func handlePigstyBootResult(cmd *cobra.Command, result *output.Result) error {
	if result == nil || !result.Success || config.IsStructuredOutput() {
		return handleAuxResult(result)
	}
	data, ok := result.Data.(*stycli.BootData)
	if !ok || data == nil {
		return handleAuxResult(result)
	}
	text := data.Text()
	if text == "" {
		return nil
	}
	var writer io.Writer = os.Stdout
	if cmd != nil {
		writer = cmd.OutOrStdout()
	}
	_, err := fmt.Fprintln(writer, text)
	return err
}

// The sudo parent starts this worker with the invoking user's credentials.
// It uses no PIG configuration and returns just the SSH status to the parent.
var pigstyBootSSHWorkerCmd = &cobra.Command{
	Use:              stycli.BootstrapSSHWorkerCommand,
	Hidden:           true,
	Args:             cobra.NoArgs,
	PersistentPreRun: func(*cobra.Command, []string) {},
	RunE: func(cmd *cobra.Command, _ []string) error {
		status, err := stycli.RunBootstrapSSHWorker(cmd.Context())
		if err != nil {
			fmt.Fprintln(cmd.ErrOrStderr(), err)
			return &utils.ExitCodeError{Code: 1, Silent: true}
		}
		_, err = fmt.Fprintln(cmd.OutOrStdout(), status)
		return err
	},
}

// Resolve the caller's Home once. A sudo child may have a different HOME,
// environment and PIG config. Keep flags ahead of a trailing "--".
func bootstrapHomeArgs(args []string, home string) []string {
	if home == "" {
		return args
	}
	out := append([]string(nil), args...)
	if n := len(out); n > 0 && out[n-1] == "--" {
		out = out[:n-1]
	}
	return append(out, "--home="+home)
}

// A non-root caller with a project always forwards its absolute -H. If the
// caller had no project, do not adopt a different one from root's config.
func bootstrapProjectHome(home string, explicit bool) string {
	if uid := strings.TrimSpace(os.Getenv("SUDO_UID")); !explicit && uid != "" && uid != "0" {
		return ""
	}
	return home
}

var pigstyBootCmd = &cobra.Command{
	Use:         "boot",
	Short:       "Bootstrap Pigsty",
	Annotations: ancsAnn("pig sty boot", "action", "volatile", "unsafe", true, "medium", "none", "root", 60000),
	Aliases:     []string{"b", "bootstrap"},
	Args:        projectArgs(output.MODULE_STY, cobra.NoArgs, "home", "path", "region"),
	Long: `Prepare the local environment for Pigsty deployment.

On Debian 12 and 13, Bootstrap first performs a best-effort en_US.UTF-8 locale
check and repair so Ansible can initialize. Pig then verifies Ansible and its
Python dependencies. An explicitly selected, trusted automatic, or committed
offline repository is prepared even when Ansible is already usable. If Ansible
is unavailable or unusable, Pig also installs the required controller packages
from that local repository or the configured upstream repositories. When
repository changes are required, Pig backs up existing definitions unless -k
or --keep is specified.

After Ansible is ready, Pig checks key-based localhost SSH for the invoking
user. For repairs it reuses a usable key or generates an ECDSA P-384 key at
~/.ssh/id_ecdsa. When a project is selected, boot preserves it and skips implicit initialization.
Otherwise, if ~/pigsty is missing, Pig initializes it from an available
upstream source or local pigsty-v*.tgz archive. Online source downloads show a
transient progress bar.
Failures in these best-effort steps are reported as warnings and do not fail the
command.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		bootRegion := pigstyBootRegion
		if pigstyBootMirror {
			bootRegion = "china"
		}

		if err := config.CheckProjectPaths(config.PigstyHome); err != nil {
			return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.CodeStyInitInvalidArgs, err.Error())))
		}
		if pigstyBootEUID() != 0 {
			outcome := pigstyBootReexec(bootstrapHomeArgs(os.Args[1:], config.PigstyHome), os.Stderr)
			if len(outcome.Output) > 0 {
				if _, err := os.Stdout.Write(outcome.Output); err != nil {
					return err
				}
			}
			if outcome.Err != nil {
				if outcome.ResourceMissing {
					return handleAuxResult(output.Fail(output.CodeStyBootstrapResourceMissing, outcome.Err.Error()))
				}
				if outcome.Started {
					if config.IsStructuredOutput() && len(outcome.Output) == 0 {
						return handleAuxResult(output.Fail(output.CodeStyBootstrapFailed,
							"native bootstrap failed without producing structured output").WithDetail(outcome.Err.Error()))
					}
					return &utils.ExitCodeError{Code: outcome.ExitCode, Err: outcome.Err, Silent: true}
				}
				return handleAuxResult(output.Fail(output.CodeStyBootstrapPermissionDenied, "native bootstrap could not obtain root privileges").WithDetail(outcome.Err.Error()))
			}
			return nil
		}

		if err := ext.ReloadCatalog(); err != nil {
			return err
		}
		result := pigstyBootNativeExec(cmd.Context(), stycli.NativeBootstrapOptions{
			Region:      bootRegion,
			ProjectHome: bootstrapProjectHome(config.PigstyHome, cmd.Flags().Changed("home")),
			PackagePath: pigstyBootPackage,
			Keep:        pigstyBootKeep,
		})
		return handlePigstyBootResult(cmd, result)
	},
}

var pigstyConfCmd = &cobra.Command{
	Use:               "conf [mode]",
	ValidArgsFunction: completeTemplate,
	Short:             "Configure Pigsty",
	Annotations:       ancsAnn("pig sty conf", "action", "volatile", "unsafe", false, "medium", "recommended", "current", 10000),
	Aliases:           []string{"c", "configure"},
	Args:              projectArgs(output.MODULE_STY, cobra.MaximumNArgs(1), "home", "inventory", "ip", "pg", "version", "output-file", "conf", "port"),
	Long:              styConfigureLong,
	Example:           styConfigureExample,
	RunE: func(cmd *cobra.Command, args []string) error {
		if len(args) == 1 && strings.TrimSpace(args[0]) == "" {
			return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.CodeStyConfigureInvalidArgs, "expected a template name")))
		}
		command := "pig sty conf"
		confRegion := pigstyConfRegion
		if pigstyConfMirror {
			confRegion = "china"
		}
		confMode, err := resolveStyConfigureMode(pigstyConfName, args)
		if err != nil {
			return structuredParamError(
				output.MODULE_STY, command, "invalid configuration mode", err.Error(),
				args, styConfigureParams(confRegion, pigstyConfName),
			)
		}
		return silentRuntimeError(cmd, runPigstyConfigureNative(cmd, confRegion, confMode))
	},
}

var pigstyGrafanaCmd = &cobra.Command{
	Use:         "grafana",
	Aliases:     []string{"gf"},
	Short:       "Manage Grafana dashboards by local JSON path",
	Annotations: ancsAnn("pig sty grafana", "query", "volatile", "safe", true, "safe", "none", "current", 100),
	Args:        cobra.NoArgs,
	RunE:        showCommandHelp,
	Long: `Manage Grafana dashboards through the native HTTP API.

PATH may select the grafana root, one direct folder, or one dashboard JSON.
Without PATH, Pig resolves <PIGSTY_HOME>/files/grafana and never falls back to
the current directory.`,
}

var pigstyGrafanaListCmd = &cobra.Command{
	Use:         "list",
	Aliases:     []string{"ls"},
	Short:       "List all dashboards in the active Grafana organization",
	Annotations: ancsAnn("pig sty grafana list", "query", "volatile", "safe", true, "safe", "none", "current", 10000),
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return handleAuxResult(pigstyGrafanaListExec(styGrafanaCommandOptions(cmd, nil)))
	},
}

var pigstyGrafanaInfoCmd = &cobra.Command{
	Use:         "info",
	Aliases:     []string{"i"},
	Short:       "Check Grafana health, authentication, and basic information",
	Annotations: ancsAnn("pig sty grafana info", "query", "volatile", "safe", true, "safe", "none", "current", 10000),
	Args:        cobra.NoArgs,
	Long: `Check the public Grafana health endpoint before authentication.

Without a configured password, info returns a successful health-only result.
With credentials, it also reports the active organization, dashboard/folder
counts, and organization/current-user preferences.`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return handleAuxResult(pigstyGrafanaInfoExec(styGrafanaCommandOptions(cmd, nil)))
	},
}

var pigstyGrafanaBootCmd = &cobra.Command{
	Use:         "boot",
	Short:       "Bootstrap Grafana around the existing pigsty dashboard",
	Annotations: ancsAnn("pig sty grafana boot", "action", "volatile", "restricted", true, "medium", "recommended", "current", 30000),
	Args:        cobra.NoArgs,
	Long: `Verify dashboard UID pigsty, rename the current organization to Pigsty,
star that dashboard, and set it as the organization/current-user home.

Boot does not load local JSON and does not change language, theme, timezone, or
other preferences.`,
	RunE: func(cmd *cobra.Command, _ []string) error {
		return handleAuxResult(pigstyGrafanaBootExec(styGrafanaCommandOptions(cmd, nil)))
	},
}

var pigstyGrafanaLoadCmd = &cobra.Command{
	Use:         "load [path]",
	Short:       "Load dashboards selected by a local path",
	Annotations: ancsAnn("pig sty grafana load", "action", "volatile", "restricted", true, "medium", "recommended", "current", 30000),
	Args:        cobra.MaximumNArgs(1),
	Long: `Validate and load one dashboard JSON, one direct folder, or the complete
dashboard corpus. Load only upserts folders and dashboards: it never bootstraps
the organization, changes preferences, or prunes live resources.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(pigstyGrafanaLoadExec(styGrafanaCommandOptions(cmd, args)))
	},
}

var pigstyGrafanaInitCmd = &cobra.Command{
	Use:         "init [path]",
	Short:       "Load the complete dashboard corpus, then bootstrap Grafana",
	Annotations: ancsAnn("pig sty grafana init", "action", "volatile", "restricted", true, "medium", "recommended", "current", 30000),
	Args:        cobra.MaximumNArgs(1),
	Long: `Validate and load a complete grafana root, then bootstrap the instance.

Init is exactly load followed by boot. It refuses folder and single-dashboard
paths; use load for those. Boot is skipped unless every load operation succeeds.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(pigstyGrafanaInitExec(styGrafanaCommandOptions(cmd, args)))
	},
}

var pigstyGrafanaDumpCmd = &cobra.Command{
	Use:         "dump [path]",
	Short:       "Export remote dashboards into a local path",
	Annotations: ancsAnn("pig sty grafana dump", "action", "volatile", "restricted", false, "low", "none", "current", 30000),
	Args:        cobra.MaximumNArgs(1),
	Long: `Export one dashboard, one Grafana folder, or the complete instance.

Dump writes canonical compact JSON atomically and never deletes local files.
Use -d/--dir to select an arbitrary full-corpus output directory instead of
<PIGSTY_HOME>/files/grafana. --dir and PATH are mutually exclusive. Remote
folderUid values map directly to first-level local directories.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(pigstyGrafanaDumpExec(styGrafanaCommandOptions(cmd, args)))
	},
}

var pigstyGrafanaCleanCmd = &cobra.Command{
	Use:         "clean [path]",
	Short:       "Delete dashboards selected by a local path",
	Annotations: ancsAnn("pig sty grafana clean", "action", "volatile", "unsafe", true, "high", "required", "current", 30000),
	Args:        cobra.MaximumNArgs(1),
	Long: `Delete only dashboard UIDs declared by the selected local path.

Folders are removed only after they are verified empty. --all is mutually
exclusive with PATH and is the only mode that removes every live dashboard and
folder. Clean prints a plan and requires interactive confirmation or --yes.`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runPigstyGrafanaClean(styGrafanaCommandOptions(cmd, args))
	},
}

var pigstyGrafanaLangCmd = &cobra.Command{
	Use:         "lang <language-code>",
	Short:       "Set the Grafana organization and current-user language",
	Annotations: ancsAnn("pig sty grafana lang", "action", "volatile", "restricted", true, "low", "none", "current", 10000),
	Args:        cobra.ExactArgs(1),
	Example: `  pig sty gf lang en
  pig sty gf lang zh-cn
  pig sty gf lang zh-Hant`,
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(pigstyGrafanaLangExec(styGrafanaCommandOptions(cmd, nil), args[0]))
	},
}

var pigstyGrafanaStyleCmd = &cobra.Command{
	Use:         "style <dark|light|auto>",
	Short:       "Set the Grafana organization and current-user visual style",
	Annotations: ancsAnn("pig sty grafana style", "action", "volatile", "restricted", true, "low", "none", "current", 10000),
	Args:        cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return handleAuxResult(pigstyGrafanaStyleExec(styGrafanaCommandOptions(cmd, nil), args[0]))
	},
}

func styGrafanaOptions(args []string) grafanacli.GrafanaOptions {
	return grafanacli.GrafanaOptions{
		Home: config.PigstyHome, Inventory: config.PigstyConfig, Path: firstArg(args), DumpDir: pigstyGrafanaDumpDir,
		Endpoint: pigstyGrafanaEndpoint, Username: pigstyGrafanaUsername,
		Password: pigstyGrafanaPassword, PasswordFile: pigstyGrafanaPasswordFile, All: pigstyGrafanaAll,
		Yes: pigstyGrafanaYes, DryRun: pigstyGrafanaDryRun,
	}
}

func styGrafanaCommandOptions(cmd *cobra.Command, args []string) grafanacli.GrafanaOptions {
	options := styGrafanaOptions(args)
	if cmd != nil {
		options.Context = cmd.Context()
	}
	return options
}

func runPigstyGrafanaClean(options grafanacli.GrafanaOptions) error {
	result := pigstyGrafanaCleanExec(options)
	if result == nil || result.Code != output.CodeStyGrafanaConfirmationRequired || config.IsStructuredOutput() {
		return handleAuxResult(result)
	}
	if err := output.Print(output.OK("Grafana deletion plan", result.Data)); err != nil {
		return err
	}
	warning := "This will delete only Grafana dashboard UIDs declared by the selected local path."
	action := "the displayed Grafana clean plan"
	if options.All {
		warning = "This will delete every Grafana dashboard and folder in the selected organization."
		action = "the displayed all-instance Grafana clean plan"
	}
	if err := highRiskTextConfirm(warning, action); err != nil {
		return err
	}
	if data, ok := result.Data.(*grafanacli.GrafanaActionData); ok {
		options.PlanDigest = data.PlanDigest
	}
	options.Yes = true
	return handleAuxResult(pigstyGrafanaCleanExec(options))
}

func resolveStyConfigureMode(flagMode string, args []string) (string, error) {
	mode := strings.TrimSpace(flagMode)
	if len(args) > 1 {
		return "", fmt.Errorf("accepts at most one configuration mode")
	}
	if len(args) == 1 {
		if mode != "" {
			return "", fmt.Errorf("specify the configuration mode either positionally or with --conf, not both")
		}
		mode = strings.TrimSpace(args[0])
	}
	return mode, nil
}

func styConfigureParams(region, mode string) map[string]interface{} {
	return map[string]interface{}{
		"conf":            mode,
		"ip":              pigstyConfIP,
		"domain":          pigstyConfDomain,
		"version":         pigstyConfVer,
		"region":          region,
		"mirror":          pigstyConfMirror,
		"output_file":     pigstyConfOutput,
		"skip":            pigstyConfSkip,
		"proxy":           pigstyConfProxy,
		"non_interactive": pigstyConfNonInteractive,
		"port":            pigstyConfPort,
		"generate":        pigstyConfGenerate,
	}
}

func runPigstyConfigureNative(cmd *cobra.Command, region, mode string) error {
	opts := stycli.ConfigureOptions{
		PigstyHome:       config.PigstyHome,
		Mode:             mode,
		PrimaryIP:        pigstyConfIP,
		Domain:           pigstyConfDomain,
		PGVersion:        pigstyConfVer,
		Region:           region,
		SSHPort:          pigstyConfPort,
		OutputFile:       pigstyConfOutput,
		Skip:             pigstyConfSkip,
		UseProxy:         pigstyConfProxy,
		NonInteractive:   pigstyConfNonInteractive || utils.IsNonInteractive() || !utils.StdinIsTerminal(),
		Force:            pigstyConfForce,
		ExplicitHome:     cmd.Flags().Changed("home"),
		ConfirmOverwrite: highRiskTextConfirm,
		Generate:         pigstyConfGenerate,
	}
	result := stycli.ConfigureNative(opts)
	if result.Code == output.CodeStyConfConfirmationRequired && !opts.NonInteractive {
		// The interactive prompt already reported cancellation.
		return &utils.ExitCodeError{Code: result.ExitCode(), Silent: true}
	}
	return handleAuxResult(result)
}

// Preserve Cobra's completion metadata, but diagnose conflicts before
// bootstrap or configure initialize OS tools.
func excludeStyFlags(cmd *cobra.Command, first, second string) {
	cmd.MarkFlagsMutuallyExclusive(first, second)
	cmd.Args = cobra.MatchAll(cmd.Args, func(cmd *cobra.Command, _ []string) error {
		if cmd.Flags().Changed(first) && cmd.Flags().Changed(second) {
			return projectInputError(cmd, output.MODULE_STY, "choose either --"+first+" or --"+second)
		}
		return nil
	})
}

func addStyConfigureFlags(cmd *cobra.Command) {
	if cmd == nil {
		return
	}
	cmd.Flags().StringVarP(&pigstyConfName, "conf", "c", "", "config template mode (same as positional mode)")
	cmd.Flags().StringVar(&pigstyConfIP, "ip", "", fmt.Sprintf("up to %d comma-separated IPv4 addresses", stycli.MaxConfigureIPs))
	cmd.Flags().StringVar(&pigstyConfDomain, "domain", stycli.DefaultConfigureDomain, "replace the i.pigsty placeholder domain")
	cmd.Flags().StringVar(&pigstyConfVer, "pg", "", "PostgreSQL major version")
	cmd.Flags().StringVarP(&pigstyConfVer, "version", "v", "", "same as --pg")
	cmd.Flags().BoolVarP(&pigstyConfForce, "force", "f", false, "replace an existing output file without prompting")
	cmd.Flags().StringVarP(&pigstyConfRegion, "region", "r", "", "upstream repo region")
	cmd.Flags().BoolVarP(&pigstyConfMirror, "mirror", "m", false, "same as --region china")
	cmd.Flags().StringVarP(&pigstyConfOutput, "output-file", "O", "", "output config file path")
	cmd.Flags().BoolVarP(&pigstyConfSkip, "skip", "s", false, "use placeholder IPs and skip SSH/sudo preflight")
	cmd.Flags().BoolVarP(&pigstyConfProxy, "proxy", "x", false, "write proxy env from environment")
	cmd.Flags().BoolVarP(&pigstyConfNonInteractive, "non-interactive", "n", false, "non-interactive mode")
	cmd.Flags().StringVarP(&pigstyConfPort, "port", "p", "", "SSH port (only used if set)")
	cmd.Flags().BoolVarP(&pigstyConfGenerate, "generate", "g", false, "generate random passwords")
}

// Release selectors may be omitted, but an empty interpolation must not
// download the latest release or fall back to the current directory.
func releaseArgs(cmd *cobra.Command, args []string) error {
	if err := projectArgs(output.MODULE_STY, cobra.MaximumNArgs(1), "home", "path", "dir", "version")(cmd, args); err != nil {
		return err
	}
	if len(args) == 1 && strings.TrimSpace(args[0]) == "" {
		return projectInputError(cmd, output.MODULE_STY, "expected a version")
	}
	if err := config.CheckProjectPaths(args...); err != nil {
		return projectInputError(cmd, output.MODULE_STY, err.Error())
	}
	return nil
}

var pigstyListcmd = &cobra.Command{
	Use:   "list [version]",
	Short: "List available Pigsty releases",
	Long: `List available Pigsty releases. Use a version prefix or all.
JSON and YAML include data.result.source and data.result.releases.`,
	Annotations: ancsAnn("pig sty list", "query", "volatile", "safe", true, "safe", "none", "current", 5000),
	Aliases:     []string{"l", "ls"},
	Args:        releaseArgs,
	Example: `
  pig sty list           # list available versions
  pig sty list 3.0.0     # list available versions since 3.0.0
  pig sty list v2        # list available versions since v2
  pig sty list all       # list all available versions
	`,
	RunE: func(_ *cobra.Command, args []string) error {
		var report stycli.ReleaseReport
		return runLegacyStructuredContractWithPolicy(output.MODULE_STY, "pig sty list", "", args, map[string]interface{}{
			"mirror": pigstyListMirror,
		}, nil, legacyStructuredPolicy{Result: &report}, func() error {
			return pigstyListExec(stycli.ListOptions{Report: &report, Mirror: pigstyListMirror, Args: args})
		})
	},
}

var pigstyGetcmd = &cobra.Command{
	Use:   "get [version]",
	Short: "Download a Pigsty release",
	Long: `Download a Pigsty archive without extracting it. Omit the version for latest.
JSON and YAML report the selected release in data.result.releases and the
local archive in data.result.path.`,
	Annotations: ancsAnn("pig sty get", "action", "volatile", "restricted", true, "low", "none", "current", 30000),
	Aliases:     []string{"g", "download"},
	Args:        releaseArgs,
	RunE: func(_ *cobra.Command, args []string) error {
		var report stycli.ReleaseReport
		return runLegacyStructuredContractWithPolicy(output.MODULE_STY, "pig sty get", "", args, map[string]interface{}{
			"version": pigstyVersion,
			"dir":     pigstyDownloadDir,
			"mirror":  pigstyGetMirror,
		}, nil, legacyStructuredPolicy{Result: &report}, func() error {
			return pigstyGetExec(stycli.DownloadOptions{
				Report:  &report,
				Version: pigstyVersion, DownloadDir: pigstyDownloadDir, Mirror: pigstyGetMirror, Args: args,
			})
		})
	},
}

var (
	pigstyGetExec          = stycli.Download
	pigstyListExec         = stycli.ListVersionsWithOptions
	pigstyGrafanaInfoExec  = grafanacli.GrafanaInfo
	pigstyGrafanaListExec  = grafanacli.GrafanaList
	pigstyGrafanaBootExec  = grafanacli.GrafanaBoot
	pigstyGrafanaLoadExec  = grafanacli.GrafanaLoad
	pigstyGrafanaInitExec  = grafanacli.GrafanaInit
	pigstyGrafanaDumpExec  = grafanacli.GrafanaDump
	pigstyGrafanaCleanExec = grafanacli.GrafanaClean
	pigstyGrafanaLangExec  = grafanacli.GrafanaLang
	pigstyGrafanaStyleExec = grafanacli.GrafanaStyle
	pigstyCheckExec        = inventorycli.Check
	pigstyDeployExec       = stycli.Deploy
)

const styCheckLong = `Check deployment readiness before running a Pigsty playbook.
Use pig inv validate for the file alone and pig sty status for deployed services.

By default, validate the static Inventory, check the Pigsty project layout
and inspect required local tools. Add --profile ansible to parse with Ansible.
Only --profile network and --profile ssh contact targets. Draft inventories
require review and skip remote probes. SSH runs "true" on each target.
With --sudo it also runs "sudo -n true".

External command allowlist:
  ansible-playbook --version
  ssh -V
  ansible-inventory -i <private-candidate> --list   (--profile ansible)
  ssh <fixed noninteractive options> <target> true (--profile ssh)
  ssh <fixed noninteractive options> <target> sudo -n true (--sudo)

Remote probes may affect authentication logs, alerts and lockout counters.
Each probe has its own timeout.`

var pigstyCheckCmd = newStyCheckCommand("pig sty check")

// Bind each spelling to its own flags so a profile never leaks between commands.
func newStyCheckCommand(path string) *cobra.Command {
	var opts inventorycli.CheckOptions
	cmd := &cobra.Command{
		Use:         "check",
		Aliases:     []string{"ck"},
		Short:       "Check deployment readiness locally, optionally including target hosts",
		Annotations: ancsAnn(path, "query", "volatile", "safe", true, "low", "none", "current", 10000),
		Args:        projectArgs(output.MODULE_STY, cobra.NoArgs, "home", "inventory"),
		Long:        styCheckLong,
		Example: `  pig sty check
  pig sty ck --profile ansible
  pig sty ck --profile network
  pig sty ck --profile ssh --user admin
  pig sty ck --profile ssh --sudo`,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.Path, opts.Home = config.PigstyConfig, config.PigstyHome
			return silentRuntimeError(cmd, handleAuxResult(pigstyCheckExec(opts)))
		},
	}
	cmd.Flags().StringSliceVarP(&opts.Profiles, "profile", "p", nil, "additional checks: ansible, network, or ssh")
	cmd.Flags().BoolVar(&opts.Sudo, "sudo", false, "with --profile ssh, also run sudo -n true")
	cmd.Flags().IntVar(&opts.Port, "port", 22, "target port for --profile network or ssh")
	cmd.Flags().StringVar(&opts.User, "user", "", "login user for --profile ssh (default: controller user)")
	return cmd
}

var pigstyStatusCmd = &cobra.Command{
	Use:     "status",
	Aliases: []string{"st", "verify"},
	Short:   "Check declared Pigsty services from the controller",
	Long: `Probe declared IPv4 hosts from one static inventory. PostgreSQL and
PgBouncer answer a protocol handshake. Patroni, Grafana, VictoriaMetrics, Vault
and MinIO/Silo answer health requests. etcd is checked for TCP reachability only.

No SSH, SQL, credentials or playbook execution. This does not verify backups,
application logins or replication lag. Allow 3s per check and 30s overall.
Use -o json to see individual checks, including disabled services.
Lab inventories using sample addresses or credentials work without extra flags.
For deployment readiness, run pig sty check before the playbook.`,
	Example:     "  pig sty status\n  pig sty status -H /srv/pigsty -i candidate.yml -o json",
	Args:        projectArgs(output.MODULE_STY, cobra.NoArgs, "home", "inventory"),
	Annotations: ancsAnn("pig sty status", "query", "stable", "safe", true, "low", "none", "current", 30000),
	RunE: func(cmd *cobra.Command, _ []string) error {
		return silentRuntimeError(cmd, handleAuxResult(stycli.Verify(cmd.Context(), config.PigstyHome, config.PigstyConfig)))
	},
}

var pigstyDeployCmd = &cobra.Command{
	Use:   "deploy",
	Short: "Deploy Pigsty immediately with Ansible",
	Annotations: mergeAnn(
		ancsAnn("pig sty deploy", "action", "volatile", "unsafe", false, "high", "none", "root", 600000),
		map[string]string{"consent": "invocation"},
	),
	Aliases: []string{"d", "de"},
	Args:    projectArgs(output.MODULE_STY, cobra.NoArgs, "home", "inventory", "playbook"),
	Long: `Preview or run a Pigsty installation playbook.

--plan reads local files only. Explicitly select --playbook slim.yml for a
minimal installation or --playbook infra.yml for monitoring only.

The default is deploy.yml in the selected project.
For backward compatibility, if deploy.yml doesn't exist but install.yml does,
it will use install.yml instead.

Invocation is explicit consent: deploy starts immediately without a Pig prompt
or --yes gate. This operation changes the target system; use Ctrl+C to interrupt
execution if the command was invoked by mistake.

Auto shows a live board on a terminal and plain events in pipelines.
During package downloads the live board can run read-only Ansible du samples.
After a successful recap, check services on observed hosts from the controller.
Use --no-status to skip. The deploy exit code describes playbook execution.
Use pig sty status for a separate health gate.

  -qqq     Report playbook errors and failed or unknown service checks
  -qq      Print the final recap and service totals
  -q       Show milestones and task totals without host rows
  default  Update one row per host in the current task
  -v       Add recent host events and individual loop results
  -vv      Show native output below the host table or on stderr in plain mode
  -vvv     Stream Ansible output directly, including module diagnostics
  -vvvv    Stream Ansible output with connection debugging

Each v also increases Ansible verbosity. In text mode -vvv and -vvvv
imply --progress=raw, which supports interactive plays and skips checks.

Native output and the private log in ~/.pig/logs/deploy/ may contain secrets.
Use --no-log to disable recording. JSON and YAML return one result without
a transcript. See data.services for the separate health result.
`,
	Example: `  pig sty deploy --plan
  pig sty deploy --playbook slim.yml
  pig sty deploy
  pig sty deploy -v
  pig sty deploy -qq
  pig sty deploy --progress=plain
  pig sty deploy --progress=raw`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if !stycli.ValidDeployPlaybook(pigstyDeployPlaybook) {
			return silentRuntimeError(cmd, handleAuxResult(output.Fail(output.CodeStyDeployInvalidArgs, "choose --playbook deploy.yml, slim.yml or infra.yml")))
		}
		if !stycli.ValidDeployProgress(pigstyDeployProgress) {
			return structuredParamError(output.MODULE_STY, "pig sty deploy", "invalid progress mode",
				"--progress must be auto, tui, plain, or raw", nil, nil)
		}
		if pigstyDeployVerbose < 0 || pigstyDeployVerbose > 4 || pigstyDeployQuiet < 0 || pigstyDeployQuiet > 3 ||
			pigstyDeployQuiet > 0 && (pigstyDeployVerbose > 0 || pigstyDeployProgress == "raw") {
			return structuredParamError(output.MODULE_STY, "pig sty deploy", "invalid verbosity",
				"use up to three -q or four -v flags, without mixing them or combining -q with raw", nil, nil)
		}
		opts := stycli.DeployOptions{
			ExplicitHome: cmd.Flags().Changed("home"), ExplicitInventory: cmd.Flags().Changed("inventory"),
			Playbook:     pigstyDeployPlaybook,
			PigstyHome:   config.PigstyHome,
			PigstyConfig: config.PigstyConfig,
			Progress:     pigstyDeployProgress,
			Structured:   config.IsStructuredOutput(),
			Verbosity:    pigstyDeployVerbose - pigstyDeployQuiet,
			NoLog:        pigstyDeployNoLog,
			NoStatus:     pigstyDeployNoStatus,
		}
		if pigstyDeployPlan {
			plan, failure := opts.Plan()
			if failure != nil {
				return silentRuntimeError(cmd, handleAuxResult(failure))
			}
			return handlePlanOutput(plan)
		}
		if opts.Structured {
			opts.Report = &stycli.DeployReport{}
		}
		err := pigstyDeployExec(opts)
		if opts.Structured {
			return silentRuntimeError(cmd, handleAuxResult(opts.Result(err)))
		}
		code := output.StatusCodeOf(err, 0)
		if !opts.RawOutput() && (code == output.CodeStyDeployFailed || code == output.CodeStyDeployNoHosts) {
			return silentRuntimeError(cmd, err) // the board already printed the run outcome
		}
		return runtimeCommandError(cmd, err)
	},
}

func init() {
	pigstyDeployCmd.Flags().BoolVar(&pigstyDeployNoStatus, "no-status", false, "skip the separate service checks after deployment")
	pigstyDeployCmd.Flags().BoolVar(&pigstyDeployPlan, "plan", false, "preview local inputs and declared scope without running Ansible")
	pigstyDeployCmd.Flags().StringVar(&pigstyDeployPlaybook, "playbook", "", "select deploy.yml, slim.yml or infra.yml")
	pigstyDeployCmd.Flags().StringVar(&pigstyDeployProgress, "progress", "auto", "progress display: auto, tui, plain, raw")
	pigstyDeployCmd.Flags().CountVarP(&pigstyDeployQuiet, "quiet", "q", "reduce output: milestones, recap, errors only")
	pigstyDeployCmd.Flags().CountVarP(&pigstyDeployVerbose, "verbose", "v", "increase detail: events, native tail, full output, connection debugging")
	pigstyDeployCmd.Flags().BoolVar(&pigstyDeployNoLog, "no-log", false, "do not save the private Ansible transcript")
	pigstyInitCmd.Flags().StringVarP(&pigstyInitPath, "path", "p", "~/pigsty", "target directory")
	pigstyInitCmd.Flags().BoolVarP(&pigstyInitForce, "force", "f", false, "overwrite existing pigsty (false by default)")
	pigstyInitCmd.Flags().BoolVarP(&pigstyInitMirror, "mirror", "m", false, "prefer mirror (pigsty.cc) as primary source")
	pigstyInitCmd.Flags().BoolVar(&pigstyInitEULA, "accept-eula", false, "accept the Pigsty Pro EULA non-interactively")
	pigstyInitCmd.Flags().StringVarP(&pigstyVersion, "version", "v", "", "pigsty version string")
	pigstyInitCmd.Flags().StringVarP(&pigstyDownloadDir, "dir", "d", "/tmp", "pigsty download directory")

	pigstyBootCmd.Flags().StringVarP(&pigstyBootRegion, "region", "r", "", "default,china,europe,...")
	pigstyBootCmd.Flags().BoolVarP(&pigstyBootMirror, "mirror", "m", false, "same as --region china")
	pigstyBootCmd.Flags().StringVarP(&pigstyBootPackage, "path", "p", "", "offline package file or HTTP(S) URL")
	pigstyBootCmd.Flags().BoolVarP(&pigstyBootKeep, "keep", "k", false, "preserve existing repositories instead of replacing them")
	excludeStyFlags(pigstyBootCmd, "mirror", "region")

	addStyConfigureFlags(pigstyConfCmd)
	excludeStyFlags(pigstyConfCmd, "mirror", "region")
	excludeStyFlags(pigstyConfCmd, "skip", "ip")
	excludeStyFlags(pigstyConfCmd, "pg", "version")
	pigstyGrafanaCmd.PersistentFlags().StringVar(&pigstyGrafanaEndpoint, "endpoint", "", "Grafana origin and optional path prefix (default http://i.pigsty/ui)")
	pigstyGrafanaCmd.PersistentFlags().StringVar(&pigstyGrafanaUsername, "username", "", "Grafana API username")
	pigstyGrafanaCmd.PersistentFlags().StringVar(&pigstyGrafanaPassword, "password", "", "Grafana API password (insecure: visible in process arguments and shell history)")
	pigstyGrafanaCmd.PersistentFlags().StringVar(&pigstyGrafanaPasswordFile, "password-file", "", "owner-only file containing the Grafana API password")
	pigstyGrafanaCmd.MarkFlagsMutuallyExclusive("password", "password-file")
	pigstyGrafanaDumpCmd.Flags().StringVarP(&pigstyGrafanaDumpDir, "dir", "d", "", "dump the complete dashboard corpus into this directory")
	pigstyGrafanaCleanCmd.Flags().BoolVar(&pigstyGrafanaAll, "all", false, "delete every live dashboard and folder; mutually exclusive with PATH")
	pigstyGrafanaCleanCmd.Flags().BoolVarP(&pigstyGrafanaYes, "yes", "y", false, "confirm the displayed deletion scope")
	pigstyGrafanaCleanCmd.Flags().BoolVar(&pigstyGrafanaDryRun, "dry-run", false, "print the deletion plan without applying it")
	pigstyGetcmd.Flags().StringVarP(&pigstyVersion, "version", "v", "", "pigsty version string")
	pigstyGetcmd.Flags().StringVarP(&pigstyDownloadDir, "dir", "d", "/tmp", "pigsty download directory")
	pigstyGetcmd.Flags().BoolVarP(&pigstyGetMirror, "mirror", "m", false, "prefer mirror (pigsty.cc) as primary source")
	pigstyListcmd.Flags().BoolVarP(&pigstyListMirror, "mirror", "m", false, "prefer mirror (pigsty.cc) as primary source")

	pigstyGrafanaCmd.AddCommand(
		pigstyGrafanaInfoCmd, pigstyGrafanaListCmd, pigstyGrafanaBootCmd,
		pigstyGrafanaLoadCmd, pigstyGrafanaInitCmd, pigstyGrafanaDumpCmd, pigstyGrafanaCleanCmd,
		pigstyGrafanaLangCmd, pigstyGrafanaStyleCmd,
	)
	styCmd.AddCommand(newStyTemplateCommand(), pigstySetupCmd, newSetupBootWorker(), pigstyInitCmd, pigstyBootCmd, pigstyBootSSHWorkerCmd, pigstyConfCmd, pigstyGrafanaCmd, pigstyCheckCmd, pigstyDeployCmd, pigstyStatusCmd, pigstyListcmd, pigstyGetcmd)
}
