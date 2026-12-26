/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package cmd

import (
	"pig/cli/ext"
	"pig/cli/install"
	"pig/internal/config"
	"pig/internal/output"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

var (
	installPgVer         int
	installPgConfig      string
	installYes           bool
	installNoTranslation bool
	installPlan          bool
)

// installCmd represents the install command
var installCmd = &cobra.Command{
	Use:         "install <package...>",
	Short:       "Install packages using native package manager",
	Annotations: ancsAnn("pig install", "action", "stable", "restricted", true, "low", "none", "root", 30000),
	Aliases:     []string{"i", "ins"},
	Args:        cobra.MinimumNArgs(1),
	Long: `pig install - Install packages using native package manager with alias translation

This command acts like a smart wrapper around dnf (yum on EL7) or apt-get,
providing automatic package name translation for known PostgreSQL extensions
and other aliases.

Choose a target with -v MAJOR or -p /path/to/pg_config. Otherwise PIG checks
pg_config on PATH, /usr/pgsql, then installed versions. Fresh installs default
to PG 19. Implicit targets on EL 8 and for Babelfish are capped at PG 18.
Use -v 19 to opt into Babelfish 19 (alpha) on supported hosts.
A numbered alias such as pg18-main selects its own major. Use -v to target
other packages too.

Examples:
  pig install pgsql-main timescaledb --plan
  pig install pgsql-main age -v 18 --plan
  pig install pg_duckdb                # install extension with translation
  pig install postgresql17             # install directly without translation  
  pig install pg17                     # translate pg17 alias to postgresql packages
  pig ins nginx htop                   # install multiple packages
  pig i vector -y                      # auto confirm installation
  pig install somepackage -n           # disable translation, use package name as-is
  pig install pg17 --plan              # preview install plan without executing
`,
	Example: `
  pig install pg_duckdb                # install PostgreSQL extension pg_duckdb
  pig install pg17                     # install PostgreSQL 17 kernel packages
  pig install mimus mimus-extra        # install Mimus 19, contrib, and all native extension packages
  pig install nginx htop vim           # install multiple system packages
  pig install postgresql17-server -y   # auto confirm installation
  pig install unknown-package -n       # disable translation for unknown packages
  pig install vector=VERSION          # use a version available in the configured repository
  pig install pg17 --plan              # preview translated install command
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := install.ValidatePackageNames(args); err != nil {
			return handleExtProbeError(err)
		}
		if err := ext.ReloadCatalog(); err != nil {
			return err
		}
		target := ext.MajorProbeOptions{Version: installPgVer, PGConfig: installPgConfig, CodedErrors: true}
		var pgVer int
		if !installNoTranslation {
			probed, err := target.ProbePackageVersion(args)
			if err != nil {
				return handleExtProbeError(err)
			}
			pgVer = probed
		}
		// Plan mode: show plan without executing install.
		if installPlan {
			plan, err := install.BuildInstallPlan(pgVer, args, ext.PackagePlanOptions{Target: target, Yes: installYes, NoTranslation: installNoTranslation})
			if err != nil {
				return handleAuxResult(output.Fail(output.StatusCodeOf(err, output.GenericOpFailed(output.MODULE_EXT)), err.Error()))
			}
			return handlePlanOutput(plan)
		}

		err := runLegacyStructured(output.MODULE_EXT, "pig install", args, map[string]interface{}{
			"version":        installPgVer,
			"path":           installPgConfig,
			"yes":            installYes,
			"no_translation": installNoTranslation,
		}, func() error {
			if err := install.InstallPackages(pgVer, args, installYes, installNoTranslation); err != nil {
				logrus.Errorf("failed to install packages: %v", err)
				return err
			}
			return nil
		})
		if !config.IsStructuredOutput() && output.StatusCodeOf(err, 0) != 0 {
			return handleExtProbeError(err)
		}
		return err
	},
}

func init() {
	installCmd.Flags().IntVarP(&installPgVer, "version", "v", 0, "specify PostgreSQL major version for package translation")
	installCmd.PersistentFlags().StringVarP(&installPgConfig, "path", "p", "", "specify a postgres by pg_config path")

	installCmd.Flags().BoolVarP(&installYes, "yes", "y", false, "auto confirm installation")
	installCmd.Flags().BoolVarP(&installNoTranslation, "no-translation", "n", false, "disable package name translation, use names as-is")
	installCmd.Flags().BoolVar(&installPlan, "plan", false, "preview install plan without executing")
}
