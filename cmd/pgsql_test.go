package cmd

import (
	"bytes"
	"encoding/json"
	"go.yaml.in/yaml/v4"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/ancs"
	"slices"
	"strings"
	"testing"
)

const opsLab = `all:
  children:
    pg-test:
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary}
        192.0.2.2: {pg_seq: 2, pg_role: replica}
      vars: {pg_cluster: pg-test, pg_users: [], pg_databases: []}
`

func TestOpsEntry(t *testing.T) {
	if os.Getenv("PIG_OPS_ENTRY") != "1" {
		return
	}
	os.Args = append([]string{"pig"}, os.Args[3:]...)
	Execute()
	os.Exit(0)
}
func runOps(t *testing.T, dir, input string, args ...string) (int, string, string) {
	t.Helper()
	proc := exec.Command(os.Args[0], append([]string{"-test.run=^TestOpsEntry$", "--"}, args...)...)
	proc.Env = cleanSubprocessEnv(t, "PIG_OPS_ENTRY=1", "HOME="+dir, "PIGSTY_CONFIG=", "PIGSTY_HOME=", "PIGSTY_INVENTORY=", "PIG_NON_INTERACTIVE=1", "TEST_PW=ops-canary", "PGPASSWORD=unrelated-canary", "PATH="+dir)
	proc.Dir = dir
	proc.Stdin = strings.NewReader(input)
	var out, diag bytes.Buffer
	proc.Stdout = &out
	proc.Stderr = &diag
	err := proc.Run()
	if err != nil && proc.ProcessState == nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String()+diag.String(), "canary") || strings.Contains(out.String()+diag.String(), "SCRAM-SHA-256$") {
		t.Fatal("sensitive output")
	}
	return proc.ProcessState.ExitCode(), out.String(), diag.String()
}
func TestPasswordEntry(t *testing.T) {
	for _, tc := range []struct {
		args string
		code int
	}{
		{"alice", 0}, {"alice -p ops-canary", 0}, {"alice -p=ops-canary", 0}, {"alice --password ops-canary", 0}, {"alice --password=-ops-canary", 0}, {"-p=ops-canary alice", 0}, {"alice --password-env TEST_PW", 0}, {"alice --password-stdin", 0}, {"alice --password-file private", 0},
		{"alice -p", 2}, {"alice -p -l", 2}, {"-p alice", 2}, {"-p ops-canary alice", 2}, {"--comment text -p ops-canary alice", 2}, {"alice -p=", 2}, {"alice -pops-canary", 2}, {"alice -qp", 2}, {"alice --password-stdin -p=ops-canary", 2}, {"alice -p ops-canary extra", 2}, {"alice -p --ops-canary", 2}, {"alice -p ops-canary --scram --plaintext", 2}, {"alice --plaintext", 2}, {"alice -p ops-canary --plaintext", 7}, {"alice --password-file public", 3}, {"alice --password-env UNKNOWN_EMPTY", 2}, {"alice --password-stdin --password-stdin", 2},
		{"alice -p --plan", 0}, {"alice --password-file missing --plan", 0}, {"alice --password-env MISSING --plan", 0}, {"alice --password-stdin --plan", 0}, {"alice -p ops-canary --plan", 0}, {"alice --password-stdin --plaintext -y", 0},
	} {
		t.Run(strings.ReplaceAll(tc.args, "ops-canary", "VALUE"), func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "inv.yml")
			if err := os.WriteFile(file, []byte(opsLab), 0600); err != nil {
				t.Fatal(err)
			}
			os.WriteFile(filepath.Join(dir, "private"), []byte("ops-canary\n"), 0600)
			os.WriteFile(filepath.Join(dir, "public"), []byte("ops-canary\n"), 0644)
			args := append([]string{"-o", "json", "pgsql", "add-user", "-l", "pg-test"}, strings.Fields(tc.args)...)
			args = append(args, "--no-apply", "--debug", "-H", dir, "-i", "inv.yml")
			code, out, diag := runOps(t, dir, "  ops-canary  \r\n", args...)
			if code != tc.code || !json.Valid([]byte(out)) {
				t.Fatalf("exit %d, output %s %s", code, out, diag)
			}
			body, _ := os.ReadFile(file)
			if code != 0 || strings.Contains(tc.args, "--plan") {
				if string(body) != opsLab {
					t.Fatal("unexpected edit")
				}
				return
			}
			var obj struct {
				All struct {
					Children map[string]struct {
						Vars struct {
							Users []map[string]any `yaml:"pg_users"`
						}
					}
				}
			}
			if yaml.Unmarshal(body, &obj) != nil {
				t.Fatal("invalid YAML")
			}
			pass := obj.All.Children["pg-test"].Vars.Users[0]["password"]
			if tc.args == "alice" {
				if pass != nil {
					t.Fatal("unexpected password")
				}
			} else if strings.Contains(tc.args, "plaintext") {
				if pass != "  ops-canary  " {
					t.Fatal("whitespace not preserved")
				}
			} else if !strings.HasPrefix(pass.(string), "SCRAM-SHA-256$") {
				t.Fatal("missing SCRAM")
			}
		})
	}
}

