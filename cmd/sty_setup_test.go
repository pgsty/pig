package cmd

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/output"
)

func TestStySetupGrammar(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"sty", "setup"})
	if err != nil || cmd != pigstySetupCmd || cmd.Use != "setup [CONF [IP...]]" || cmd.Annotations["confirm"] != "required" {
		t.Fatalf("setup registration: %v, %v", cmd, err)
	}
	for name, want := range map[string][2]string{
		"path": {"p", ""}, "dir": {"d", "/tmp"}, "version": {"v", ""}, "pg": {"V", ""},
		"domain": {"", "i.pigsty"}, "port": {"", ""}, "generate": {"g", "true"}, "keep": {"k", "false"},
		"mirror": {"m", "false"}, "skip": {"s", "false"}, "proxy": {"x", "false"}, "force": {"f", "false"},
		"progress": {"", "auto"}, "yes": {"y", "false"}, "plan": {"", "false"}, "accept-eula": {"", "false"}, "non-interactive": {"n", "false"},
	} {
		f := cmd.Flags().Lookup(name)
		if f == nil || f.Shorthand != want[0] || f.DefValue != want[1] {
			t.Errorf("%s: got %v, expected %v", name, f, want)
		}
	}
	for _, name := range []string{"conf", "ip", "output-file", "release", "pg-version", "region", "offline", "pkg", "source"} {
		if cmd.Flags().Lookup(name) != nil {
			t.Errorf("unexpected --%s", name)
		}
	}
	if !commandSkipsEnvironment(cmd) || !commandAvoidsPersistentConfig(cmd) {
		t.Error("setup preview must avoid probes and persistent configuration")
	}
	if f := pigstyConfCmd.Flags().Lookup("generate"); f == nil || f.DefValue != "false" {
		t.Error("standalone conf defaults changed")
	}
}

// Isolate Cobra and Viper state per invocation, and check the actual exit
// status rather than the error returned by a command's RunE closure.
func TestStySetupCLI(t *testing.T) {
	const marker = "PIG_TEST_SETUP_CLI"
	if os.Getenv(marker) == "1" {
		os.Args = append([]string{"pig"}, os.Args[3:]...)
		Execute()
		os.Exit(0)
	}
	for _, tc := range []struct {
		name, args, home, source string
		exit                     int
		want                     string
	}{
		{"default", "sty setup --plan", "", "", 0, "pigsty"},
		{"environment", "sty setup --plan", "env", "", 0, "env"},
		{"config", "sty setup --plan", "", "", 0, "configured"},
		{"explicit", "sty setup rich -v 4.6.0 --pg 17 --domain lab.example -d cache -p selected --plan", "env", "", 0, "selected"},
		{"same", "-H ./one sty setup -p one --plan", "", "", 0, "one"},
		{"conflict", "-H one sty setup -p two --plan", "", "", 2, ""},
		{"inherited inventory", "-i other.yml sty setup --plan", "", "", 2, ""},
		{"inventory", "sty setup --inventory=other.yml --plan", "", "", 2, ""},
		{"output file", "sty setup -O other.yml --plan", "", "", 2, ""},
		{"plan with yes", "sty setup --plan -y", "", "", 2, ""},
		{"missing confirmation", "sty setup -n", "", "", 7, ""},
		{"wrong source", "sty setup --plan", "", "private-source.yml", 9, ""},
		{"empty path", "sty setup --path= --plan", "env", "", 2, ""},
		{"empty home", "sty setup --home= --plan", "env", "", 2, ""},
		{"empty version", "sty setup --version= --plan", "", "", 2, ""},
		{"empty pg", "sty setup --pg= --plan", "", "", 2, ""},
		{"bad progress", "sty setup --progress=raw --plan", "", "", 2, ""},
		{"tui plan", "sty setup --progress=tui --plan", "", "", 0, "pigsty"},
		{"bad port", "sty setup --port 65536 --plan", "", "", 2, ""},
		{"bad version", "sty setup -v 4..6 --plan", "", "", 2, ""},
		{"bad pg", "sty setup --pg 99 --plan", "", "", 2, ""},
		{"skip with address", "sty setup meta 10.0.0.1 -s --plan", "", "", 2, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.name == "config" || tc.home != "" {
				if err := os.Mkdir(filepath.Join(dir, ".pig"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, ".pig", "config.yml"), []byte("home: configured\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			args := append([]string{"-test.run=^TestStySetupCLI$", "--", "-o", "json"}, strings.Fields(tc.args)...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Dir = dir
			cmd.Env = cleanSubprocessEnv(t, marker+"=1", "PATH="+dir, "HOME="+dir, "PWD="+dir, "PIGSTY_CONFIG=",
				"PIGSTY_HOME="+tc.home, "PIGSTY_INVENTORY="+tc.source, "PIG_NON_INTERACTIVE=1", "PIG_NO_SUDO=1")
			raw, err := cmd.Output()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || !json.Valid(raw) || strings.Contains(string(raw), "private-source") {
				t.Fatalf("expected one result and exit %d, got %s, %v", tc.exit, raw, err)
			}
			if tc.exit == 0 {
				var plan output.Plan
				if err := json.Unmarshal(raw, &plan); err != nil || plan.Command != "pig sty setup" || len(plan.Affects) < 2 ||
					filepath.Base(plan.Affects[0].Name) != tc.want || plan.Affects[1].Name != filepath.Join(plan.Affects[0].Name, "pigsty.yml") {
					t.Fatalf("wrong plan: %s", raw)
				}
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				if entry.Name() != ".pig" || (tc.name != "config" && tc.home == "") {
					t.Fatalf("unexpected write to %s", entry.Name())
				}
			}
		})
	}
}
