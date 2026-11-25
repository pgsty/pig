/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package cmd

import (
	"fmt"
	"pig/cli/ext"
	"pig/internal/output"
	"pig/internal/utils"
	"strconv"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

var (
	extPgVer        int
	extPgConfig     string
	extShowContrib  bool
	extYes          bool
	extRepoDir      string
	extAddPlan      bool
	extRmPlan       bool
	extUpdateMirror bool
)

// extCmd represents the installation command
var extCmd = &cobra.Command{
	Use:     "ext",
	Short:   "Manage PostgreSQL Extensions (pgext)",
	Aliases: []string{"e", "ex", "pgext", "extension"},
	GroupID: "pgext",
	Long: `pig ext - Manage PostgreSQL Extensions

  Get Started: https://pig.pgsty.com/ext/
  pig repo add -ru             # add all repo and update cache (brute but effective)
  pig ext add pg17             # install optional postgresql 17 package
  pig ext list duck            # search extension in catalog
  pig ext scan -v 17           # scan installed extension for pg 17
  pig ext add pg_duckdb        # install certain postgresql extension
	`,
	Example: `
  pig ext list    [query]      # list & search extension
  pig ext info    [ext...]     # get information of a specific extension
  pig ext status  [-v]         # show installed extension and pg status
  pig ext add     [ext...]     # install extension for current pg version
  pig ext rm      [ext...]     # remove extension for current pg version
  pig ext update  [ext...]     # update extension to the latest version
  pig ext import  [ext...]     # download extension to local repo
  pig ext link    [ver|path]   # link postgres installation to path
  pig ext reload               # reload the latest extension catalog data
`,
	Annotations: ancsAnn("pig ext", "query", "stable", "safe", true, "safe", "none", "current", 100),
	PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
		if err := commandModulePreRun(cmd, args); err != nil {
			return err
		}
		return ext.ReloadCatalog()
	},
}

var extListCmd = &cobra.Command{
	Use:     "list [query]",
	Short:   "List and search extension catalog entries",
	Aliases: []string{"l", "ls", "find"},
	Long: `List or search all catalog entries, including unavailable entries.
--version selects the PostgreSQL version used to evaluate availability; it does
not filter records out. --pkg lists leading package records.`,
	Example: `
  pig ext list                # list all extensions
  pig ext list postgis        # search extensions by name/description
  pig ext ls olap             # list extension of olap category
  pig ext ls gis -v 16        # list GIS entries with PG 16 availability
`,
	Annotations: ancsAnn("pig ext list", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Args:        cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		pgVer, err := extProbeVersion()
		if err != nil {
			return handleExtProbeError(err)
		}
		query := ""
		if len(args) == 1 {
			query = args[0]
		}

		result := ext.ListExtensions(query, pgVer)
		return handleAuxResult(result)
	},
}

var extInfoCmd = &cobra.Command{
	Use:         "info <ext...>",
	Short:       "get extension information",
	Aliases:     []string{"i"},
	Annotations: ancsAnn("pig ext info", "query", "stable", "safe", true, "safe", "none", "current", 50),
	Args:        cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		result := ext.GetExtensionInfo(args)
		return handleAuxResult(result)
	},
}

var extStatusCmd = &cobra.Command{
	Use:         "status",
	Short:       "show installed extension on active pg",
	Aliases:     []string{"s", "st", "stat"},
	Args:        cobra.NoArgs,
	Annotations: ancsAnn("pig ext status", "query", "volatile", "safe", true, "safe", "none", "current", 200),
	RunE: func(cmd *cobra.Command, args []string) error {
		if _, err := extProbeVersion(); err != nil {
			return handleExtProbeError(err)
		}
		result := ext.GetExtStatus(extShowContrib)
		return handleAuxResult(result)
	},
}

var extScanCmd = &cobra.Command{
	Use:         "scan",
	Short:       "scan installed extensions for active pg",
	Aliases:     []string{"sc"},
	Args:        cobra.NoArgs,
	Annotations: ancsAnn("pig ext scan", "query", "volatile", "safe", true, "safe", "none", "current", 500),
	RunE: func(cmd *cobra.Command, args []string) error {
		if _, err := extProbeVersion(); err != nil {
			return handleExtProbeError(err)
		}
		result := ext.ScanExtensionsResult()
		return handleAuxResult(result)
	},
}

