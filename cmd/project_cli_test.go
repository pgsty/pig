package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pig/cli/ext"
	"pig/internal/output"
)

// Exercise Cobra, source selection and the real exit code in a fresh process.
// Only explicitly installed fakes are on PATH.
func TestProjectCommandProcess(t *testing.T) {
	if os.Getenv("PIG_TEST_PROJECT_CLI") != "1" {
		return
	}
	// PostgreSQL discovery also searches absolute paths outside PATH. Never
	// select an installed server when a test exercises a native control command.
	paths := []string{filepath.Join(os.Getenv("HOME"), "pgsql-%s", "pg_config")}
	ext.PostgresElSearchPath, ext.PostgresDEBSearchPath, ext.PostgresMACSearchPath = paths, paths, paths
	os.Args = append([]string{"pig"}, os.Args[3:]...)
	Execute()
	os.Exit(0)
}

func projectCLI(t *testing.T, dir string, exit int, args ...string) string {
	t.Helper()
	out, _ := projectCLIStreams(t, dir, exit, "yes\n", args...)
	return out
}

func projectTestCommand(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestProjectCommandProcess$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = cleanSubprocessEnv(t, "PIG_TEST_PROJECT_CLI=1", "PATH="+dir, "HOME="+dir, "PWD="+dir,
		"PIGSTY_CONFIG=", "PIGSTY_HOME=", "PIGSTY_INVENTORY=", "PIG_NON_INTERACTIVE=1", "PIG_NO_SUDO=1")
	return cmd
}

func projectCLIStreams(t *testing.T, dir string, exit int, input string, args ...string) (string, string) {
	t.Helper()
	cmd := projectTestCommand(t, dir, args...)
	cmd.Stdin = strings.NewReader(input)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit || strings.Contains(string(out)+stderr.String(), "PRIVATE_SENTINEL") {
		t.Fatalf("pig %v: want exit %d, got %v\nstdout: %s\nstderr: %s", args, exit, err, out, stderr.String())
	}
	if exit == 2 && strings.Contains(string(out)+stderr.String(), "Usage:") {
		t.Fatalf("unexpected help page for %v", args)
	}
	if len(args) > 1 && args[1] == "json" && !json.Valid(out) {
		t.Fatalf("expected one JSON value: %s", out)
	}
	return string(out), stderr.String()
}

func projectFile(t *testing.T, dir, name, body string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func TestRemovalCLI(t *testing.T) {
	for _, tc := range []struct {
		name, args, action string
		calls              int
	}{
		{"pg-rm", "pg-test 192.0.2.1", "192.0.2.1,&pg-test", 1},
		{"pgsql-rm", "pg-test --uninstall", "pg_rm_pkg=true", 1},
		{"redis-rm", "192.0.2.1 6379 6380", "redis_port=6380", 2},
		{"node-rm", "~^pg-(test|dev)[0-9]+$", "~^pg-(test|dev)[0-9]+$", 1},
		{"node-rm", "pg-test 192.0.2.1", "pg-test,192.0.2.1", 1},
		{"pgmon-rm", "pg-test", "/infra/targets/pgrds/pg-test.yml", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			projectFile(t, dir, "project/pigsty.yml", "all: {}\n", 0600)
			for _, tool := range []string{"ansible-playbook", "ansible"} {
				projectFile(t, dir, tool, "#!/bin/sh\necho \"$*\" >> \"$HOME/ran\"\necho PRIVATE_SENTINEL\necho PRIVATE_SENTINEL >&2\n", 0700)
			}
			args := append([]string{"-o", "json", "do", tc.name, "-H", "project"}, strings.Fields(tc.args)...)
			plan := projectCLI(t, dir, 0, append(args, "--plan")...)
			var p struct {
				Actions      []struct{ Description string }
				Confirmation string
			}
			if err := json.Unmarshal([]byte(plan), &p); err != nil || p.Confirmation != "required" || len(p.Actions) != tc.calls || !strings.Contains(p.Actions[tc.calls-1].Description, tc.action) {
				t.Fatal(plan)
			}
			for _, action := range p.Actions {
				if !strings.Contains(action.Description, " -i ") || !strings.Contains(action.Description, "project/pigsty.yml") {
					t.Fatal(plan)
				}
			}
			projectCLI(t, dir, 2, append(args, "--plan", "-y")...)
			projectCLI(t, dir, 7, args...)
			projectCLI(t, dir, 7, args[2:]...)
			record := filepath.Join(dir, "ran")
			if _, err := os.Stat(record); !os.IsNotExist(err) {
				t.Fatal("preview or refusal started Ansible")
			}
			if _, err := os.Stat(filepath.Join(dir, ".pig")); !os.IsNotExist(err) {
				t.Fatal("preview or refusal wrote config")
			}
			projectCLI(t, dir, 0, append(args, "-y")...)
			calls, err := os.ReadFile(record)
			if err != nil || strings.Count(string(calls), "\n") != tc.calls || !strings.Contains(string(calls), tc.action) || !strings.Contains(string(calls), "project/pigsty.yml") {
				t.Fatalf("calls=%s err=%v", calls, err)
			}
		})
	}
	for _, bad := range []string{"node-rm @file", "node-rm a,,b", "pgsql-rm all", "redis-rm 192.0.2.1 1", "pgmon-rm ../x", "pgsql-rm pg-test --inventory="} {
		projectCLI(t, t.TempDir(), 2, append([]string{"-o", "json", "do"}, strings.Fields(bad)...)...)
	}
}

