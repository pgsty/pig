/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package cmd

import (
	"fmt"
	"pig/cli/ext"
	"pig/cli/install"
	"pig/internal/output"
	"pig/internal/pgver"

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

Examples:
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
  pig install nginx htop vim           # install multiple system packages
  pig install postgresql17-server -y   # auto confirm installation
  pig install unknown-package -n       # disable translation for unknown packages
  pig install vector=VERSION          # use a version available in the configured repository
  pig install pg17 --plan              # preview translated install command
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ext.ReloadCatalog(); err != nil {
			return err
		}
		// Plan mode: show plan without executing install.
		if installPlan {
			var pgVer int
			if !installNoTranslation {
				probed, err := probePackageVersion(args, installPgVer != 0 || installPgConfig != "", installProbeVersion)
				if err != nil {
					return handleExtProbeError(err)
				}
				pgVer = probed
			}

			plan := install.BuildInstallPlan(pgVer, args, installYes, installNoTranslation)
			return handlePlanOutput(plan)
		}

		return runLegacyStructured(output.MODULE_EXT, "pig install", args, map[string]interface{}{
			"version":        installPgVer,
			"path":           installPgConfig,
			"yes":            installYes,
			"no_translation": installNoTranslation,
		}, func() error {
			var pgVer int
			if !installNoTranslation {
				probed, err := probePackageVersion(args, installPgVer != 0 || installPgConfig != "", installProbeVersion)
				if err != nil {
					return err
				}
				pgVer = probed
			}
			if err := install.InstallPackages(pgVer, args, installYes, installNoTranslation); err != nil {
				logrus.Errorf("failed to install packages: %v", err)
				return err
			}
			return nil
		})
	},
}

// installProbeVersion returns the PostgreSQL version to use
func installProbeVersion() (int, error) {
	return probePostgresMajorVersion(pgMajorProbeOptions{
		Version:        installPgVer,
		PGConfig:       installPgConfig,
		DefaultVersion: pgver.DefaultMajor,
		BothSetError: func() error {
			return fmt.Errorf("both pg version and pg_config path are specified, please specify only one")
		},
		PGConfigError: func(err error) error {
			return fmt.Errorf("failed to get PostgreSQL by pg_config path %s: %w", installPgConfig, err)
		},
	})
}

func init() {
	installCmd.Flags().IntVarP(&installPgVer, "version", "v", 0, "specify PostgreSQL major version for package translation")
	installCmd.PersistentFlags().StringVarP(&installPgConfig, "path", "p", "", "specify a postgres by pg_config path")

	installCmd.Flags().BoolVarP(&installYes, "yes", "y", false, "auto confirm installation")
	installCmd.Flags().BoolVarP(&installNoTranslation, "no-translation", "n", false, "disable package name translation, use names as-is")
	installCmd.Flags().BoolVar(&installPlan, "plan", false, "preview install plan without executing")
}
