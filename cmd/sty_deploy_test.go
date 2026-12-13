package cmd

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"pig/internal/config"
	"pig/internal/output"

	"github.com/spf13/pflag"
	"go.yaml.in/yaml/v4"
)

func TestStyDeployOutputLevels(t *testing.T) {
	// The fake controller provides ansible-playbook without ansible-config.
	t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "")
	oldQuiet, oldVerbose, oldNoLog := pigstyDeployQuiet, pigstyDeployVerbose, pigstyDeployNoLog
	oldMode, oldFormat := pigstyDeployProgress, config.OutputFormat
	oldHome, oldInv := config.PigstyHome, config.PigstyConfig
	oldErrors, oldUsage := pigstyDeployCmd.SilenceErrors, pigstyDeployCmd.SilenceUsage
	t.Cleanup(func() {
		pigstyDeployQuiet, pigstyDeployVerbose, pigstyDeployNoLog = oldQuiet, oldVerbose, oldNoLog
		pigstyDeployProgress, config.OutputFormat = oldMode, oldFormat
		config.PigstyHome, config.PigstyConfig = oldHome, oldInv
		pigstyDeployCmd.SilenceErrors, pigstyDeployCmd.SilenceUsage = oldErrors, oldUsage
	})
	for _, tc := range []struct {
		flags, want, omit string
		invalid           bool
	}{
		{"-qqq", "", "Ansible", false},
		{"-qq", "Ansible finished", "IDENTITY", false},
		{"-q", "IDENTITY", "TASK", false},
		{"", "TASK", "OK       host", false},
		{"-v", "OK       host", "native_", false},
		{"-vv", "native_stdout", "TASK", false},
		{"-vvv", "native_stderr", "IDENTITY", false},
		{"-vvvv", "native_stdout", "Ansible finished", false},
		{"--verbose --verbose --verbose --verbose", "native_stdout", "IDENTITY", false},
		{"-vvv --no-log", "native_stdout", "Ansible log", false},
		{"--no-log", "TASK", "Ansible log", false},
		{"-vvv --progress=tui", "native_stdout", "TASK", false},
		{"-qqqq", "", "", true},
		{"-vvvvv", "", "", true},
		{"--verbose=-1", "", "", true},
		{"--quiet=-1", "", "", true},
		{"-qv", "", "", true},
		{"-q --progress=raw", "", "", true},
	} {
		t.Run(tc.flags, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			config.PigstyHome, config.PigstyConfig = dir, filepath.Join(dir, "pigsty.yml")
			pigstyDeployProgress, config.OutputFormat = "plain", "text"
			pigstyDeployQuiet, pigstyDeployVerbose, pigstyDeployNoLog = 0, 0, false
			flags := pflag.NewFlagSet("deploy", pflag.ContinueOnError)
			for _, name := range []string{"quiet", "verbose", "progress", "no-log"} {
				f := *pigstyDeployCmd.Flags().Lookup(name)
				f.Changed = false
				flags.AddFlag(&f)
			}
			if err := flags.Parse(strings.Fields(tc.flags)); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
echo "$*" >> calls
echo native_stdout
echo native_stderr >&2
if [ -n "$PIG_DEPLOY_LABELS" ]; then
  printf '%s\n' '{"seq":1,"kind":"play","label":"IDENTITY"}' '{"seq":2,"kind":"task","label":"node-id"}' '{"seq":3,"kind":"ok","host":1}' '{"seq":4,"kind":"recap","hosts":1}' >&3
fi
exit "${PIG_TEST_EXIT:-0}"
`
			for name, body := range map[string]string{"ansible-playbook": script, "deploy.yml": "---", "pigsty.yml": "---"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0700); err != nil {
					t.Fatal(err)
				}
			}
			run := func() error { return pigstyDeployCmd.RunE(pigstyDeployCmd, nil) }
			stdout, stderr, err := captureCommandStreams(t, run)
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if tc.invalid {
				if err == nil || len(calls) > 0 {
					t.Fatalf("invalid flags started deployment: %s, %v", calls, err)
				}
				return
			}
			wantArgs := "-i " + config.PigstyConfig + " deploy.yml"
			if pigstyDeployVerbose > 0 {
				wantArgs += " -" + strings.Repeat("v", pigstyDeployVerbose)
			}
			if err != nil || string(calls) != wantArgs+"\n" || !strings.Contains(stdout+stderr, tc.want) || strings.Contains(stdout+stderr, tc.omit) {
				t.Fatalf("args=%q err=%v stdout=%q stderr=%q", calls, err, stdout, stderr)
			}
			if pigstyDeployVerbose >= 3 {
				if stdout != "native_stdout\n" || !strings.Contains(stderr, "native_stderr") || strings.Contains(stderr, "Ansible finished") {
					t.Fatalf("expected split native streams, got %q %q", stdout, stderr)
				}
			} else if stdout != "" {
				t.Fatalf("progress escaped to stdout: %q", stdout)
			}
			files, _ := filepath.Glob(filepath.Join(dir, ".pig/logs/deploy/*.log"))
			if pigstyDeployNoLog {
				if len(files) != 0 {
					t.Fatal("unexpected log file")
				}
			} else {
				if len(files) != 1 {
					t.Fatalf("files=%v", files)
				}
				body, _ := os.ReadFile(files[0])
				if !strings.Contains(string(body), "native_stdout") || !strings.Contains(string(body), "native_stderr") {
					t.Fatal("missing native output")
				}
			}
			switch tc.flags {
			case "-qqq":
				if stdout+stderr != "" {
					t.Fatalf("unexpected output: %q", stdout+stderr)
				}
				t.Setenv("PIG_TEST_EXIT", "2")
				_, stderr, err = captureCommandStreams(t, run)
				if err == nil || !strings.Contains(stderr, "Ansible log:") || strings.Contains(stderr, "native_") || strings.Contains(stderr, "observed") {
					t.Fatal("missing failure log path or leaked transcript")
				}
				t.Setenv("PIG_TEST_EXIT", "0")
			}
			for _, format := range []string{"json", "yaml"} {
				config.OutputFormat = format
				stdout, stderr, err = captureCommandStreams(t, run)
				var result struct {
					Data struct {
						Kind     string
						Services *struct{ Status string }
					}
				}
				if err != nil || stderr != "" || strings.Contains(stdout, "native_") || strings.Contains(stdout, ".log") ||
					format == "json" && !json.Valid([]byte(stdout)) || yaml.Unmarshal([]byte(stdout), &result) != nil ||
					result.Data.Kind != "pig.sty.deploy/v1" || result.Data.Services == nil || result.Data.Services.Status != "skipped" {
					t.Fatalf("%s: %v stdout=%q stderr=%q", format, err, stdout, stderr)
				}
			}
		})
	}
}

func TestStyDeployProgressContracts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANSIBLE_CALLBACK_PLUGINS", "")
	prevErrors, prevUsage := pigstyDeployCmd.SilenceErrors, pigstyDeployCmd.SilenceUsage
	originalMode, originalFormat := pigstyDeployProgress, config.OutputFormat
	home, inv := config.PigstyHome, config.PigstyConfig
	t.Cleanup(func() {
		pigstyDeployCmd.SilenceErrors, pigstyDeployCmd.SilenceUsage = prevErrors, prevUsage
		pigstyDeployProgress, config.OutputFormat = originalMode, originalFormat
		config.PigstyHome, config.PigstyConfig = home, inv
	})
	flag := pigstyDeployCmd.Flags().Lookup("progress")
	if flag == nil || flag.DefValue != "auto" {
		t.Fatal("missing --progress=auto")
	}
	for _, tc := range []struct {
		mode, format string
		fail         bool
	}{
		{"auto", "text", false}, {"raw", "text", false}, {"plain", "text", true}, {"tui", "text", false},
		{"tui", "json", false}, {"raw", "json", true}, {"plain", "yaml", false}, {"auto", "yaml", true},
		{"unknown", "json", false}, {"", "text", false},
	} {
		t.Run(tc.mode+"/"+tc.format, func(t *testing.T) {
			dir := t.TempDir()
			config.PigstyHome, config.PigstyConfig = dir, filepath.Join(dir, "pigsty.yml")
			pigstyDeployProgress, config.OutputFormat = tc.mode, tc.format
			t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
			script := `#!/bin/sh
echo run >> calls
echo secret_stdout
echo secret_stderr >&2
if [ -n "$PIG_DEPLOY_LABELS" ]; then
  printf '%s\n' '{"seq":1,"kind":"play","label":"IDENTITY"}' '{"seq":2,"kind":"recap","hosts":2}' >&3
fi
`
			if tc.fail {
				script += "exit 2\n"
			}
			for name, contents := range map[string]string{"ansible-playbook": script, "pigsty.yml": "---", "deploy.yml": "---"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0700); err != nil {
					t.Fatal(err)
				}
			}
			stdout, stderr, err := captureCommandStreams(t, func() error { return pigstyDeployCmd.RunE(pigstyDeployCmd, nil) })
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if tc.mode == "" || tc.mode == "unknown" {
				if err == nil || len(calls) != 0 {
					t.Fatalf("invalid progress started playbook: calls=%s err=%v", calls, err)
				}
				return
			}
			if string(calls) != "run\n" || (err != nil) != tc.fail {
				t.Fatalf("calls=%s err=%v", calls, err)
			}
			if tc.mode == "raw" && tc.format == "text" {
				if stdout != "secret_stdout\n" || !strings.Contains(stderr, "secret_stderr") || strings.Contains(stderr, "IDENTITY") {
					t.Fatal("raw streams changed")
				}
				return
			}
			if strings.Contains(stdout+stderr, "secret_") || strings.ContainsAny(stdout+stderr, "\x1b\r") {
				t.Fatal("transcript or terminal controls escaped")
			}
			if tc.format == "text" {
				if stdout != "" || !strings.Contains(stderr, "IDENTITY") {
					t.Fatalf("stdout=%s stderr=%s", stdout, stderr)
				}
				return
			}
			var result struct {
				Code int               `json:"code" yaml:"code"`
				Data legacyCommandData `json:"data" yaml:"data"`
			}
			if tc.format == "json" {
				err = json.Unmarshal([]byte(stdout), &result)
			} else {
				err = yaml.Unmarshal([]byte(stdout), &result)
			}
			if err != nil || stderr != "" || result.Data.Kind != "pig.sty.deploy/v1" || result.Data.CapturedOutput != "" || (result.Code == output.CodeStyDeployFailed) != tc.fail {
				t.Fatalf("invalid envelope: %v stdout=%s stderr=%s", err, stdout, stderr)
			}
		})
	}
}

func TestStyDeployStatusCLI(t *testing.T) {
	dir := t.TempDir()
	var calls, status atomic.Int32
	status.Store(200)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(status.Load()))
		fmt.Fprint(w, `{"database":"ok","token":"PRIVATE_SENTINEL"}`)
	}))
	defer srv.Close()
	const inventoryTemplate = `all:
  vars: {admin_ip: 127.0.0.1, grafana_port: %d, vmetrics_enabled: false, pg_admin_password: DBUser.DBA}
  children: {infra: {hosts: {127.0.0.1: {infra_seq: 1}}}}
`
	inv := fmt.Sprintf(inventoryTemplate, srv.Listener.Addr().(*net.TCPAddr).Port)
	projectFile(t, dir, "cluster/pigsty.yml", inv, 0600)
	projectFile(t, dir, "cluster/deploy.yml", "- hosts: infra\n", 0600)
	const start = `#!/bin/sh
printf '%s\n' '{"kind":"ok","seq":1,"host":1,"target":"127.0.0.1","direct":true}' >&3
`
	const recap = `printf '%s\n' '{"kind":"recap","seq":2,"hosts":1}' >&3
`
	projectFile(t, dir, "ansible-playbook", start+recap, 0700)
	deploy := func(exit int, flags ...string) string {
		args := []string{"-o", "json", "sty", "de", "-H", "cluster", "--no-log"}
		return projectCLI(t, dir, exit, append(args, flags...)...)
	}
	if out := deploy(0, "--plan"); !strings.Contains(out, "service status") {
		t.Fatal(out)
	}
	if out := deploy(0, "--no-status"); !strings.Contains(out, `"status":"skipped"`) {
		t.Fatal(out)
	}
	projectCLI(t, dir, 0, "sty", "de", "-H", "cluster", "--no-log", "-vvvv")
	projectCLI(t, dir, 2, "-o", "json", "sty", "status", "-H", "cluster", "bogus")
	if calls.Load() != 0 {
		t.Fatal("unexpected probe during preview, skipped checks, raw output or argument validation")
	}
	if out := deploy(0); !strings.Contains(out, `"services":{"kind":"pig.sty.verify/v1"`) || !strings.Contains(out, `"status":"passed"`) || calls.Load() != 1 {
		t.Fatal(out)
	}
	status.Store(503)
	if out := deploy(0, "-vvvv"); !strings.Contains(out, `"success":true`) || !strings.Contains(out, `"failed":1`) || !strings.Contains(out, "HTTP 503") || calls.Load() != 2 {
		t.Fatal(out)
	}
	for _, sub := range []string{"status", "verify"} {
		out := projectCLI(t, dir, 1, "-o", "json", "sty", sub, "-H", "cluster")
		if !strings.Contains(out, "HTTP 503") || !strings.Contains(out, `"status":"failed"`) {
			t.Fatal(out)
		}
	}
	if calls.Load() != 4 {
		t.Fatal(calls.Load())
	}
	projectFile(t, dir, "ansible-playbook", start, 0700)
	if out := deploy(0); !strings.Contains(out, `"status":"skipped"`) {
		t.Fatal(out)
	}
	projectFile(t, dir, "ansible-playbook", start+recap+"exit 2\n", 0700)
	deploy(1)
	if calls.Load() != 4 {
		t.Fatal("checked after failure or missing recap")
	}
	// The replacement is valid and retains the same host key. Its new
	// service port is not part of the deployment that just completed.
	projectFile(t, dir, "cluster/replacement.yml", inv, 0600)
	projectFile(t, dir, "cluster/pigsty.yml", fmt.Sprintf(inventoryTemplate, 1), 0600)
	projectFile(t, dir, "ansible-playbook", start+"/bin/mv replacement.yml pigsty.yml || exit 3\n"+recap, 0700)
	if out := deploy(0); !strings.Contains(out, `"status":"skipped"`) || !strings.Contains(out, "inventory changed") || calls.Load() != 4 {
		t.Fatal("probed a replacement inventory", out, calls.Load())
	}
}
