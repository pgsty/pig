package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise Cobra, source selection and the real exit code in a fresh process.
// Only explicitly installed fakes are on PATH.
func TestProjectCommandProcess(t *testing.T) {
	if os.Getenv("PIG_TEST_PROJECT_CLI") != "1" {
		return
	}
	os.Args = append([]string{"pig"}, os.Args[3:]...)
	Execute()
	os.Exit(0)
}

func projectCLI(t *testing.T, dir string, exit int, args ...string) string {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestProjectCommandProcess$", "--"}, args...)...)
	cmd.Dir = dir
	cmd.Env = cleanSubprocessEnv(t, "PIG_TEST_PROJECT_CLI=1", "PATH="+dir, "HOME="+dir, "PWD="+dir,
		"PIGSTY_CONFIG=", "PIGSTY_HOME=", "PIGSTY_INVENTORY=", "PIG_NON_INTERACTIVE=1", "PIG_NO_SUDO=1")
	cmd.Stdin = strings.NewReader("yes\n")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit || strings.Contains(string(out)+stderr.String(), "PRIVATE_SENTINEL") {
		t.Fatalf("pig %v: want exit %d, got %v\nstdout: %s\nstderr: %s", args, exit, err, out, stderr.String())
	}
	if len(args) > 1 && args[1] == "json" && !json.Valid(out) {
		t.Fatalf("expected one JSON value: %s", out)
	}
	return string(out)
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
