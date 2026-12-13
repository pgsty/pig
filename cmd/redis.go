package cmd

import "github.com/spf13/cobra"

func redisCommands() *cobra.Command {
	group := opsGroup("redis", "Manage Redis clusters, nodes and ports")
	opsChange(group, "add-cls CLS", "Initialize a complete Redis cluster and verify its mode", "redis-test")
	clsCmd := opsChange(group, "del-cls CLS", "Retire a complete Redis cluster", "redis-test")
	clsCmd.Flags().Bool("keep-data", false, "retain Redis data")
	clsCmd.Flags().Bool("uninstall", false, "uninstall Redis packages")
	opsChange(group, "add-node RNode", "Install a node and all its declared ports", "redis-test-1")
	nodeCmd := opsChange(group, "del-node RNode", "Remove one Redis node, preserving other nodes", "redis-test-1")
	nodeCmd.Flags().Bool("keep-data", false, "retain Redis data")
	nodeCmd.Flags().Bool("uninstall", false, "uninstall Redis packages")
	opsChange(group, "add-ins INS", "Add one declared process on an initialized node", "redis-test-1-6379")
	insCmd := opsChange(group, "del-ins INS", "Remove one port, preserving shared components", "redis-test-1-6379")
	insCmd.Flags().Bool("keep-data", false, "retain Redis data")
	opsChange(group, "set-conf SEL", "Restart selected processes serially with exact host and port pairs", "redis-test-1-6379")
	opsChange(group, "set-exporter SEL", "Update the exporter for complete Redis nodes", "redis-test-1")
	opsChange(group, "set-monitor SEL", "Register complete nodes with monitoring and logging", "redis-test-1")
	opsChange(group, "set-sentinel CLS", "Apply and verify Sentinel monitor definitions", "redis-meta")
	return group
}
