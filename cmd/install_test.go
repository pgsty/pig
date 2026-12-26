package cmd

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/output"
)

func TestInstallPlanFlagExists(t *testing.T) {
	if installCmd.Flags().Lookup("plan") == nil {
		t.Fatal("--plan flag not found on install command")
	}
	if installCmd.Flags().Lookup("dry-run") != nil {
		t.Fatal("--dry-run should not exist on install command")
	}
}

func TestInstallRequiresTargets(t *testing.T) {
	if err := installCmd.Args(installCmd, nil); err == nil {
		t.Fatal("install should require at least one target")
	}
}

func TestInstallPlanUsesConfiguredCatalog(t *testing.T) {
	origCatalog := ext.Catalog
	origDir, origOS, origFormat := config.ConfigDir, config.OSType, config.OutputFormat
	origPlan, origNoTranslation, origVersion, origPath := installPlan, installNoTranslation, installPgVer, installPgConfig
	t.Cleanup(func() {
		ext.Catalog = origCatalog
		config.ConfigDir, config.OSType, config.OutputFormat = origDir, origOS, origFormat
		installPlan, installNoTranslation, installPgVer, installPgConfig = origPlan, origNoTranslation, origVersion, origPath
	})
	config.ConfigDir, config.OSType, config.OutputFormat = t.TempDir(), config.DistroEL, config.OUTPUT_JSON
	installPlan, installNoTranslation, installPgVer, installPgConfig = true, false, 18, ""
	var csvData bytes.Buffer
	w := csv.NewWriter(&csvData)
	record := make([]string, 41)
	record[0], record[1], record[2], record[13] = "1", "review_fixture", "review_fixture", "t"
	record[27], record[28] = "review-pg$v", "18"
	if err := w.WriteAll([][]string{make([]string, 41), record}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(config.ConfigDir, "extension.csv")
	if err := os.WriteFile(path, csvData.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	raw := captureStdout(t, func() {
		if err := installCmd.RunE(installCmd, []string{"review_fixture"}); err != nil {
			t.Fatal(err)
		}
	})
	if ext.Catalog.DataPath != path || !strings.Contains(raw, "review-pg18") {
		t.Fatalf("install ignored configured catalog: path=%q, result=%s", ext.Catalog.DataPath, raw)
	}
	var plan struct{ Command string }
	if err := json.Unmarshal([]byte(raw), &plan); err != nil || !strings.Contains(plan.Command, "-v 18") {
		t.Fatalf("plan lost the explicit PostgreSQL target: %q, %v", plan.Command, err)
	}
}

func TestInstallKernelAliasVersionSelection(t *testing.T) {
	oldPlan, oldRaw, oldVersion, oldPath := installPlan, installNoTranslation, installPgVer, installPgConfig
	oldOS, oldCode, oldFormat, oldDir, oldCatalog := config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog
	t.Cleanup(func() {
		installPlan, installNoTranslation, installPgVer, installPgConfig = oldPlan, oldRaw, oldVersion, oldPath
		config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog = oldOS, oldCode, oldFormat, oldDir, oldCatalog
	})
	config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir = config.DistroEL, "el9", config.OUTPUT_JSON, t.TempDir()
	installPlan, installPgConfig = true, ""
	for _, tc := range []struct {
		name, want string
		major      int
		raw, fail  bool
	}{
		{"openhalo", "openhalodb-19", 0, false, false},
		{"aux_mysql", "openhalodb-19", 0, false, false},
		{"openhalo", "requires PostgreSQL 19", 18, false, true},
		{"openhalo-19", "unsupported OpenHalo", 0, false, true},
		{"ivorysql18", "ivorysql -v 18", 0, false, true},
		{"ivorysql19=6.0", "ivorysql -v 19", 0, false, true},
		{"ivorysql-5", "ivorysql -v 18", 0, false, true},
		{"ivorysql5", "ivorysql -v 18", 0, false, true},
		{"ivorysql18", "ivorysql18", 0, true, false},
		{"ivorysql-19", "ivorysql-19", 0, false, false},
		{"openhalodb-14=1.0", "unsupported OpenHalo", 0, false, true},
		{"openhalodb-18", "openhalodb-18", 18, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installNoTranslation, installPgVer = tc.raw, tc.major
			var err error
			raw := captureStdout(t, func() { err = installCmd.RunE(installCmd, []string{tc.name}) })
			if (err != nil) != tc.fail || !json.Valid([]byte(raw)) || !strings.Contains(raw, tc.want) {
				t.Fatalf("install --plan %s -v %d: err=%v output=%s", tc.name, tc.major, err, raw)
			}
		})
	}
}

func TestInstallRejectsOptionLikeOperands(t *testing.T) {
	oldPlan, oldRaw, oldVersion, oldPath := installPlan, installNoTranslation, installPgVer, installPgConfig
	oldOS, oldCode, oldFormat, oldDir, oldCatalog := config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog
	t.Cleanup(func() {
		installPlan, installNoTranslation, installPgVer, installPgConfig = oldPlan, oldRaw, oldVersion, oldPath
		config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog = oldOS, oldCode, oldFormat, oldDir, oldCatalog
	})
	config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir = config.DistroDEB, "d12", config.OUTPUT_JSON, t.TempDir()
	installPgVer, installPgConfig = 18, ""
	for _, tc := range []struct {
		name          string
		plan          bool
		noTranslation bool
		args          []string
	}{
		{"plan_raw_flag", true, true, []string{"--version"}},
		{"exec_raw_flag", false, true, []string{"--version"}},
		{"exec_translated_flag", false, false, []string{"-o=Acquire::http::Proxy=bad"}},
		{"plan_apt_remove_suffix", true, true, []string{"postgresql-18-"}},
		{"exec_apt_remove_suffix", false, true, []string{"postgresql-18-"}},
		{"plan_normal_split_flag", true, false, []string{"nginx --version"}},
		{"exec_normal_split_flag", false, false, []string{"nginx --version"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installPlan, installNoTranslation = tc.plan, tc.noTranslation
			var err error
			raw := captureStdout(t, func() { err = installCmd.RunE(installCmd, tc.args) })
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded: %s", tc.name, raw)
			}
			var res struct {
				Success bool   `json:"success"`
				Code    int    `json:"code"`
				Message string `json:"message"`
				Detail  string `json:"detail"`
			}
			if jerr := json.Unmarshal([]byte(raw), &res); jerr != nil || res.Success || res.Code != 100101 || (!strings.Contains(res.Message, "invalid package name") && !strings.Contains(res.Detail, "invalid package name")) {
				t.Fatalf("%s output = %q (%v)", tc.name, raw, jerr)
			}
		})
	}
}

