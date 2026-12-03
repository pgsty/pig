/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/

package cmd

import (
	"pig/cli/pe"
	"pig/internal/output"

	"github.com/spf13/cobra"
)

var peCmd = newPgExporterCommand()

func newPgExporterCommand() *cobra.Command {
	opts := &pe.Options{}
	cmd := &cobra.Command{
		Use:         "pg_exporter",
		Short:       "Manage pg_exporter and metrics",
		Annotations: ancsAnn("pig pg_exporter", "query", "stable", "safe", true, "safe", "none", "current", 100),
		Aliases:     []string{"pe", "pgexp", "pgexporter"},
		GroupID:     "pigsty",
		Long: `Manage pg_exporter and access PostgreSQL metrics.

pg_exporter is the Prometheus exporter for PostgreSQL metrics.

  pig pe get                     get all pg_ prefixed metrics
  pig pe list                    list available metric types
  pig pe stat                    show exporter statistics
  pig pe reload                  reload exporter configuration`,
	}

	cmd.PersistentFlags().StringVar(&opts.Host, "host", "", "pg_exporter host (default: 127.0.0.1)")
	cmd.PersistentFlags().IntVarP(&opts.Port, "port", "p", 0, "pg_exporter port (default: 9630)")
	cmd.AddCommand(
		newExporterSubcommand("get", "Get all PostgreSQL metrics", "query", "safe", true, "safe", 5000, opts, pe.GetMetrics),
		newExporterSubcommand("list", "List metric types", "query", "safe", true, "safe", 5000, opts, pe.ListMetrics),
		newExporterSubcommand("reload", "Reload pg_exporter configuration", "action", "restricted", true, "low", 1000, opts, pe.Reload),
		newExporterSubcommand("stat", "Show pg_exporter statistics", "query", "safe", true, "safe", 5000, opts, pe.Stat),
	)
	return cmd
}

func newExporterSubcommand(use, short, typ, parallel string, idempotent bool, risk string, cost int, opts *pe.Options, fn func(*pe.Options) error) *cobra.Command {
	command := "pig pg_exporter " + use
	return &cobra.Command{
		Use:         use,
		Short:       short,
		Annotations: ancsAnn(command, typ, "volatile", parallel, idempotent, risk, "none", "current", cost),
		Args:        cobra.ExactArgs(0),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.ValidateHost(); err != nil {
				return structuredParamError(output.MODULE_PE, command, "invalid exporter host", err.Error(), nil, nil)
			}
			params := map[string]interface{}{
				"host": opts.Host,
				"port": opts.Port,
			}
			return runLegacyStructured(output.MODULE_PE, command, args, params, func() error {
				return fn(opts)
			})
		},
	}
}