func TestInventoryDescCLI(t *testing.T) {
	dir := t.TempDir()
	projectFile(t, dir, "cluster/pigsty.yml", `all:
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
    etcd: {hosts: {192.0.2.1: {etcd_seq: 2}}}
    minio: {hosts: {192.0.2.1: {minio_seq: 3}}, vars: {minio_cluster: minio}}
    pg-main:
      vars: {pg_cluster: pg-meta, pg_admin_password: PRIVATE_SENTINEL}
      hosts: {192.0.2.1: {pg_seq: 1, pg_role: primary}, 10.10.10.21: {pg_seq: 2, pg_role: replica}}
`, 0600)
	for _, empty := range []string{"--inventory=", "--home="} {
		projectCLI(t, dir, 2, "-o", "json", "inv", "desc", empty)
	}
	out := projectCLI(t, dir, 0, "-o", "json", "inv", "desc", "-H", "cluster")
	var r struct {
		Data struct {
			HostCount int `json:"host_count"`
			Draft     bool
			Groups    []json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(out), &r); err != nil || !r.Data.Draft || r.Data.HostCount != 2 || len(r.Data.Groups) != 4 || !strings.Contains(out, "primary") {
		t.Fatal(out)
	}
	for _, s := range []string{out, projectCLI(t, dir, 0, "-o", "yaml", "inv", "desc", "-H", "cluster")} {
		if !strings.Contains(s, "pg-main") || !strings.Contains(s, "replica") || !strings.Contains(s, "example_hosts") || strings.Contains(s, "pg-meta") {
			t.Fatal(s)
		}
	}
	plain := projectCLI(t, dir, 0, "inv", "desc", "-H", "cluster")
	table := strings.Join(strings.Fields(plain), " ")
	if !strings.Contains(table, "│ NODE PGSQL INFRA ETCD MINIO │") ||
		!strings.Contains(table, "│ 192.0.2.1 pg-meta-1 (primary) infra-1 etcd-2 minio-3 │") ||
		!strings.Contains(table, "│ 10.10.10.21 pg-meta-2 (replica) - - - │") ||
		strings.Count(plain, "192.0.2.1") != 1 || !strings.Contains(plain, "Draft · 1 example host address") ||
		strings.Contains(plain, "Review before deployment") || strings.Contains(plain, "\x1b") {
		t.Fatal(plain)
	}
	var large strings.Builder
	large.WriteString("all:\n  children:\n")
	for i := 1; i <= 13; i++ {
		fmt.Fprintf(&large, "    group%d: {hosts: {192.0.2.%d: {}}}\n", i, i)
	}
	projectFile(t, dir, "large.yml", large.String(), 0600)
	if out := projectCLI(t, dir, 0, "inv", "desc", "-i", "large.yml"); strings.Count(out, "192.0.2.") != 13 ||
		!strings.Contains(out, "192.0.2.13") || strings.Index(out, "192.0.2.9") > strings.Index(out, "192.0.2.10") {
		t.Fatal(out)
	}
	if out := projectCLI(t, dir, 0, "-o", "json", "inv", "desc", "-i", "large.yml"); !strings.Contains(out, "group13") {
		t.Fatal(out)
	}
	projectFile(t, dir, "dynamic", "#/bin/sh\ntouch ran\n", 0700)
	projectCLI(t, dir, 2, "-o", "json", "inv", "desc", "-i", filepath.Join(dir, "dynamic"))
	if _, err := os.Stat(filepath.Join(dir, ".pig")); !os.IsNotExist(err) {
		t.Fatal("desc created config")
	}
}

func TestTemplateAndDeploymentCLI(t *testing.T) {
	dir := t.TempDir()
	inv := `all:
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
    app: {hosts: {192.0.2.2: {}}}
  vars: {pg_version: 17, note: PRIVATE_SENTINEL}
`
	projectFile(t, dir, "project/pigsty.yml", inv, 0600)
	projectFile(t, dir, "project/conf/ha/trio.yml", strings.NewReplacer("192.0.2.1", "10.10.10.10", "192.0.2.2", "10.10.10.11").Replace(inv), 0600)
	projectFile(t, dir, "project/infra.yml", "- hosts: localhost\n- hosts: infra\n", 0600)
	projectFile(t, dir, "project/install.yml", "- hosts: all\n", 0600)
	projectFile(t, dir, "project/dynamic", "#!/bin/sh\necho bad > ran\n", 0700)
	projectFile(t, dir, "ansible-playbook", `#!/bin/sh
echo "$*" >> "$HOME/ran"
echo PRIVATE_SENTINEL
printf '%s\n' '{"kind":"recap","seq":1,"hosts":2}' >&3
`, 0700)
	if out := projectCLI(t, dir, 0, "-o", "json", "sty", "template", "trio", "--pg", "17", "-H", "project"); !strings.Contains(out, "ha/trio") || !strings.Contains(out, `"ip_slots":2`) {
		t.Fatal(out)
	}
	projectCLI(t, dir, 2, "-o", "json", "sty", "template", "--pg=", "-H", "project")
	base := []string{"-o", "json", "sty", "deploy", "-H", "project"}
	call := func(exit int, args ...string) string { return projectCLI(t, dir, exit, append(base, args...)...) }
	if out := call(0, "--plan"); !strings.Contains(out, "install.yml") || !strings.Contains(out, "2 hosts") {
		t.Fatal(out)
	}
	if out := call(0, "--plan", "--playbook", "infra.yml", "-v"); !strings.Contains(out, "infra.yml -v") || !strings.Contains(out, "1 host + localhost") || strings.Contains(out, "install.yml") {
		t.Fatal(out)
	}
	if out := call(0, "--plan", "-i", filepath.Join(dir, "project/dynamic")); !strings.Contains(out, "deferred") {
		t.Fatal(out)
	}
	call(6, "--plan", "--playbook", "slim.yml")
	call(6, "--plan", "--playbook", "deploy.yml")
	call(2, "--playbook", "../infra.yml")
	call(2, "--playbook=")
	call(2, "--inventory=")
	if err := os.Mkdir(filepath.Join(dir, "project/deploy.yml"), 0700); err != nil {
		t.Fatal(err)
	}
	call(6, "--plan")
	for _, file := range []string{"ran", "project/ran", ".pig"} {
		if _, err := os.Stat(filepath.Join(dir, file)); !os.IsNotExist(err) {
			t.Fatal("preview wrote", file)
		}
	}
	call(0, "--playbook", "infra.yml", "-v", "--no-log")
	if b, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || strings.Count(string(b), "\n") != 1 || !strings.HasSuffix(string(b), "project/pigsty.yml infra.yml -v\n") {
		t.Fatalf("wrong invocation: %s %v", b, err)
	}
}

func TestEmptyDeploymentCLI(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"pigsty.yml", "deploy.yml"} {
		projectFile(t, dir, "project/"+name, "---\n", 0600)
	}
	projectFile(t, dir, "ansible-playbook", `#!/bin/sh
echo run >> "$HOME/ran"
printf '%s\n' '{"kind":"recap","seq":1,"hosts":0}' >&3
`, 0700)
	for _, mode := range []string{"plain", "raw"} {
		for _, format := range []string{"text", "json", "yaml"} {
			s := projectCLI(t, dir, 1, "-o", format, "sty", "deploy", "--no-log", "-H", "project", "--progress", mode)
			if format != "text" && !strings.Contains(s, "200818") {
				t.Fatal(s)
			}
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "ran")); err != nil || strings.Count(string(b), "run") != 6 {
		t.Fatal("unexpected retry", string(b))
	}
}