var extAddCmd = &cobra.Command{
	Use:         "add <ext...>",
	Short:       "install postgres extension",
	Aliases:     []string{"a", "install", "ins"},
	Annotations: ancsAnn("pig ext add", "action", "stable", "restricted", true, "low", "none", "root", 10000),
	Args:        cobra.MinimumNArgs(1),
	Example: `
Description:
  pig ext add     pg_duckdb                  # install one extension
  pig ext add     postgis timescaledb        # install multiple extensions
  pig ext add     pgvector pgvectorscale     # other alias: add, ins, install, a
  pig ext ins     pg_search -y               # auto confirm installation
  pig ext install pgsql                      # install the default version of postgresql kernel (PG 18)
  pig ext a pg19                             # install postgresql 19 kernel packages
  pig ext ins pg18                           # install postgresql 18 kernel packages
  pig ext install pg17-core                  # install postgresql 17 core packages
  pig ext install pg18-main -y               # install pg 18 + essential extensions (vector, repack, wal2json)
  pig ext install pg16-devel --yes           # install pg 16 devel packages (auto-confirm)
  pig ext install pg15-mini                  # install postgresql 15 minimal packages
  pig ext install pgsql-common               # install common utils such as patroni pgbouncer pgbackrest,...
  pig ext add postgis --plan                 # preview install plan without executing
  pig ext add postgis -o json --plan         # plan output in JSON format
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		pgVer, err := probePackageVersion(args, extPgVer != 0 || extPgConfig != "", extProbeVersion)
		if err != nil {
			return handleExtProbeError(err)
		}

		// Plan mode: show plan without executing
		if extAddPlan {
			plan := ext.BuildAddPlan(pgVer, args, extYes)
			return handlePlanOutput(plan)
		}

		result := ext.AddExtensions(pgVer, args, extYes)
		return handleAuxResult(result)
	},
}

var extRmCmd = &cobra.Command{
	Use:         "rm <ext...>",
	Short:       "remove postgres extension",
	Aliases:     []string{"r", "remove"},
	Annotations: ancsAnn("pig ext rm", "action", "stable", "restricted", false, "medium", "recommended", "root", 10000),
	Args:        cobra.MinimumNArgs(1),
	Long: `Remove operating-system packages selected by extension names or explicit aliases.

PostgreSQL server packages, shared contrib bundles, and replacement kernels are
protected. Removing them requires a registered explicit kernel or package-group
alias, such as pg18-server, pgsql-server -v 18, or pgedge -v 18.
Extension names such as pg_trgm, plpgsql, and spock cannot authorize their removal.
Each operand is checked; adding an explicit alias does not authorize another operand.
--yes only confirms package removal and does not bypass this protection.

pg18-contrib selects the separate contrib bundle on EL only; it is unavailable on
Debian. Use orioledb-server for deliberate OrioleDB kernel removal; orioledb remains
a protected extension operand. Independent language packages remain removable by
extension name, including PL/Python, PL/Tcl, and PL/Perl packages.

--plan shows the selected package boundary without invoking the package manager.
A blocked plan reports failed preconditions, contains no actions, and exits with
status 2. Package removal can affect other extensions sharing those packages;
the plan does not predict all package-manager dependency removals.`,
	Example: `
  pig ext rm vector -v 18                    # remove an ordinary extension package
  pig ext rm plpython3u -v 18                # remove an independent language package
  pig ext rm pg18-server --plan              # preview explicit server-group removal
  pig ext rm pg18-contrib --plan             # preview contrib-bundle removal (EL only)
  pig ext rm orioledb-server -v 17 --plan     # preview explicit OrioleDB kernel removal
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		pgVer, err := probePackageVersion(args, extPgVer != 0 || extPgConfig != "", extProbeVersion)
		if err != nil {
			return handleExtProbeError(err)
		}

		// Plan mode: show plan without executing
		if extRmPlan {
			plan, err := ext.BuildRmPlan(pgVer, args, extYes)
			if outputErr := handlePlanOutput(plan); outputErr != nil {
				return outputErr
			}
			if err != nil {
				return &utils.ExitCodeError{Code: output.ExitCode(output.CodeExtensionProtectedPackage), Err: err, Silent: true}
			}
			return nil
		}

		result := ext.RmExtensions(pgVer, args, extYes)
		return handleAuxResult(result)
	},
}