func TestInstallExecutionOpenHaloAndProbeErrorsExitCode2(t *testing.T) {
	// A failed preflight must never reach a real package manager, even on regression.
	t.Setenv("PATH", t.TempDir())
	oldPlan, oldRaw, oldVersion, oldPath := installPlan, installNoTranslation, installPgVer, installPgConfig
	oldOS, oldCode, oldFormat, oldDir, oldCatalog := config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog
	t.Cleanup(func() {
		installPlan, installNoTranslation, installPgVer, installPgConfig = oldPlan, oldRaw, oldVersion, oldPath
		config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog = oldOS, oldCode, oldFormat, oldDir, oldCatalog
	})
	config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir = config.DistroEL, "el9", config.OUTPUT_JSON, t.TempDir()
	installPlan, installNoTranslation = false, false

	for _, tc := range []struct {
		name, pgConfig, want string
		major                int
		args                 []string
	}{
		{"openhalo_wrong_pg", "", "requires PostgreSQL 19", 18, []string{"openhalo"}},
		{"mimus_wrong_pg", "", "requires PostgreSQL 19", 18, []string{"mimus"}},
		{"mimus_extra_wrong_pg", "", "requires PostgreSQL 19", 18, []string{"mimus-extra"}},
		{"both_version_and_path", "/tmp/pg_config", "specify only one", 18, []string{"vector"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			installPgVer, installPgConfig = tc.major, tc.pgConfig
			var err error
			raw := captureStdout(t, func() { err = installCmd.RunE(installCmd, tc.args) })
			if err == nil {
				t.Fatalf("%s unexpectedly succeeded: %s", tc.name, raw)
			}
			var res struct {
				Success bool   `json:"success"`
				Code    int    `json:"code"`
				Message string `json:"message"`
			}
			if jerr := json.Unmarshal([]byte(raw), &res); jerr != nil || res.Success || res.Code != 100101 || !strings.Contains(res.Message, tc.want) {
				t.Fatalf("%s output = %q (%v)", tc.name, raw, jerr)
			}
		})
	}
}

func TestInstallUnavailableRequestHasSameStructuredFailure(t *testing.T) {
	oldPlan, oldRaw, oldVersion, oldPath := installPlan, installNoTranslation, installPgVer, installPgConfig
	oldOS, oldCode, oldFormat, oldDir, oldCatalog := config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog
	t.Cleanup(func() {
		installPlan, installNoTranslation, installPgVer, installPgConfig = oldPlan, oldRaw, oldVersion, oldPath
		config.OSType, config.OSCode, config.OutputFormat, config.ConfigDir, ext.Catalog = oldOS, oldCode, oldFormat, oldDir, oldCatalog
	})
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	call := filepath.Join(bin, "called")
	t.Setenv("PIG_TEST_PACKAGE_CALL", call)
	for _, manager := range []string{"dnf", "apt-get", "sudo"} {
		if err := os.WriteFile(filepath.Join(bin, manager), []byte("#!/bin/sh\n: > \"$PIG_TEST_PACKAGE_CALL\"\nexit 42\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	config.ConfigDir, config.OutputFormat = t.TempDir(), config.OUTPUT_JSON
	installNoTranslation, installPgVer, installPgConfig = false, 19, ""
	for _, osTarget := range []struct{ distro, code string }{{config.DistroEL, "el8"}, {config.DistroDEB, "d11"}} {
		config.OSType, config.OSCode = osTarget.distro, osTarget.code
		for _, plan := range []bool{true, false} {
			installPlan = plan
			for _, name := range []string{"pg19-server", "pgtde", "openhalo", "mimus", "mimus-extra", "mimus-extra =1"} {
				var err error
				raw := captureStdout(t, func() { err = installCmd.RunE(installCmd, []string{name, "htop"}) })
				var result output.Result
				if jsonErr := json.Unmarshal([]byte(raw), &result); jsonErr != nil || err == nil || result.Success || result.Code != output.CodeExtensionNoPackage || result.ExitCode() != 6 || !strings.Contains(strings.ToLower(result.Message+result.Detail), name) {
					t.Errorf("%s %s plan=%v err=%v output=%s", osTarget.code, name, plan, err, raw)
				}
			}
		}
	}
	if _, err := os.Stat(call); !os.IsNotExist(err) {
		t.Fatalf("unexpected native package call: %v", err)
	}
}
