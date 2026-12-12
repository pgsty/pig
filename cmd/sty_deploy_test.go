package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"

	"go.yaml.in/yaml/v4"
)

func TestStyDeployProgressContracts(t *testing.T) {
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
