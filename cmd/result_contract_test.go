package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/output"

	"go.yaml.in/yaml/v4"
)

var resultFormats = []string{"text", "json", "json-pretty", "yaml"}

// PIG-owned machine output must contain one Result. Native text commands
// keep the child process's own success criteria and exit status.
func checkResult(t *testing.T, format, raw string, code int) output.Result {
	t.Helper()
	var result output.Result
	decode := json.Unmarshal
	if format == "yaml" {
		decode = yaml.Unmarshal
	}
	if err := decode([]byte(raw), &result); err != nil || result.API != output.APIVersion || result.Code != code || result.Success != (code == 0) {
		t.Fatalf("%s: want code %d, got %s (%v)", format, code, raw, err)
	}
	return result
}

func TestPgPromoteCancellationPrintedOnce(t *testing.T) {
	for _, input := range []string{"no\n", ""} {
		dir := t.TempDir()
		out, diagnostic := projectCLIStreams(t, dir, 1, input, "pg", "promote", "-D", dir)
		if out != "" || strings.Count(diagnostic, "Continue with") != 1 || strings.Count(diagnostic, "cancelled") != 1 ||
			strings.Contains(diagnostic, "Usage:") || strings.Contains(diagnostic, "command execution failed") {
			t.Fatalf("input=%q stdout=%q stderr=%q", input, out, diagnostic)
		}
	}
}

func fakeControl(t *testing.T, dir string, exit string) {
	t.Helper()
	projectFile(t, dir, "PG_VERSION", "18\n", 0600)
	projectFile(t, dir, "pgsql-18/extension/example.control", "", 0600)
	projectFile(t, dir, "pgsql-18/pg_config", "#!/bin/sh\necho 'VERSION = PostgreSQL 18.1'\nfor k in BINDIR PKGLIBDIR SHAREDIR; do echo \"$k = $HOME/pgsql-18\"; done\n", 0700)
	projectFile(t, dir, "pgsql-18/postgres", "#!/bin/sh\nexit 99\n", 0700)
	projectFile(t, dir, "pgsql-18/pg_ctl", "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$HOME/trace\"\necho native-control\nexit "+exit+"\n", 0700)
	for _, name := range []string{"sh", "test", "cat"} {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(path, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPgTextStartDoesNotPollAfterPgCtlSuccess(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	fakeControl(t, dir, "0")
	got := projectCLI(t, dir, 0, "pg", "start", "-D", dir, "-U", dbsu.Username, "-t", "14", "-O", "-p 5438")
	trace, err := os.ReadFile(filepath.Join(dir, "trace"))
	if got != "native-control\n" || err != nil || string(trace) != "start -D "+dir+" -l /tmp/pig-pg-start.log -w -t 14 -o -p 5438\n" {
		t.Fatalf("start: output %q, calls %q, %v", got, trace, err)
	}
}

func TestPgStoppedAcrossFormats(t *testing.T) {
	dbsu, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"promote", "reload", "restart", "stop"} {
		for _, format := range resultFormats {
			t.Run(action+"/"+format, func(t *testing.T) {
				dir := t.TempDir()
				fakeControl(t, dir, "37")
				args := []string{"-o", format, "pg", action, "-D", dir, "-U", dbsu.Username}
				if action == "promote" {
					args = append(args, "--yes")
				}
				code := output.CodePgNotRunning
				if action == "stop" {
					code = 0
				}
				exit := output.ExitCode(code)
				native := format == "text" && (action == "reload" || action == "promote")
				if native {
					exit = 37
				} else if format == "text" && action == "restart" {
					exit = 1
				}
				got := projectCLI(t, dir, exit, args...)
				trace, err := os.ReadFile(filepath.Join(dir, "trace"))
				if native {
					if got != "native-control\n" || err != nil || !strings.HasPrefix(string(trace), action+" -D "+dir) || strings.Count(string(trace), "\n") != 1 {
						t.Fatalf("native control: %q, %q, %v", got, trace, err)
					}
				} else if !os.IsNotExist(err) {
					t.Fatalf("unexpected pg_ctl invocation: %q", trace)
				}
				if format != "text" {
					checkResult(t, format, got, code)
				}
			})
		}
	}
}
