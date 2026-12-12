package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
		{"-vvv --no-log", "native_stdout", "Ansible log", false},
		{"--no-log", "TASK", "Ansible log", false},
		{"-vvv --progress=tui", "native_stdout", "TASK", false},
		{"-qqqq", "", "", true},
		{"-vvvv", "", "", true},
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
				if err == nil || !strings.Contains(stderr, "Ansible log:") || strings.Contains(stderr, "native_") {
					t.Fatal("missing failure log path or leaked transcript")
				}
			case "-vvv":
				config.OutputFormat = "json"
				stdout, stderr, err = captureCommandStreams(t, run)
				if err != nil || !json.Valid([]byte(stdout)) || stderr != "" || strings.Contains(stdout, "native_") || strings.Contains(stdout, ".log") {
					t.Fatal("native output escaped structured mode")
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