const opsFull = `all:
  children:
    pg-test:
      hosts:
        192.0.2.1: {pg_seq: 1, pg_role: primary}
        192.0.2.2: {pg_seq: 2, pg_role: replica}
      vars: {pg_cluster: pg-test, pg_users: [{name: alice}], pg_databases: [{name: app}]}
    infra:
      hosts: {192.0.2.3: {infra_seq: 1}, 192.0.2.4: {infra_seq: 2}}
    etcd:
      hosts: {192.0.2.1: {etcd_seq: 1}, 192.0.2.2: {etcd_seq: 2}, 192.0.2.3: {etcd_seq: 3}}
    redis-test:
      hosts:
        192.0.2.1: {redis_node: 1, redis_instances: {6379: {}, 6380: {}}}
        192.0.2.2: {redis_node: 2, redis_instances: {6379: {}, 6380: {}}}
      vars: {redis_cluster: redis-test}
    redis-meta:
      hosts: {192.0.2.3: {redis_node: 1, redis_instances: {26379: {}}}}
      vars: {redis_cluster: redis-meta, redis_mode: sentinel, redis_sentinel_monitor: [{name: example, host: 192.0.2.1}]}
`

var opsSurface = map[string]string{
	"pgsql": "list status add-user set-user del-user add-db set-db del-db add-cls add-ins del-cls del-ins set-hba set-svc set-ssh set-conf set-cert",
	"node":  "list status add del add-pkg set-hosts set-dns set-ntp set-repo set-tune set-cert",
	"infra": "list status add del set-repo set-nginx set-portal set-dns set-cert set-env set-dashboard",
	"etcd":  "list status add-cls del-cls add-ins del-ins set-conf set-cert",
	"redis": "list status add-cls del-cls add-node del-node add-ins del-ins set-conf set-exporter set-monitor set-sentinel",
}