var extUpdateCmd = &cobra.Command{
	Use:         "update [ext...]",
	Short:       "update installed extensions for current pg version",
	Aliases:     []string{"u", "upd"},
	Annotations: ancsAnn("pig ext update", "action", "stable", "restricted", true, "low", "none", "root", 10000),
	Args:        cobra.ArbitraryArgs,
	Example: `
Description:
  pig ext update                     # no-op (safety), requires explicit targets
  pig ext update postgis             # update specific extension
  pig ext update postgis timescaledb # update multiple extensions
  pig ext up vector -y               # update with auto-confirm
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Safety: no arguments means no-op (avoid "update everything" surprises).
		// Do not force PG probe in this case.
		if len(args) == 0 {
			result := extUpdateExec(extPgVer, args, extYes)
			return handleAuxResult(result)
		}

		pgVer, err := probePackageVersion(args, extPgVer != 0 || extPgConfig != "", extUpdateProbeVersionExec)
		if err != nil {
			return handleExtProbeError(err)
		}

		if extUpdateMirror {
			result := extUpdateReloadCatalogResultExec(true)
			if result == nil || !result.Success {
				return handleAuxResult(result)
			}
			if err := extUpdateLoadCatalogExec(); err != nil {
				return handleAuxResult(output.Fail(output.CodeExtensionCatalogError, err.Error()))
			}
		}

		result := extUpdateExec(pgVer, args, extYes)
		return handleAuxResult(result)
	},
}

var (
	extUpdateProbeVersionExec        = extProbeVersion
	extUpdateReloadCatalogResultExec = func(mirror bool) *output.Result { return ext.ReloadCatalogResult(mirror) }
	extUpdateLoadCatalogExec         = ext.ReloadCatalog
	extUpdateExec                    = ext.UpgradeExtensions
)

var extImportCmd = &cobra.Command{
	Use:          "import <ext...>",
	Short:        "import extension packages to local repo",
	Aliases:      []string{"get"},
	SilenceUsage: true,
	Annotations:  ancsAnn("pig ext import", "action", "stable", "restricted", true, "low", "none", "root", 30000),
	Args:         cobra.MinimumNArgs(1),
	Example: `
  pig ext import postgis                # import postgis extension packages
  pig ext import timescaledb pg_cron    # import multiple extensions
  pig ext import pg16                   # import postgresql 16 packages
  pig ext import pgsql-common           # import common utilities
  pig ext import -d /www/pigsty postgis # import to specific path
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		pgVer, err := probePackageVersion(args, extPgVer != 0 || extPgConfig != "", extProbeVersion)
		if err != nil {
			return handleExtProbeError(err)
		}
		result := ext.ImportExtensionsResult(pgVer, args, extRepoDir)
		return handleAuxResult(result)
	},
}

