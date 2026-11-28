package cmd

import (
	statuscli "pig/cli/status"
	"pig/internal/config"

	"github.com/spf13/cobra"
)

var versionCmd = &cobra.Command{
	Use:         "version",
	Short:       "Show pig version info",
	Annotations: ancsAnn("pig version", "query", "immutable", "safe", true, "safe", "none", "current", 100),
	Aliases:     []string{"v"},
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if config.IsStructuredOutput() {
			return handleAuxResult(statuscli.GetVersionResult())
		}
		statuscli.PrintVersion()
		return nil
	},
}