func opsArgs(mod, act string) string {
	switch act {
	case "add-user", "add-db":
		return "other -l pg-test"
	case "set-user", "del-user":
		return "alice -l pg-test"
	case "set-db", "del-db":
		return "app -l pg-test"
	case "add-pkg":
		return "jq htop -l pg-test"
	case "set-sentinel":
		return "redis-meta"
	}
	if strings.HasSuffix(act, "-ins") {
		return map[string]string{"pgsql": "pg-test-2", "etcd": "etcd-2", "redis": "redis-test-1-6379"}[mod]
	}
	if strings.HasSuffix(act, "-node") {
		return "redis-test-1"
	}
	return map[string]string{"pgsql": "pg-test", "node": "pg-test-2", "infra": "infra-2", "etcd": "etcd", "redis": "redis-test"}[mod]
}
func TestOpsSurface(t *testing.T) {
	count := 0
	for mod, actions := range opsSurface {
		group, _, err := rootCmd.Find([]string{mod})
		if err != nil || group.Name() != mod || group.GroupID != "modules" || len(group.Commands()) != len(strings.Fields(actions)) {
			t.Fatal(mod)
		}
		for _, act := range strings.Fields(actions) {
			cmd, _, err := rootCmd.Find([]string{mod, act})
			if err != nil || cmd.Name() != act || cmd.RunE == nil || cmd.ValidArgsFunction == nil || cmd.Example == "" || cmd.Hidden {
				t.Fatal(mod, act)
			}
			if (cmd.Flag("password") != nil) != (act == "add-user") || (cmd.Flag("no-apply") != nil) != slices.Contains([]string{"add-db", "add-user", "del-db", "del-user"}, act) || (cmd.Flag("plan") != nil) != (act != "list" && act != "status") {
				t.Fatal("flags", mod, act)
			}
			checkOpsHelp(t, mod, act, ancs.FromCommand(cmd))
			for _, flag := range []string{"progress", "quiet", "verbose"} {
				if (cmd.Flags().Lookup(flag) != nil) != (act != "list" && act != "status") {
					t.Fatal("progress flag", mod, act, flag)
				}
			}
			count++
		}
	}
	if count != 59 {
		t.Fatal(count)
	}
	for _, name := range []string{"pg", "postgres", "inv", "do", "sty", "pt"} {
		cmd, _, err := rootCmd.Find([]string{name})
		if err != nil || cmd == rootCmd || cmd.Name() == "pgsql" || cmd.GroupID == "modules" {
			t.Fatal(name)
		}
	}
}
func checkOpsHelp(t *testing.T, module, action string, help *ancs.CommandSchema) {
	t.Helper()
	if len(help.Args) != 1 {
		t.Fatalf("%s: operands %+v", help.Name, help.Args)
	}
	arg := help.Args[0]
	object := strings.HasSuffix(action, "-user") || strings.HasSuffix(action, "-db")
	packages := action == "add-pkg"
	unless := ""
	if !object && !packages && action != "list" && action != "status" {
		unless = "--limit"
	}
	if arg.Required != object || arg.Variadic != packages || arg.RequiredUnless != unless {
		t.Fatalf("%s: operand %+v", help.Name, arg)
	}
	i := slices.IndexFunc(help.Flags, func(f ancs.Flag) bool { return f.Name == "limit" })
	if i < 0 || help.Flags[i].Required != (object || packages) {
		t.Errorf("%s: incorrect --limit requirement", help.Name)
	}
	required := strings.HasPrefix(action, "del") || slices.Contains([]string{
		"etcd set-conf", "etcd set-cert", "node set-ntp", "node set-repo", "node set-tune", "redis set-conf", "redis set-sentinel",
	}, module+" "+action)
	if (help.Schema.Confirm == ancs.CONFIRM_REQUIRED) != required {
		t.Errorf("%s: unexpected confirmation %s", help.Name, help.Schema.Confirm)
	}
}

