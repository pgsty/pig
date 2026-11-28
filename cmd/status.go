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
	Short:       "Show Environment Status",
	Annotations: ancsAnn("pig status", "query", "volatile", "safe", true, "safe", "none", "current", 1000),
	Args:        cobra.NoArgs,
	Long: `Display current pigsty status info, including:
    - Configuration
    - OS Environment
	- PG Environment
    - Network Conditions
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
