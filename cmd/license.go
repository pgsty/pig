/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/

package cmd

import (
	"pig/cli/license"
	"pig/internal/output"
	"time"

	"github.com/spf13/cobra"
)

var (
	// License issue flags
	issueKey   string
	issueBy    string
	issueStart string
	issueType  string
	issueMonth int
	issueNode  int
)

// licenseCmd represents the top-level `license` command
var licenseCmd = &cobra.Command{
	Use:         "license",
	Short:       "Manage Pigsty Licenses",
	Annotations: ancsAnn("pig license", "query", "stable", "safe", true, "safe", "none", "current", 100),
	Aliases:     []string{"lic", "l"},
	Hidden:      true,
	Long: `Description:
    $ pig license status
    $ pig license verify <jwt|path>
    $ pig license issue [-mnbst] <aud>
`,
}

// licenseStatusCmd shows the current license status
var licenseStatusCmd = &cobra.Command{
	Use:         "status",
	Short:       "Show pigsty license status",
	Annotations: ancsAnn("pig license status", "query", "volatile", "safe", true, "safe", "none", "current", 500),
	Aliases:     []string{"st", "s"},
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_STY, "pig license status", args, nil, license.RunStatus)
	},
}

// licenseIssueCmd issues a new license to a specified audience
var licenseIssueCmd = &cobra.Command{
	Use:         "issue <name>",
	Short:       "Issue a new pigsty license",
	Annotations: ancsAnn("pig license issue", "action", "volatile", "safe", false, "low", "none", "current", 1000),
	Aliases:     []string{"i", "iss"},
	Args:        cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_STY, "pig license issue", args, map[string]interface{}{
			"by":    issueBy,
			"start": issueStart,
			"type":  issueType,
			"month": issueMonth,
			"node":  issueNode,
		}, func() error {
			return license.RunIssue(license.IssueOptions{
				Name:  args[0],
				Key:   issueKey,
				By:    issueBy,
				Start: issueStart,
				Type:  issueType,
				Month: issueMonth,
				Node:  issueNode,
			})
		})
	},
}

// licenseVerifyCmd verifies the validity of a given license
var licenseVerifyCmd = &cobra.Command{
	Use:         "verify <string|path>",
	Short:       "Verify a pigsty license",
	Annotations: ancsAnn("pig license verify", "query", "stable", "safe", true, "safe", "none", "current", 500),
	Aliases:     []string{"v"},
	Args:        cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_STY, "pig license verify", []string{"<redacted>"}, nil, func() error {
			return license.RunVerify(args[0])
		})
	},
}

// licenseListCmd displays the license issue history
var licenseListCmd = &cobra.Command{
	Use:         "list",
	Short:       "List of license issue",
	Annotations: ancsAnn("pig license list", "query", "volatile", "safe", true, "safe", "none", "current", 500),
	Aliases:     []string{"l", "ls"},
	Args:        cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_STY, "pig license list", args, nil, license.RunList)
	},
}

// licenseAddCmd adds a license to the configuration file
var licenseAddCmd = &cobra.Command{
	Use:         "add <license>",
	Short:       "Add license to pigsty configuration",
	Annotations: ancsAnn("pig license add", "action", "volatile", "safe", true, "low", "none", "current", 500),
	Aliases:     []string{"a"},
	Args:        cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runLegacyStructured(output.MODULE_STY, "pig license add", []string{"<redacted>"}, nil, func() error {
			return license.RunAdd(args[0])
		})
	},
}

func init() {
	defaultDate := time.Now().Format(license.DateFormat)
	licenseIssueCmd.Flags().StringVarP(&issueKey, "key", "k", "", "Private key path")
	licenseIssueCmd.Flags().StringVarP(&issueBy, "by", "b", "pigsty", "License issuer")
	licenseIssueCmd.Flags().StringVarP(&issueStart, "start", "s", defaultDate, "License start date (YYYY-MM-DD)")
	licenseIssueCmd.Flags().StringVarP(&issueType, "type", "t", "pro", "License type")
	licenseIssueCmd.Flags().IntVarP(&issueMonth, "month", "m", 0, "License month limit (0 for unlimited)")
	licenseIssueCmd.Flags().IntVarP(&issueNode, "node", "n", 0, "License node limit (0 for unlimited)")

	licenseCmd.AddCommand(licenseStatusCmd)
	licenseCmd.AddCommand(licenseIssueCmd)
	licenseCmd.AddCommand(licenseVerifyCmd)
	licenseCmd.AddCommand(licenseListCmd)
	licenseCmd.AddCommand(licenseAddCmd)
}
