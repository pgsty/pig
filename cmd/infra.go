package cmd

import "github.com/spf13/cobra"

func infraCommands() *cobra.Command {
	group := opsGroup("infra", "Manage infrastructure services")
	opsChange(group, "add SEL", "Append infrastructure members using the existing CA", "infra-2")
	opsChange(group, "del INS", "Retire one infrastructure member and its persistent data", "infra-2")
	opsChange(group, "set-repo SEL", "Build the local package repository", "infra-2").Flags().String("modules", "", "comma-separated unique repository modules")
	opsChange(group, "set-nginx SEL", "Validate and reload Nginx configuration", "infra-2")
	opsChange(group, "set-portal SEL", "Render the Nginx portal", "infra-2")
	opsChange(group, "set-dns SEL", "Refresh server-side DNS records", "infra-2")
	opsChange(group, "set-cert SEL", "Issue and distribute infrastructure certificates", "infra-2")
	opsChange(group, "set-env SEL", "Update administrative client environments", "infra-2").Flags().String("only", "", "patroni or etcd (default all environments)")
	opsChange(group, "set-dashboard SEL", "Provision Grafana dashboards", "infra-2")

	return group
}