func TestProjectSelectionAndOverwriteCLI(t *testing.T) {
	dir := t.TempDir()
	for _, tool := range []string{"dpkg", "apt", "apt-get", "dnf", "rpm"} {
		projectFile(t, dir, tool, "#!/bin/sh\nexit 0\n", 0700)
	}
	projectFile(t, dir, "custom home/conf/meta.yml", "all:\n  children: {}\n  hosts: {10.10.10.10: {}}\n  vars: {admin_ip: 10.10.10.10, region: default, pg_version: 18}\n", 0600)
	projectFile(t, dir, "custom home/ansible.cfg", "[defaults]\ninventory=pigsty.yml\n", 0600)
	for _, name := range []string{"pigsty.yml", "candidate.yml"} {
		projectFile(t, dir, "custom home/"+name, "all: {vars: {key: PRIVATE_SENTINEL}}\n", 0600)
		args := []string{"-o", "json", "sty", "conf", "-H", "custom home", "--pg", "17", "--skip", "-r", "default"}
		if name != "pigsty.yml" {
			args = append(args, "-O", name)
		}
		projectCLI(t, dir, 7, args...)
		projectCLI(t, dir, 7, args[2:]...)
		path := filepath.Join(dir, "custom home", name)
		if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), "PRIVATE_SENTINEL") {
			t.Fatal("existing output touched")
		}
		s := projectCLI(t, dir, 0, append(args, "--force")...)
		if !strings.Contains(s, " -H '") || strings.Contains(s, "pig sty deploy") || !strings.Contains(s, `"draft":true`) {
			t.Fatal(s)
		}
		if name != "pigsty.yml" && (!strings.Contains(s, "pig inv diff") || !strings.Contains(s, "candidate.yml'")) {
			t.Fatal(s)
		}
	}
	projectCLI(t, dir, 2, "-o", "json", "sty", "init", "-H", "custom home", "-p", "other")
	for _, flag := range []string{"-O=", "--output-file="} {
		projectCLI(t, dir, 2, "-o", "json", "sty", "conf", "-H", "custom home", "-r", "default", flag)
	}
	t.Setenv("SUDO_UID", "1000")
	if bootstrapProjectHome("/root/pigsty", false) != "" || bootstrapProjectHome(dir, true) != dir {
		t.Fatal("bootstrap changed projects under sudo")
	}
	for _, args := range [][]string{{"sty", "boot", "--"}, {"-H", "relative", "sty", "boot"}, {"sty", "boot", "--home=~/pg"}} {
		next := bootstrapHomeArgs(args, dir)
		if next[len(next)-1] != "--home="+dir || next[len(next)-2] == "--" {
			t.Fatal(next)
		}
	}
}

