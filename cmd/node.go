package cmd

import "github.com/spf13/cobra"

func nodeCommands() *cobra.Command {
	group := opsGroup("node", "Manage declared Pigsty machines")
	opsChange(group, "add SEL", "Enroll existing machines", "pg-test-2")
	opsChange(group, "del SEL", "Deregister idle machines, retain business declarations", "pg-test-2")
	opsChange(group, "add-pkg [PKG...]", "Install extra packages or use node_packages", "jq htop -l pg-test")
	opsChange(group, "set-hosts SEL", "Refresh managed /etc/hosts entries", "pg-test-2")
	opsChange(group, "set-dns SEL", "Configure DNS resolver", "pg-test-2")
	opsChange(group, "set-ntp SEL", "Update chrony and restart time synchronization", "pg-test-2")
	opsChange(group, "set-repo SEL", "Configure upstream package repositories", "pg-test-2").Flags().String("modules", "", "comma-separated unique repository modules")
	opsChange(group, "set-tune SEL", "Set and activate the tuned profile", "pg-test-2")
	opsChange(group, "set-cert SEL", "Distribute the node CA trust anchor", "pg-test-2")

	return group
}