func TestOpsPlans(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "inv.yml")
	os.WriteFile(file, []byte(opsFull), 0600)
	count := 0
	for mod, actions := range opsSurface {
		for _, act := range strings.Fields(actions) {
			t.Run(mod+"/"+act, func(t *testing.T) {
				prefix := []string{"-o", "json", "-i", "inv.yml", "-H", dir, mod, act}
				change := act != "list" && act != "status"
				suffix := strings.Fields(opsArgs(mod, act))
				if change {
					suffix = append(suffix, "--plan")
					count++
				} else if act == "list" {
					suffix = append(suffix, "--explain")
				} else {
					suffix = []string{"not-found"}
				}
				code, out, diag := runOps(t, dir, "", append(prefix, suffix...)...)
				var data map[string]any
				if code != 0 || json.Unmarshal([]byte(out), &data) != nil || change && (data["command"] != "pig "+mod+" "+act || data["actions"] == nil) {
					t.Fatalf("exit %d %s %s", code, out, diag)
				}
				if change {
					leaf, _, _ := rootCmd.Find([]string{mod, act})
					if leaf.Annotations["confirm"] == "required" && data["confirmation"] == nil {
						t.Fatal("required confirmation missing from plan")
					}
				}
				for _, args := range [][]string{{"--invalid-option"}, {"extra", "positions", "here"}} {
					code, out, _ := runOps(t, dir, "", append(prefix, args...)...)
					if code != 2 || !json.Valid([]byte(out)) {
						t.Fatalf("invalid request exit %d %s", code, out)
					}
				}
				if change {
					missing := strings.NewReplacer("pg-test", "missing", "infra-", "missing-", "etcd", "missing", "redis-", "missing-").Replace(opsArgs(mod, act))
					args := append(strings.Fields(missing), "--plan")
					code, out, _ := runOps(t, dir, "", append(prefix, args...)...)
					if code == 0 || !json.Valid([]byte(out)) {
						t.Fatalf("no match exit %d %s", code, out)
					}
				}
			})
		}
	}
	if count != 49 {
		t.Fatal(count)
	}
	if body, _ := os.ReadFile(file); string(body) != opsFull {
		t.Fatal("plan changed inventory")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Fatal("unexpected files")
	}
}
func TestOpsFormats(t *testing.T) {
	for _, format := range []string{"json", "json-pretty", "yaml"} {
		dir := t.TempDir()
		file := filepath.Join(dir, "inv.yml")
		os.WriteFile(file, []byte(opsFull), 0600)
		for _, tc := range []struct {
			args string
			code int
		}{{"list --explain", 0}, {"set-hba pg-test-2 --plan", 0}, {"set-hba pg-test-2 -l pg-test --plan", 2}, {"set-hba -l pg-test -l pg-test", 2}, {"set-hba pg-test -- -t bad", 2}, {"set-user alice -l pg-test --no-apply", 2}, {"set-db app -l pg-test --owner alice", 2}, {"set-user alice -l pg-test -p ops-canary", 2}, {"del-db app -l pg-test --no-apply", 7}, {"del-cls pg-test --plan -y", 2}, {"add-user other --no-apply -l pg-test", 0}, {"add-user other --no-apply -l pg-test", 9}, {"del-user other --no-apply -l pg-test -y", 0}} {
			args := append([]string{"-o", format, "-i", "inv.yml", "pgsql"}, strings.Fields(tc.args)...)
			code, out, diag := runOps(t, dir, "", args...)
			var data map[string]any
			if code != tc.code || yaml.Unmarshal([]byte(out), &data) != nil || data["api"] == nil || format != "yaml" && !json.Valid([]byte(out)) {
				t.Fatalf("%s %s exit %d %s %s", format, tc.args, code, out, diag)
			}
		}
	}
}

