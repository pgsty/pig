package cmd

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	ctxcli "pig/cli/context"
	"pig/cli/ext"
	"pig/internal/output"
)

func TestContextProbesOnlySelectedModules(t *testing.T) {
	const key = "PIG_TEST_CONTEXT_FILTER"
	if filter := os.Getenv(key); filter != "" {
		ext.PostgresElSearchPath = nil
		ext.PostgresDEBSearchPath = nil
		ext.PostgresMACSearchPath = nil
		os.Args = []string{"pig", "context", "-m", filter, "-o", "json"}
		Execute()
		os.Exit(0)
	}
	for _, filter := range []string{"host", "unknown", "extensions,!host"} {
		t.Run(filter, func(t *testing.T) {
			dir := t.TempDir()
			extDir := filepath.Join(dir, "extension")
			if err := os.Mkdir(extDir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(extDir, "fixture.control"), []byte("default_version='1'\n"), 0600); err != nil {
				t.Fatal(err)
			}
			pgConfig := `#!/bin/sh
echo called >> "$PIG_TEST_CONTEXT_DIR/calls"
printf 'VERSION=PostgreSQL 17.1\nPKGLIBDIR=%s\nSHAREDIR=%s\n' "$PIG_TEST_CONTEXT_DIR" "$PIG_TEST_CONTEXT_DIR"
`
			if err := os.WriteFile(filepath.Join(dir, "pg_config"), []byte(pgConfig), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestContextProbesOnlySelectedModules$")
			cmd.Env = cleanSubprocessEnv(t, key+"="+filter, "PIG_TEST_CONTEXT_DIR="+dir,
				"PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+dir, "PIG_NON_INTERACTIVE=1")
			raw, runErr := cmd.Output()
			var result struct {
				Success bool
				Code    int
				Data    ctxcli.ContextResultData
			}
			if err := json.Unmarshal(raw, &result); err != nil {
				t.Fatalf("context output = %q, %v / %v", raw, err, runErr)
			}
			calls, readErr := os.ReadFile(filepath.Join(dir, "calls"))
			if filter == "extensions,!host" {
				exts := result.Data.Extensions
				if runErr != nil || !result.Success || result.Data.Host != nil || exts == nil || !exts.Available ||
					!slices.Contains(exts.Extensions, "fixture") || readErr != nil || string(calls) != "called\n" {
					t.Fatalf("extension probe: calls %q, result %s, error %v", calls, raw, runErr)
				}
				return
			}
			if !errors.Is(readErr, os.ErrNotExist) {
				t.Fatalf("%s triggered pg_config: %q, %v", filter, calls, readErr)
			}
			if filter == "unknown" {
				if runErr == nil || result.Success || result.Code != output.CodeCtxInvalidModule {
					t.Fatalf("invalid filter: %s, %v", raw, runErr)
				}
			} else if runErr != nil || !result.Success || result.Data.Host == nil || result.Data.Extensions != nil {
				t.Fatalf("host-only result: %s, %v", raw, runErr)
			}
		})
	}
}