func TestVerifyProjectCLI(t *testing.T) {
	dir := t.TempDir()
	var status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, `{"database":"ok","error":"PRIVATE_SENTINEL"}`)
	}))
	defer srv.Close()
	projectFile(t, dir, "my project/candidate.yml", fmt.Sprintf(`all:
  vars: {admin_ip: 127.0.0.1, vmetrics_enabled: false, grafana_port: %d}
  children: {infra: {hosts: {127.0.0.1: {infra_seq: 1}}}}
`, srv.Listener.Addr().(*net.TCPAddr).Port), 0600)
	projectFile(t, dir, "my project/deploy.yml", "- hosts: infra\n", 0600)
	projectFile(t, dir, "ansible-playbook", `#!/bin/sh
printf '%s\n' '{"kind":"recap","seq":1,"hosts":1}' >&3
`, 0700)
	args := []string{"-H", "my project", "-i", filepath.Join(dir, "my project/candidate.yml")}
	out := projectCLI(t, dir, 0, append([]string{"-o", "json", "sty", "deploy", "--no-log"}, args...)...)
	if !strings.Contains(out, "pig sty status -H '") || !strings.Contains(out, " -i '") || !strings.Contains(out, "candidate.yml'") {
		t.Fatal(out)
	}
	for _, f := range []string{"json", "yaml", "text"} {
		cmd := append([]string{"-o", f, "sty", "verify"}, args...)
		status.Store(200)
		if s := projectCLI(t, dir, 0, cmd...); !strings.Contains(s, "grafana") || f == "text" && strings.Contains(s, "disabled") {
			t.Fatal(s)
		}
		status.Store(503)
		if s := projectCLI(t, dir, 1, cmd...); !strings.Contains(s, "HTTP 503") {
			t.Fatal(s)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, ".pig")); !os.IsNotExist(err) {
		t.Fatal("unwanted local state")
	}
}

