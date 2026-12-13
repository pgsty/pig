package cmd

import "github.com/spf13/cobra"

func etcdCommands() *cobra.Command {
	group := opsGroup("etcd", "Manage etcd voting members and learners")
	opsChange(group, "add-cls CLS", "Bootstrap an empty etcd group", "etcd")
	opsChange(group, "del-cls CLS", "Retire etcd after dependency and snapshot checks", "etcd")
	opsChange(group, "add-ins INS", "Join one new voter or learner", "etcd-1")
	opsChange(group, "del-ins INS", "Verify member departure before local cleanup", "etcd-1")
	opsChange(group, "set-conf SEL", "Roll configuration one healthy member at a time", "etcd-1")
	opsChange(group, "set-cert SEL", "Rotate member certificates with a quorum check per restart", "etcd-1")
	return group
}
