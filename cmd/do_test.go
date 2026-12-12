package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/config"

	"github.com/sirupsen/logrus"
	"github.com/spf13/cobra"
)

func TestDoCommandUseStringsDescribeArgs(t *testing.T) {
	tests := []struct {
		name string
		use  string
		want string
	}{
		{name: "pgsql-add", use: doPgsqlAddCmd.Use, want: "<cluster> [ip...]"},
		{name: "pgsql-rm", use: doPgsqlRmCmd.Use, want: "<cluster> [ip...]"},
		{name: "node-add", use: doNodeAddCmd.Use, want: "<sel> [sel...]"},
		{name: "node-rm", use: doNodeRmCmd.Use, want: "<sel> [sel...]"},
		{name: "node-repo", use: doNodeRepoCmd.Use, want: "[sel] [module]"},
		{name: "redis-add", use: doRedisAddCmd.Use, want: "<sel> [port...]"},
		{name: "redis-rm", use: doRedisRmCmd.Use, want: "<sel> [port...]"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !strings.Contains(tt.use, tt.want) {
				t.Fatalf("%s Use = %q, want it to contain %q", tt.name, tt.use, tt.want)
			}
		})
	}
}

func TestDoRemoveUninstallFlagsAreIndependent(t *testing.T) {
	origPgsql, origRedis := doPgsqlRmUninstall, doRedisRmUninstall
	defer func() {
		doPgsqlRmUninstall = origPgsql
		doRedisRmUninstall = origRedis
	}()
	doPgsqlRmUninstall = false
	doRedisRmUninstall = false

	pgsqlFlag := doPgsqlRmCmd.Flags().Lookup("uninstall")
	redisFlag := doRedisRmCmd.Flags().Lookup("uninstall")
	if pgsqlFlag == nil || redisFlag == nil {
		t.Fatal("both removal commands must declare --uninstall")
	}
	if err := pgsqlFlag.Value.Set("true"); err != nil {
		t.Fatal(err)
	}
	if !doPgsqlRmUninstall || doRedisRmUninstall {
		t.Fatalf("pgsql flag leaked: pgsql=%v redis=%v", doPgsqlRmUninstall, doRedisRmUninstall)
	}

	doPgsqlRmUninstall = false
	if err := redisFlag.Value.Set("true"); err != nil {
		t.Fatal(err)
	}
	if doPgsqlRmUninstall || !doRedisRmUninstall {
		t.Fatalf("redis flag leaked: pgsql=%v redis=%v", doPgsqlRmUninstall, doRedisRmUninstall)
	}
}

func TestDoForwardsNativeArgsPrivately(t *testing.T) {
	home, inventory, format := config.PigstyHome, config.PigstyConfig, config.OutputFormat
	level, logger := logrus.GetLevel(), logrus.StandardLogger().Out
	t.Cleanup(func() {
		config.PigstyHome, config.PigstyConfig, config.OutputFormat = home, inventory, format
		logrus.SetLevel(level)
		logrus.SetOutput(logger)
	})
	dir := t.TempDir()
	config.PigstyHome, config.PigstyConfig = dir, filepath.Join(dir, "inventory.yml")
	if err := os.WriteFile(config.PigstyConfig, []byte("all: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	script := `#!/bin/sh
printf '%s\n' "$@" > "$RECORD"
if [ "$ECHO_ARGS" = yes ]; then printf '%s\n' "$*" >&2; fi
exit "$STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "ansible-playbook"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	logrus.SetLevel(logrus.DebugLevel)
	const marker = "example_value=PRIVATE_TEST_MARKER"
	for _, mode := range []string{"text", "json", "yaml"} {
		for _, status := range []string{"0", "1"} {
			for _, command := range []*cobra.Command{doPgsqlUserCmd, doPgsqlDbCmd} {
				t.Run(command.Name()+"/"+mode+"/"+status, func(t *testing.T) {
					config.OutputFormat = mode
					path := filepath.Join(t.TempDir(), "argv")
					t.Setenv("RECORD", path)
					t.Setenv("STATUS", status)
					if mode != "text" && status == "1" {
						t.Setenv("ECHO_ARGS", "yes")
					}
					var logs bytes.Buffer
					logrus.SetOutput(&logs)
					var err error
					stdout := captureStdout(t, func() {
						err = command.RunE(command, []string{"pg-app", "app", "-e", marker})
					})
					if (err == nil) != (status == "0") || strings.Contains(stdout+logs.String(), marker) || (err != nil && strings.Contains(err.Error(), marker)) {
						t.Fatalf("unexpected status or unredacted output for %s", command.Name())
					}
					if mode != "text" && !strings.Contains(stdout, "pg-app") {
						t.Fatal("missing public target information")
					}
					if argv, err := os.ReadFile(path); err != nil || !strings.HasSuffix(string(argv), "-e\n"+marker+"\n") {
						t.Fatalf("native arguments not forwarded: %v", err)
					}
				})
			}
		}
	}
}