func TestProjectArgumentDiagnostics(t *testing.T) {
	for _, tc := range []struct{ args, hint string }{
		{"sty conf --pg 17 -v 18", "choose either --pg or --version"},
		{"sty conf --skip --ip 192.0.2.10", "choose either --skip or --ip"},
		{"sty boot -m -r china", "choose either --mirror or --region"},
		{"sty deploy --home= --plan", "--home must not be empty"},
		{"inv desc PRIVATE_SENTINEL/", "pig inventory desc"},
		{"do node-rm --plan", "pig do node-rm"},
	} {
		dir := t.TempDir()
		args := strings.Fields(tc.args)
		out := projectCLI(t, dir, 2, append([]string{"-o", "json"}, args...)...)
		if !strings.Contains(out, tc.hint) {
			t.Fatal(out)
		}
		projectCLI(t, dir, 2, args...)
	}
}

func TestProjectRejectsEmptyTargetsAndUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	const uri = "postgresql://PRIVATE_SENTINEL@invalid/db"
	for _, args := range [][]string{
		{"inv", "edit", "--inventory=", "vars", "--from", "-"},
		{"inv", "edit", "--home= ", "vars", "--from", "-"},
		{"inv", "edit", "", "--from", "-"},
		{"sty", "deploy", "-i", " \t"},
		{"sty", "check", "-H", " "},
		{"sty", "get", "--dir="}, {"sty", "get", " "}, {"sty", "list", ""},
		{"sty", "init", " "}, {"sty", "get", "--dir", uri}, {"sty", "get", "-v", uri},
		{"inv", "edit", "vars", "--from", uri},
		{"inv", "c", "init", "--database=", "--plan"},
		{"inv", "c", "load", "-d", " ", "--yes"},
		{"inv", "c", "load", "", "--plan"},
		{"inv", "c", "dump", uri},
		{"inv", "info", "-i", uri}, {"inv", "v", uri}, {"inv", "ls", "-i", uri},
		{"sty", "check", "-i", uri}, {"inv", "df", uri},
	} {
		projectCLI(t, dir, 2, append([]string{"-o", "json"}, args...)...)
	}
}

