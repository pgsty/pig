package cmd

import (
	"pig/cli/ext"
	statuscli "pig/cli/status"
	"pig/internal/config"

	"github.com/spf13/cobra"
)

var statusCmd = &cobra.Command{
	Use:         "status",
	Aliases:     []string{"st", "info"},
	Short:       "Show the local environment and PostgreSQL configuration",
	Annotations: ancsAnn("pig status", "query", "volatile", "safe", true, "safe", "none", "current", 1000),
	Args:        cobra.NoArgs,
	Long: `Show the local configuration, operating system, PostgreSQL and network environment.

Use pig inv info to identify the active Inventory source.
Use pig sty status to check services declared in a Pigsty inventory.
`,
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := ext.ReloadCatalog(); err != nil {
			return err
		}
		if config.IsStructuredOutput() {
			return handleAuxResult(statuscli.GetStatusResult())
		}
		statuscli.PrintStatus(logLevel, logPath)
		return nil
	},
}