var extLinkCmd = &cobra.Command{
	Use:          "link <version|path|none>",
	Short:        "link postgres to active PATH",
	Aliases:      []string{"ln"},
	SilenceUsage: true,
	Annotations:  ancsAnn("pig ext link", "action", "stable", "unsafe", true, "medium", "none", "root", 100),
	Args:         cobra.ExactArgs(1),
	Example: `
  pig ext link 18                      # link pgdg postgresql 18 to /usr/pgsql
  pig ext link pg17                    # link postgresql 17 to /usr/pgsql (pg prefix stripped)
  pig ext link /usr/pgsql-16           # link specific pg to /usr/pgsql
  pig ext link polar                   # link polardb pg to /usr/pgsql
  pig ext link /usr/polar-17           # link specific polardb pg to /usr/pgsql
  pig ext link null|none|nil|nop|no    # unlink current postgres install
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		result := ext.LinkPostgresResult(args...)
		return handleAuxResult(result)
	},
}

var extReloadCmd = &cobra.Command{
	Use:          "reload",
	Short:        "reload extension catalog to the latest version",
	SilenceUsage: true,
	Aliases:      []string{"rl"},
	Args:         cobra.NoArgs,
	Annotations:  ancsAnn("pig ext reload", "action", "volatile", "safe", true, "safe", "none", "current", 5000),
	RunE: func(cmd *cobra.Command, args []string) error {
		result := ext.ReloadCatalogResult()
		return handleAuxResult(result)
	},
}

var extAvailCmd = &cobra.Command{
	Use:     "avail [ext...]",
	Short:   "show extension availability matrix",
	Aliases: []string{"av", "m", "matrix"},
	Example: `
  pig ext avail                     # show all packages availability on current OS
  pig ext avail timescaledb         # show availability matrix for timescaledb
  pig ext avail postgis pg_duckdb   # show matrix for multiple extensions
  pig ext av pgvector               # show availability for pgvector
  pig ext matrix citus              # alias for avail command
`,
	Annotations: ancsAnn("pig ext avail", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Args:        cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		result := ext.GetExtensionAvailability(args)
		return handleAuxResult(result)
	},
}

type extProbeError struct {
	Code int
	Err  error
}

type pgMajorProbeOptions struct {
	Version        int
	PGConfig       string
	DefaultVersion int

	BothSetError  func() error
	PGConfigError func(err error) error
}

func probePostgresMajorVersion(opts pgMajorProbeOptions) (int, error) {
	if opts.Version != 0 && opts.PGConfig != "" {
		if opts.BothSetError != nil {
			return 0, opts.BothSetError()
		}
		return 0, fmt.Errorf("both pg version and pg_config path are specified, please specify only one")
	}

	if err := ext.DetectPostgres(); err != nil {
		logrus.Debugf("failed to detect PostgreSQL: %v", err)
	}

	if opts.Version != 0 {
		if _, err := ext.GetPostgres(strconv.Itoa(opts.Version)); err != nil {
			logrus.Debugf("PostgreSQL installation %d not found: %v , but it's ok", opts.Version, err)
		}
		return opts.Version, nil
	}

	if opts.PGConfig != "" {
		if _, err := ext.GetPostgres(opts.PGConfig); err != nil {
			if opts.PGConfigError != nil {
				return 0, opts.PGConfigError(err)
			}
			return 0, err
		}
		return ext.Postgres.MajorVersion, nil
	}

	if ext.Active != nil {
		logrus.Debugf("fallback to active PostgreSQL: %d", ext.Active.MajorVersion)
		ext.Postgres = ext.Active
		return ext.Active.MajorVersion, nil
	}

	if opts.DefaultVersion != 0 {
		logrus.Debugf("no active PostgreSQL found, fall back to the default Major %d", opts.DefaultVersion)
		return opts.DefaultVersion, nil
	}

	logrus.Debugf("no active PostgreSQL found, but it's ok")
	return 0, nil
}

func (e *extProbeError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return "failed to probe PostgreSQL"
}

func (e *extProbeError) Unwrap() error {
	return e.Err
}

func extProbeErrorCode(err error) int {
	if err == nil {
		return 0
	}
	if pe, ok := err.(*extProbeError); ok {
		return pe.Code
	}
	return output.CodeExtensionInvalidArgs
}

// Fixed kernel aliases can be used with the implicit PostgreSQL default. An
// explicit -v or -p must agree with the requested kernel.
func probePackageVersion(names []string, explicit bool, probe func() (int, error)) (int, error) {
	major, err := probe()
	if err != nil {
		return 0, err
	}
	selected := 0
	if explicit {
		selected = major
	}
	return major, ext.ValidateOpenHaloPackages(names, selected)
}

// extProbeVersion returns the PostgreSQL version to use
func extProbeVersion() (int, error) {
	return probePostgresMajorVersion(pgMajorProbeOptions{
		Version:        extPgVer,
		PGConfig:       extPgConfig,
		DefaultVersion: 0,
		BothSetError: func() error {
			return &extProbeError{
				Code: output.CodeExtensionInvalidArgs,
				Err:  fmt.Errorf("both pg version and pg_config path are specified, please specify only one"),
			}
		},
		PGConfigError: func(err error) error {
			return &extProbeError{
				Code: output.CodeExtensionPgConfigError,
				Err:  fmt.Errorf("failed to get PostgreSQL by pg_config path %s: %v", extPgConfig, err),
			}
		},
	})
}

func init() {
	extCmd.PersistentFlags().IntVarP(&extPgVer, "version", "v", 0, "specify a postgres by major version")
	extCmd.PersistentFlags().StringVarP(&extPgConfig, "path", "p", "", "specify a postgres by pg_config path")
	extCmd.PersistentFlags().BoolVar(&ext.ShowPkg, "pkg", false, "show Pkg instead of Name, only list lead extensions")

	extStatusCmd.Flags().BoolVarP(&extShowContrib, "contrib", "c", false, "show contrib extensions too")
	extAddCmd.Flags().BoolVarP(&extYes, "yes", "y", false, "auto confirm install")
	extAddCmd.Flags().BoolVar(&extAddPlan, "plan", false, "preview install plan without executing")
	extRmCmd.Flags().BoolVarP(&extYes, "yes", "y", false, "auto confirm removal (does not bypass protected-package checks)")
	extRmCmd.Flags().BoolVar(&extRmPlan, "plan", false, "preview remove plan without executing")
	extUpdateCmd.Flags().BoolVarP(&extYes, "yes", "y", false, "auto confirm update")
	extUpdateCmd.Flags().BoolVarP(&extUpdateMirror, "mirror", "m", false, "prefer mirror (pigsty.cc) as primary source")
	extImportCmd.Flags().StringVarP(&extRepoDir, "repo", "d", "/www/pigsty", "specify repo dir")

	extCmd.AddCommand(extAddCmd)
	extCmd.AddCommand(extRmCmd)
	extCmd.AddCommand(extListCmd)
	extCmd.AddCommand(extInfoCmd)
	extCmd.AddCommand(extScanCmd)
	extCmd.AddCommand(extUpdateCmd)
	extCmd.AddCommand(extStatusCmd)
	extCmd.AddCommand(extImportCmd)
	extCmd.AddCommand(extLinkCmd)
	extCmd.AddCommand(extReloadCmd)
	extCmd.AddCommand(extAvailCmd)
}

func handleExtProbeError(err error) error {
	if err == nil {
		return nil
	}
	code := extProbeErrorCode(err)
	return handleAuxResult(output.Fail(code, err.Error()))
}
