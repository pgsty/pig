package build

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
)

func TestPgrxAutoDetectVersionStringsAddsBetaOnlyWhenRequested(t *testing.T) {
	oldActive := ext.PostgresActiveMajorVersions
	oldBeta := ext.PostgresBetaMajorVersion
	oldOSCode := config.OSCode
	ext.PostgresActiveMajorVersions = []int{19, 18, 17, 16, 15}
	ext.PostgresBetaMajorVersion = 0
	config.OSCode = "el9"
	defer func() {
		ext.PostgresActiveMajorVersions = oldActive
		ext.PostgresBetaMajorVersion = oldBeta
		config.OSCode = oldOSCode
	}()

	wantDefault := []string{"19", "18", "17", "16", "15"}
	if got := pgrxAutoDetectVersionStrings(false); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("pgrxAutoDetectVersionStrings(default) = %v, want %v", got, wantDefault)
	}
	if got := pgrxAutoDetectVersionStrings(true); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("pgrxAutoDetectVersionStrings(beta with Beta=0) = %v, want %v", got, wantDefault)
	}

	ext.PostgresBetaMajorVersion = 20
	wantBeta := []string{"20", "19", "18", "17", "16", "15"}
	if got := pgrxAutoDetectVersionStrings(true); !reflect.DeepEqual(got, wantBeta) {
		t.Fatalf("pgrxAutoDetectVersionStrings(beta) = %v, want %v", got, wantBeta)
	}

	config.OSCode = "el8"
	wantEL8 := []string{"18", "17", "16", "15"}
	if got := pgrxAutoDetectVersionStrings(true); !reflect.DeepEqual(got, wantEL8) {
		t.Fatalf("pgrxAutoDetectVersionStrings(el8, beta) = %v, want %v", got, wantEL8)
	}
}

func TestParsePgrxVersionsValidatesOSCompatibility(t *testing.T) {
	oldOSType, oldOSCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldOSType, oldOSCode })

	config.OSType, config.OSCode = config.DistroEL, "el9"
	got, err := parsePgrxVersions("19, 18")
	if err != nil {
		t.Fatalf("parsePgrxVersions(19, 18) error = %v", err)
	}
	if want := []string{"19", "18"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("parsePgrxVersions(19, 18) = %v, want %v", got, want)
	}
	if _, err := parsePgrxVersions("14"); err == nil {
		t.Fatalf("parsePgrxVersions(14) expected error, got nil")
	}

	config.OSType, config.OSCode = config.DistroEL, "el8"
	if _, err := parsePgrxVersions("19"); err == nil || !strings.Contains(err.Error(), "el8") {
		t.Fatalf("el8 parsePgrxVersions(19) = %v, want el8 error", err)
	}
}

func TestPgrxVersionMatchesExactVersion(t *testing.T) {
	if !pgrxVersionMatches("cargo-pgrx 0.20.1\n", "0.20.1") {
		t.Fatal("expected exact pgrx version match")
	}
	if pgrxVersionMatches("cargo-pgrx 0.20.10", "0.20.1") {
		t.Fatal("prefix substring 0.20.1 must not match 0.20.10")
	}
	if pgrxVersionMatches("", "0.20.1") {
		t.Fatal("empty output must not match")
	}
}

func TestResolveCargoBinPrefersCargoHome(t *testing.T) {
	cargoHome := t.TempDir()
	binDir := filepath.Join(cargoHome, "bin")
	if err := os.MkdirAll(binDir, 0755); err != nil {
		t.Fatal(err)
	}
	cargoPath := filepath.Join(binDir, "cargo")
	if err := os.WriteFile(cargoPath, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CARGO_HOME", cargoHome)
	got, err := resolveCargoBin()
	if err != nil || got != cargoPath {
		t.Fatalf("resolveCargoBin() = (%q, %v), want (%q, nil)", got, err, cargoPath)
	}
}

func TestValidateLinuxPgrxInitArgs(t *testing.T) {
	oldOSCode := config.OSCode
	config.OSCode = "el9"
	t.Cleanup(func() { config.OSCode = oldOSCode })

	if err := validateLinuxPgrxInitArgs([]string{"cargo", "pgrx", "init"}, false); err == nil {
		t.Fatal("expected error when auto-detect finds zero PG installations on Linux")
	}
	if err := validateLinuxPgrxInitArgs([]string{"cargo", "pgrx", "init", "--pg19=/nonexistent/pg_config"}, true); err == nil {
		t.Fatal("expected error when explicit pg_config is missing")
	}
	pgConfig := filepath.Join(t.TempDir(), "pg_config")
	if err := os.WriteFile(pgConfig, []byte("#!/bin/sh\n"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := validateLinuxPgrxInitArgs([]string{"cargo", "pgrx", "init", "--pg19=" + pgConfig}, true); err != nil {
		t.Fatalf("expected existing pg_config to validate cleanly, got %v", err)
	}
}

func TestBuildLinuxPgrxArgsUsesPlatformPaths(t *testing.T) {
	tests := []struct {
		name  string
		build func(string, []string, bool) []string
		want  []string
	}{
		{
			name:  "EL",
			build: buildELPgrxArgs,
			want:  []string{"cargo", "pgrx", "init", "--pg18=/usr/pgsql-18/bin/pg_config", "--pg17=/usr/pgsql-17/bin/pg_config"},
		},
		{
			name:  "DEB",
			build: buildDEBPgrxArgs,
			want:  []string{"cargo", "pgrx", "init", "--pg18=/usr/lib/postgresql/18/bin/pg_config", "--pg17=/usr/lib/postgresql/17/bin/pg_config"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.build("cargo", []string{"18", "17"}, false); !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("build args = %v, want %v", got, tt.want)
			}
		})
	}
}
