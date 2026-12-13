package sty

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDeployAnsibleRepoSample(t *testing.T) {
	playbook := os.Getenv("PIG_TEST_ANSIBLE")
	if playbook == "" {
		t.Skip("PIG_TEST_ANSIBLE not set")
	}
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("PATH", filepath.Dir(playbook)+":"+os.Getenv("PATH"))
	t.Setenv("ANSIBLE_CONFIG", filepath.Join(dir, "ansible.cfg"))
	setupFile(t, os.Getenv("ANSIBLE_CONFIG"), "[defaults]\n")
	setupFile(t, filepath.Join(dir, "cache", "pigsty", "fixture"), strings.Repeat("x", 8192))
	opts := DeployOptions{PigstyHome: dir, PigstyConfig: filepath.Join(dir, "candidate.yml")}
	setupFile(t, opts.PigstyConfig, fmt.Sprintf(`all:
  vars: {admin_ip: 127.0.0.1, repo_home: %q}
  children:
    infra: {hosts: {127.0.0.1: {infra_seq: 1, ansible_connection: local}}}
`, filepath.Join(dir, "cache")))
	opts.pinInventory()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if sizes := opts.repoSizes(ctx, []string{"127.0.0.1"}); sizes["127.0.0.1"] <= 0 {
		t.Fatal("missing local repository sample")
	}
}

func TestDeployRepoSample(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	opts := DeployOptions{PigstyHome: dir, PigstyConfig: filepath.Join(dir, "candidate.yml")}
	setupFile(t, opts.PigstyConfig, `all:
  vars: {admin_ip: 192.0.2.1, repo_home: /data/cache}
  children:
    infra:
      vars: {repo_name: rpms}
      hosts:
        192.0.2.1: {infra_seq: 1}
        192.0.2.2: {infra_seq: 2, repo_name: "../etc"}
        192.0.2.3: {infra_seq: 3, repo_home: "{{ PRIVATE_SENTINEL }}"}
        192.0.2.4: {infra_seq: 4, ansible_host: 127.0.0.1}
        192.0.2.5: {infra_seq: 5, repo_name: "pkg; touch escaped"}
    other: {hosts: {192.0.2.6: {}}}
`)
	opts.pinInventory()
	script := `#!/bin/sh
echo "$2" >> snapshots
test "$1" = -i && test "$ANSIBLE_INVENTORY_ENABLED" = yaml && cmp -s candidate.yml "$2" || exit 1
shift 2
echo "$*" >> calls
echo PRIVATE_SENTINEL >&2
printf '192.0.2.1 | CHANGED | rc=0 >>\n2048\t/data/cache/rpms\n'
printf '192.0.2.2 | CHANGED | rc=0 >>\n9999\t/data/cache/rpms\n'
printf '192.0.2.1 | SUCCESS | rc=0 >>\n3333\t/wrong/dir\n'
`
	if err := os.WriteFile(filepath.Join(dir, "ansible"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	got := opts.repoSizes(t.Context(), []string{"192.0.2.1", "192.0.2.2", "192.0.2.3", "192.0.2.4", "192.0.2.5", "192.0.2.6", "all"})
	if len(got) != 1 || got["192.0.2.1"] != 2048 {
		t.Fatal(got)
	}
	contextCancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if got := opts.repoSizes(contextCancelled, []string{"192.0.2.1"}); len(got) > 0 {
		t.Fatal(got)
	}
	source := setupRead(t, opts.PigstyConfig)
	setupFile(t, opts.PigstyConfig, strings.Replace(source, "rpms", "another", 1))
	if got := opts.repoSizes(t.Context(), []string{"192.0.2.1"}); len(got) > 0 {
		t.Fatal("sampled a changed inventory")
	}
	setupFile(t, opts.PigstyConfig, source)
	setupFile(t, filepath.Join(dir, "host_vars/192.0.2.1"), "ansible_host: 192.0.2.2\n")
	if got := opts.repoSizes(t.Context(), []string{"192.0.2.1"}); len(got) > 0 {
		t.Fatal("sampled with external variables")
	}
	if err := os.Chmod(opts.PigstyConfig, 0700); err != nil {
		t.Fatal(err)
	}
	if got := opts.repoSizes(t.Context(), []string{"192.0.2.1"}); len(got) > 0 {
		t.Fatal(got)
	}
	calls := setupRead(t, filepath.Join(dir, "calls"))
	if calls != "infra --limit 192.0.2.1 -f 4 -T 3 -m ansible.builtin.command -a du -sk -- /data/cache/rpms\n" {
		t.Fatal(calls)
	}
	snapshots := setupRead(t, filepath.Join(dir, "snapshots"))
	if _, err := os.Stat(strings.TrimSpace(snapshots)); !os.IsNotExist(err) || strings.Count(snapshots, "\n") != 1 {
		t.Fatalf("expected a single temporary snapshot, removed after sampling: %s", snapshots)
	}
}

func TestDeployRepoProgress(t *testing.T) {
	v, _ := testDeployView()
	send := func(e deployEvent) {
		e.Seq = v.seq + 1
		v.apply(e, v.last.Add(time.Second))
	}
	send(deployEvent{Kind: "play", Label: "REPO"})
	send(deployEvent{Kind: "task", Label: "repo_pkg", Name: "download repo packages", Action: "shell"})
	send(deployEvent{Kind: "run", Host: 1, Target: "10.10.10.10", Node: "pg-meta-1", Direct: true})
	if !v.downloading() {
		t.Fatal("no download recognized")
	}
	m := repoMonitor{next: v.last.Add(time.Minute)}
	for _, size := range []int64{512, 2048} {
		m.done = make(chan map[string]int64, 1)
		m.cancel = func() {}
		m.done <- map[string]int64{"10.10.10.10": size}
		m.poll(v, v.last.Add(8*time.Second))
	}
	if rows := strings.Join(v.hostRows(90, 8, v.last), "\n"); !strings.Contains(rows, "2.0 MiB (+1.5)") || !strings.HasSuffix(v.taskHeading(90), "[repo_pkg]") || strings.Contains(rows, "%") {
		t.Fatal(rows)
	}
	send(deployEvent{Kind: "item", Host: 1, Outcome: "changed", RC: new(0)})
	if row := v.hostRows(79, 8, v.last)[1]; !strings.Contains(row, "item 1 · 2.0 MiB (+1.5)") {
		t.Fatal(row)
	}
	send(deployEvent{Kind: "item", Host: 1, Outcome: "changed", Item: "postgresql18 postgresql18-server patroni", RC: new(0)})
	if row := v.hostRows(160, 8, v.last)[1]; !strings.Contains(row, "2.0 MiB (+1.5) · postgresql18 postgresql18-server patroni · item 2") {
		t.Fatal(row)
	}
	send(deployEvent{Kind: "ok", Host: 1})
	if v.downloading() {
		t.Fatal("continued sampling after completion")
	}
	send(deployEvent{Kind: "task", Label: "repo_create", Action: "command"})
	send(deployEvent{Kind: "run", Host: 1})
	if v.downloading() || v.hosts[1].size != nil {
		t.Fatal("carried size into next task")
	}
}