func TestOpsSources(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "project")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{dir, home} {
		content := opsFull
		if path == home {
			content = strings.ReplaceAll(opsFull, "pg-test", "pg-wrong")
		}
		if err := os.WriteFile(filepath.Join(path, "inv.yml"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for mod, verbs := range opsSurface {
		for _, verb := range strings.Fields(verbs) {
			cmd, _, _ := rootCmd.Find([]string{mod, verb})
			if cmd.Flags().Lookup("limit") == nil {
				t.Fatal(mod, verb)
			}
		}
		code, out, _ := runOps(t, dir, "", "__complete", mod, "list", "-H", home, "-i", "inv.yml", "")
		if code != 0 || !strings.Contains(out, ":4") || strings.Contains(out, "pg-wrong") || len(strings.Split(out, "\n")) < 3 {
			t.Fatal(mod, code, out)
		}
	}
	for _, args := range [][]string{
		{"__complete", "pgsql", "add-user", "alice", "-H", home, "-i", "inv.yml", "-l", "pg-"},
		{"__complete", "-i", "inv.yml", "-H", home, "pgsql", "set-user", "-l", "pg-test", "a"},
		{"-i", "inv.yml", "pgsql", "set-hba", "pg-test-2", "--plan", "-H", home},
		{"pgsql", "set-hba", "-l", "pg-test-2", "-H", home, "--plan", "-i", "inv.yml"},
		{"pgsql", "add-user", "other", "-l", "cls=pg-test", "-H", home, "--no-apply", "-i", "inv.yml", "-o", "json"},
	} {
		code, out, diag := runOps(t, dir, "", args...)
		if code != 0 || strings.Contains(out, "pg-wrong") || !strings.Contains(out, "pg-test") && !strings.Contains(out, "alice") && !strings.Contains(out, "192.0.2.2") {
			t.Fatal(args, code, out, diag)
		}
		if args[1] == "add-user" && (!strings.Contains(out, home) || !strings.Contains(out, filepath.Join(dir, "inv.yml")) || !strings.Contains(out, "cls=pg-test") || !strings.Contains(out, "-o json")) {
			t.Fatal("retry source", out)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "source"), []byte("#!/bin/sh\necho called >called\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("inv.yml", filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"source", "alias", "missing.yml", home, ""} {
		code, out, _ := runOps(t, dir, "", "pgsql", "add-user", "a", "-l", "pg-test", "--no-apply", "-H", home, "-i", file, "-o", "json")
		if code == 0 || !json.Valid([]byte(out)) {
			t.Fatal(file, code, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "called")); !os.IsNotExist(err) {
		t.Fatal("dynamic inventory ran")
	}
}

func TestOpsEntryGuards(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "inv.yml")
	if err := os.WriteFile(file, []byte(opsFull), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args string
		exit int
	}{
		{"pgsql set-hba -l pg-test -t x", 2}, {"pgsql set-hba pg-test -e x", 2}, {"pgsql set-hba pg-test -f -1", 2},
		{"pgsql set-hba pg-test --only=", 2}, {"pgsql set-hba pg-test -q -v", 2}, {"redis list --as=", 2},
		{"pgsql set-hba", 2}, {"pgsql set-hba pg-test --skip-tags x", 2}, {"pgsql set-db app -l pg-*", 2},
		{"pgsql del-cls pg-test-1", 2}, {"pgsql del-cls pg-test", 7}, {"pgsql set-user alice -l 192.0.2.1", 2},
		{"pgsql add-user guest -l pg-test -p --password-file missing", 2}, {"pgsql add-user guest -l pg-test --password-stdin --no-apply", 2},
		{"pgsql add-user guest -l pg-test --connlimit -2", 2}, {"pgsql add-user guest -l pg-test --roles dbrole_admin --no-apply", 7},
		{"pgsql add-user guest -l pg-test --inherit --no-apply", 7}, {"pgsql add-user guest -l pg-test --roles writer", 7},
		{"pgsql add-user dbrole_admin -l pg-test --no-apply -y", 9},
		{"pgsql add-db foo -l pg-test --extensions x,x", 2}, {"node add-pkg jq -l pg-test -f 0", 2},
		{"pgsql add-user foo -l pg-test --no-apply -f 1", 2}, {"redis del-ins 192.0.2.1:6379 --uninstall", 2},
	} {
		args := append(strings.Fields(tc.args), "-i", "inv.yml", "-o", "json")
		code, out, diag := runOps(t, dir, "one\ntwo\n", args...)
		if code != tc.exit || !json.Valid([]byte(out)) {
			t.Fatal(tc.args, code, out, diag)
		}
	}
	if data, _ := os.ReadFile(file); string(data) != opsFull {
		t.Fatal("unexpected mutation")
	}
}

// Run the real command, snapshot, preflight and receipt readers. These two
// process doubles know only the synthetic topology. No SSH is available.
func TestOpsProcessReceipts(t *testing.T) {
	const inventoryScript = `#!/bin/sh
echo 'inventory-canary' >&2
echo '{"_meta":{"hostvars":{"192.0.2.1":{"pg_seq":1,"pg_role":"primary","pg_cluster":"pg-test","pg_users":[],"pg_databases":[]},"192.0.2.2":{"pg_seq":2,"pg_role":"replica","pg_cluster":"pg-test","pg_users":[],"pg_databases":[]}}},"pg-test":{"hosts":["192.0.2.1","192.0.2.2"]}}'
`
	const playScript = `#!/bin/sh
printf 'stderr-canary\n' >&2
printf 'stdout-canary\n'
case "$*" in *canary*|*'SCRAM-SHA-256$'*) echo leak >> actions; exit 8;; esac
case "$*" in
  *--list-hosts*)
    case "$*" in *pg_service*) host=192.0.2.1;; *) host=192.0.2.2;; esac
    printf 'hosts (1):\n  %s\ntasks:\n' "$host";;
  *observe.yml*)
    case "$*" in *192.0.2.1*) host=192.0.2.1; role=primary; present=true;; *) host=192.0.2.2; role=replica; present=false;; esac
    if test -f invalid; then role=secret-canary; fi
    printf 'PIG_RECEIPT {"hosts":{"%s":1},"evidence":{"status":"healthy","role":"%s","Exists":%s,"Ready":true,"Verified":true}}\n' "$host" "$role" "$present";;
  *pg_service*)
    echo refresh >> actions
    if test "$PIG_MODULE_PROGRESS" = 1; then
      echo 'PIG_EVENT {"kind":"task","task":1,"seq":1,"tags":["pg_service","pg_service_reload"],"action":"systemd"}'
      echo 'PIG_EVENT {"kind":"ignored","task":1,"seq":2,"host":"192.0.2.1","output":"ignored-canary"}'
    fi
    printf 'PIG_RECEIPT {"hosts":{"192.0.2.1":2},"ignored":1,"events":2}\n';;
  *pgsql.yml*)
    echo initialize >> actions
    if test "$PIG_MODULE_PROGRESS" = 1; then
      echo 'PIG_EVENT {"kind":"task","task":1,"seq":1,"tags":["pg_install","pg_pkg"],"name":"task-canary","action":"package"}'
      echo 'PIG_EVENT {"kind":"run","task":1,"seq":2,"host":"192.0.2.2","message":"message-canary"}'
      echo 'PIG_EVENT {"kind":"changed","task":1,"seq":3,"host":"192.0.2.2"}'
    fi
    printf 'PIG_RECEIPT {"hosts":{"192.0.2.2":4},"events":3}\n';;
  *) exit 3;;
esac
`
	for _, format := range []string{"json", "json-pretty", "yaml", "text"} {
		dir := t.TempDir()
		for name, content := range map[string]string{"inv.yml": opsLab, "pgsql.yml": "---\n", "ansible-inventory": inventoryScript, "ansible-playbook": playScript, "roles/pgsql/templates/pg-user.sql": "SELECT 1;", "roles/pgsql/tasks/user.yml": `- name: create postgres user
  block:
    - name: apply user SQL from stdin
      tags: pg_user_create
      no_log: true
      command: {stdin: "{{ lookup('template', 'pg-user.sql') }}"}
`} {
			path := filepath.Join(dir, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			mode := os.FileMode(0600)
			if strings.HasPrefix(name, "ansible-") {
				mode = 0700
			}
			if err := os.WriteFile(path, []byte(content), mode); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"-o", format, "-H", dir, "-i", "inv.yml", "--debug", "pgsql"}
		code, out, diag := runOps(t, dir, "", append(args, "add-ins", "pg-test-2", "-v")...)
		if format == "text" {
			testModuleTextRun(t, dir, args, code, out, diag)
			continue
		}
		if strings.Contains(diag, "PIGSTY  /") || strings.Contains(diag, "$ ansible-playbook") {
			t.Fatal(diag)
		}
		var got struct {
			Success bool
			Data    struct {
				Runtime string
				Steps   []struct{ State string }
			}
			Next []struct{ Command string } `yaml:"next_actions"`
		}
		if code == 0 || yaml.Unmarshal([]byte(out), &got) != nil || got.Success || got.Data.Runtime != "partial" || len(got.Data.Steps) != 2 || got.Data.Steps[0].State != "done" || got.Data.Steps[1].State != "failed" || len(got.Next) != 1 || !strings.Contains(got.Next[0].Command, "set-svc") || format != "yaml" && !json.Valid([]byte(out)) {
			t.Fatal(format, code, out, diag)
		}
		if !strings.HasSuffix(got.Next[0].Command, "-o "+format) {
			t.Fatal("service retry changed output format", got.Next[0].Command)
		}
		if body, _ := os.ReadFile(filepath.Join(dir, "actions")); string(body) != "initialize\nrefresh\n" {
			t.Fatal("incorrect side effects", string(body))
		}
		if err := os.WriteFile(filepath.Join(dir, "invalid"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		code, out, _ = runOps(t, dir, "", append(args, "status", "pg-test-1")...)
		if code == 0 || !strings.Contains(out, "unknown") {
			t.Fatal("untrusted observation", code, out)
		}
	}
}

func testModuleTextRun(t *testing.T, dir string, args []string, code int, out, diag string) {
	t.Helper()
	for i, level := range []string{"-v", "-vv", "-vvv", "-vvvv", "-q", "-qq", "-qqq"} {
		if i != 0 {
			code, out, diag = runOps(t, dir, "", append(args, "add-ins", "pg-test-2", level, "--progress", "tui")...)
		}
		if code == 0 || !strings.Contains(out+diag, "ignored task errors") || !strings.Contains(out+diag, "set-svc") || strings.Contains(diag, "\x1b") {
			t.Fatal(level, code, out, diag)
		}
		for k, want := range map[string]bool{
			"STEP": i < 5, "TASK": i < 4, "$ ansible-playbook": i < 4,
			"pg_service_reload": i < 4, "IGNORED": i < 5, "$ ansible-inventory": i > 0 && i < 4,
			"event 3": i == 2 || i == 3, "cwd=": i == 3,
			"✓ verified": i < 4, "! stopped": i < 5, "100%": false,
		} {
			if strings.Contains(diag, k) != want {
				t.Fatalf("%s %s=%t\n%s", level, k, want, diag)
			}
		}
		if body, _ := os.ReadFile(filepath.Join(dir, "actions")); string(body) != strings.Repeat("initialize\nrefresh\n", i+1) {
			t.Fatal("display changed side effects", string(body))
		}
	}
	code, out, diag = runOps(t, dir, "", append(args, "add-ins", "pg-test-2", "--progress=plain")...)
	all := out + diag
	if code == 0 || strings.Count(diag, "PIGSTY  /") != 2 || !strings.Contains(all, "1 of 2 steps verified.") || !strings.Contains(diag, "Refresh existing services") || !strings.Contains(all, "Stopped during execution") {
		t.Fatal(code, all)
	}
	for _, noise := range []string{"Execution Plan", "/  plan", "TASK ", "$ ansible-playbook", "canary", "100%"} {
		if strings.Contains(all, noise) {
			t.Fatal(noise, all)
		}
	}
	if body, _ := os.ReadFile(filepath.Join(dir, "actions")); string(body) != strings.Repeat("initialize\nrefresh\n", 8) {
		t.Fatal("default output changed the number of runs")
	}
}

func TestOpsProgressOptions(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "inv.yml")
	if err := os.WriteFile(file, []byte(opsLab), 0600); err != nil {
		t.Fatal(err)
	}
	if code, help, _ := runOps(t, dir, "", "--help"); code != 0 || strings.Count(help, "Pigsty Module Admin Commands") != 1 {
		t.Fatal(code, help)
	}
	for _, action := range []string{"add-user", "set-svc"} {
		code, out, diag := runOps(t, dir, "", "__complete", "pgsql", action, "--progress", "")
		if code != 0 || !strings.Contains(out, "auto\ntui\nplain\n:4") {
			t.Fatal(action, code, out, diag)
		}
	}
	base := []string{"-H", dir, "-i", "inv.yml", "pgsql"}
	for _, tc := range []struct {
		args   string
		status int
		marker string
	}{
		{"set-svc pg-test --plan", 0, "pg_service_reload"},
		{"set-svc pg-test --plan -v", 0, "$ ansible-playbook"},
		{"set-svc pg-test --plan -q", 0, "· pg_service"},
		{"add-user alice -p -l pg-test --plan -vv", 0, "pg_user_validate"},
		{"add-user -vvv alice -p ops-canary -l pg-test --progress tui --plan", 0, "$ ansible-playbook"},
		{"add-user alice -l pg-test -p=ops-canary --plan -vvvv", 0, "$ ansible-playbook"},
		{"add-user alice -l pg-test --password-file missing --plan -vv --progress=plain", 0, "$ ansible-playbook"},
		{"add-user alice -l pg-test --plan -vvv -o json", 0, "json"},
		{"set-svc pg-test --progress=tui --plan -vvvv -o json", 0, "json"},
		{"add-user alice -l pg-test --plan -vv -q", 2, ""},
		{"add-user alice -l pg-test --plan -vp ops-canary", 2, ""},
		{"set-svc pg-test --plan -vvvvv", 2, ""},
		{"set-svc pg-test --plan -qqqq", 2, ""},
		{"set-svc pg-test --plan --progress=raw", 2, ""},
		{"set-svc pg-test --plan -vq", 2, ""},
		{"set-svc pg-test -o json --progress=bad", 2, "json"},
		{"add-user alice -l pg-test --no-apply -qqq", 0, "silent"},
	} {
		code, out, diag := runOps(t, dir, "", append(base, strings.Fields(tc.args)...)...)
		if code != tc.status || strings.Contains(diag, "PIGSTY  /") || strings.Contains(diag, "$ ansible") {
			t.Fatal(tc, code, out, diag)
		}
		switch tc.marker {
		case "json":
			if !json.Valid([]byte(out)) || strings.Contains(out, "· ") || strings.Contains(out, "$ ansible") {
				t.Fatal(out)
			}
		case "silent":
			if out != "" || diag != "" {
				t.Fatal(out, diag)
			}
		case "":
		default:
			if !strings.Contains(out, tc.marker) || strings.Count(out, "Execution Plan") != 1 {
				t.Fatal(tc, out, diag)
			}
		}
		if tc.marker != "silent" {
			if body, _ := os.ReadFile(file); string(body) != opsLab {
				t.Fatal("plan or argument error changed inventory")
			}
		}
	}
}

func TestOpsUnknownPlaybookStopsBeforeSave(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "roles/pgsql/tasks"), 0700); err != nil {
		t.Fatal(err)
	}
	for path, src := range map[string]string{
		"inv.yml":                    opsLab,
		"pgsql-user.yml":             "- hosts: all\n",
		"roles/pgsql/tasks/user.yml": "# stdin: not an implementation\n- shell: ops-canary\n",
		"ansible-inventory":          "#!/bin/sh\necho called > side-effect\nexit 1\n",
	} {
		mode := os.FileMode(0600)
		if path == "ansible-inventory" {
			mode = 0700
		}
		if err := os.WriteFile(filepath.Join(dir, path), []byte(src), mode); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"pgsql", "add-user", "app", "-l", "pg-test", "-i", "inv.yml", "-H", dir, "--password-file", "missing", "-o", "json", "--debug"}
	if code, out, _ := runOps(t, dir, "", append(args, "--plan")...); code != 0 || !json.Valid([]byte(out)) {
		t.Fatal("static preview should not need project tasks or a password", code)
	}
	code, out, _ := runOps(t, dir, "", append(args, "-y")...)
	if code != 4 || !json.Valid([]byte(out)) || !strings.Contains(out, "roles/pgsql/tasks/user.yml") {
		t.Fatal("expected one dependency error naming the role", code)
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "inv.yml")); err != nil || string(raw) != opsLab {
		t.Fatal("inventory modified")
	}
	if _, err := os.Stat(filepath.Join(dir, "side-effect")); !os.IsNotExist(err) {
		t.Fatal("ran Ansible before checking task compatibility")
	}
}