func TestLocalProjectCompletion(t *testing.T) {
	dir := t.TempDir()
	const body = `all:
  vars: {admin_ip: 192.0.2.1, pg_admin_password: PRIVATE_SENTINEL, ports: {1: {}, "1": {}, other: {}}}
  children:
    db:
      vars: {pg_cluster: pg-meta}
      hosts: {192.0.2.1: {pg_seq: 1, pg_role: primary}}
`
	projectFile(t, dir, "my project/conf/meta.yml", body, 0600)
	projectFile(t, dir, "selected.yml", body, 0600)
	projectFile(t, dir, "dynamic.sh", "#!/bin/sh\necho PRIVATE_SENTINEL > ran\n", 0700)
	got := projectCLI(t, dir, 0, "__complete", "inv", "edit", "-i", "selected.yml", "vars.ports.")
	if !strings.Contains(got, "vars.ports.other\n") || strings.Contains(got, "vars.ports.1\n") {
		t.Fatalf("unexpected completion for typed keys: %s", got)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"sty", "conf", "-H", "my project", "me"}, "meta"},
		{[]string{"sty", "setup", "--path", "my project", "me"}, "meta"},
		{[]string{"inv", "d", "-i", "selected.yml", "pg-"}, "pg-meta"},
		{[]string{"inv", "d", "-i", "dynamic.sh", "PG"}, "PGSQL"},
		{[]string{"inv", "e", "-i", "selected.yml", "db.v"}, "db.vars"},
		{[]string{"inv", "e", "-i", "selected.yml", "vars.admin"}, "vars.admin_ip"},
	} {
		got := projectCLI(t, dir, 0, append([]string{"__complete"}, tc.args...)...)
		if !strings.Contains(got, tc.want+"\n") {
			t.Fatalf("%v: %q", tc.args, got)
		}
	}
	for _, name := range []string{".pig", "ran"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Fatalf("completion created %s", name)
		}
	}
	if got, errOut := projectCLIStreams(t, dir, 2, "", "inv", "d", "pg-mtea", "-i", "selected.yml"); !strings.Contains(got+errOut, "did you mean pg-meta?") {
		t.Fatal(got, errOut)
	}
}

// Both CLI processes must have read the original revision before either can
// receive its replacement. Wait for their private copies, not a fixed delay.
func TestConcurrentInventoryEditsCLI(t *testing.T) {
	dir := t.TempDir()
	const file = "pigsty.yml"
	projectFile(t, dir, file, "all:\n  vars:\n    admin_ip: 192.0.2.1\n    first: 0\n    second: 0\n  children: {}\n", 0600)
	var children [2]*exec.Cmd
	var inputs [2]io.WriteCloser
	var results [2]bytes.Buffer
	keys := []string{"first", "second"}
	for i, key := range keys {
		cmd := projectTestCommand(t, dir, "-o", "json", "inv", "edit", "vars."+key, "--from", "-", "-i", file)
		cmd.Env = append(cmd.Env, "TMPDIR="+dir)
		cmd.Stdout = &results[i]
		pipe, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		children[i], inputs[i] = cmd, pipe
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				pipe.Close()
				_ = cmd.Wait()
			}
		})
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		matches, err := filepath.Glob(filepath.Join(dir, "pig-sty-edit-*", "fragment.yml"))
		if err != nil {
			t.Fatal(err)
		}
		if len(matches) == len(keys) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("editors did not open the original inventory")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for _, input := range inputs {
		if _, err := io.WriteString(input, "1\n"); err != nil {
			t.Fatal(err)
		}
		if err := input.Close(); err != nil {
			t.Fatal(err)
		}
	}
	winner := ""
	for i, cmd := range children {
		err := cmd.Wait()
		var result struct {
			Success bool
			Code    int
		}
		if parseErr := json.Unmarshal(results[i].Bytes(), &result); parseErr != nil {
			t.Fatalf("editor %d: %v, %v", i, err, parseErr)
		}
		if err == nil && result.Success && winner == "" {
			winner = keys[i]
		} else if err == nil || result.Success || result.Code != output.CodeInventoryEditConflict {
			t.Fatalf("editor %d: expected one success and one conflict, got %+v", i, result)
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil || winner == "" || !strings.Contains(string(body), winner+": 1") {
		t.Fatal("acknowledged change missing")
	}
}
