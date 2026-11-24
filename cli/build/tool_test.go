package build

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
)

func withBuildToolTestEnv(t *testing.T, osType, osVersion, osCode string, activePG []int) func() {
	t.Helper()

	oldOSType := config.OSType
	oldOSVersion := config.OSVersion
	oldOSCode := config.OSCode
	oldActivePG := ext.PostgresActiveMajorVersions
	oldBeta := ext.PostgresBetaMajorVersion

	config.OSType = osType
	config.OSVersion = osVersion
	config.OSCode = osCode
	ext.PostgresActiveMajorVersions = append([]int(nil), activePG...)

	return func() {
		config.OSType = oldOSType
		config.OSVersion = oldOSVersion
		config.OSCode = oldOSCode
		ext.PostgresActiveMajorVersions = oldActivePG
		ext.PostgresBetaMajorVersion = oldBeta
	}
}

func TestBuildToolInstallCommandELEnumeratesExactPostgresPackages(t *testing.T) {
	activePG := []int{19, 18, 17, 16, 15}
	basePGPackages := []string{
		"postgresql15-devel", "postgresql15-server",
		"postgresql16-devel", "postgresql16-server",
		"postgresql17-devel", "postgresql17-server",
		"postgresql18-devel", "postgresql18-server",
	}

	tests := []struct {
		osCode    string
		osVersion string
		wantPG19  bool
	}{
		{osCode: "el8", osVersion: "8", wantPG19: false},
		{osCode: "el9", osVersion: "9", wantPG19: true},
		{osCode: "el10", osVersion: "10", wantPG19: true},
	}

	for _, tt := range tests {
		t.Run(tt.osCode, func(t *testing.T) {
			cleanup := withBuildToolTestEnv(t, config.DistroEL, tt.osVersion, tt.osCode, activePG)
			defer cleanup()

			got, err := buildToolInstallCommand("", false)
			if err != nil {
				t.Fatalf("buildToolInstallCommand() returned error: %v", err)
			}
			if len(got) < 3 || !reflect.DeepEqual(got[:3], []string{"dnf", "install", "-y"}) {
				t.Fatalf("install command prefix = %v, want dnf install -y", got)
			}

			for _, pkg := range basePGPackages {
				if !slices.Contains(got, pkg) {
					t.Fatalf("%s command missing %s:\n%v", tt.osCode, pkg, got)
				}
			}
			if !slices.Contains(got, "openssl-devel") {
				t.Fatalf("%s command missing openssl-devel:\n%v", tt.osCode, got)
			}
			for _, pkg := range []string{"postgresql19-devel", "postgresql19-server"} {
				if slices.Contains(got, pkg) != tt.wantPG19 {
					t.Fatalf("%s PG19 package %s presence = %t, want %t:\n%v", tt.osCode, pkg, slices.Contains(got, pkg), tt.wantPG19, got)
				}
			}
			for _, pkg := range []string{"postgresql14-devel", "postgresql14-server"} {
				if slices.Contains(got, pkg) {
					t.Fatalf("%s default command should not include retired package %s:\n%v", tt.osCode, pkg, got)
				}
			}
			for _, token := range got {
				if strings.HasPrefix(token, "postgresql") && strings.Contains(token, "*") {
					t.Fatalf("%s command contains PostgreSQL package wildcard %q:\n%v", tt.osCode, token, got)
				}
				if token == "postgresql1"+"*-devel" || token == "postgresql1"+"*-server" {
					t.Fatalf("%s command contains legacy wildcard package %q:\n%v", tt.osCode, token, got)
				}
			}

			if slices.Contains(got, "--setopt=appstream.exclude=postgresql*") {
				t.Fatalf("%s command should not add appstream PostgreSQL exclude after exact package enumeration:\n%v", tt.osCode, got)
			}
			if tt.osCode == "el10" {
				t.Logf("install command: %s", strings.Join(got, " "))
			}
		})
	}
}

func TestBuildToolInstallCommandUsesActivePGVersionList(t *testing.T) {
	cleanup := withBuildToolTestEnv(t, config.DistroEL, "9", "el9", []int{16, 14})
	defer cleanup()

	got, err := buildToolInstallCommand("", false)
	if err != nil {
		t.Fatalf("buildToolInstallCommand() returned error: %v", err)
	}

	want := []string{
		"postgresql14-devel", "postgresql14-server",
		"postgresql16-devel", "postgresql16-server",
	}
	for _, pkg := range want {
		if !slices.Contains(got, pkg) {
			t.Fatalf("command missing active PG package %s:\n%v", pkg, got)
		}
	}
	for _, version := range []int{15, 17, 18} {
		for _, suffix := range []string{"devel", "server"} {
			pkg := fmt.Sprintf("postgresql%d-%s", version, suffix)
			if slices.Contains(got, pkg) {
				t.Fatalf("command should not include inactive PG package %s:\n%v", pkg, got)
			}
		}
	}
}

func TestBuildToolInstallCommandMiniDropsPostgresBuildDependencies(t *testing.T) {
	cleanup := withBuildToolTestEnv(t, config.DistroEL, "10", "el10", []int{18, 17, 16, 15, 14})
	defer cleanup()

	got, err := buildToolInstallCommand("mini", false)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(mini) returned error: %v", err)
	}

	for _, token := range got {
		if strings.Contains(strings.ToLower(token), "postgresql") || strings.Contains(strings.ToLower(token), "pgdg") {
			t.Fatalf("mini command should not include PostgreSQL/PGDG dependency %q:\n%v", token, got)
		}
	}
}

func TestBuildToolInstallCommandBetaAddsInstallableBetaPackages(t *testing.T) {
	cleanup := withBuildToolTestEnv(t, config.DistroEL, "10", "el10", []int{19, 18, 17, 16, 15})
	defer cleanup()

	// Default PG20 beta adds postgresql20-devel and postgresql20-server on EL10.
	got, err := buildToolInstallCommand("", true)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(beta) returned error: %v", err)
	}

	for _, pkg := range []string{
		fmt.Sprintf("postgresql%d-devel", ext.PostgresBetaMajorVersion),
		fmt.Sprintf("postgresql%d-server", ext.PostgresBetaMajorVersion),
	} {
		if !slices.Contains(got, pkg) {
			t.Fatalf("beta command missing %s:\n%v", pkg, got)
		}
	}

	// When no beta major is active (PostgresBetaMajorVersion=0), --beta is a no-op.
	ext.PostgresBetaMajorVersion = 0
	noBetaGot, err := buildToolInstallCommand("", true)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(no-active-beta) returned error: %v", err)
	}
	if slices.Contains(noBetaGot, "postgresql0-devel") {
		t.Fatalf("inactive beta must not emit postgresql0 packages: %v", noBetaGot)
	}
	ext.PostgresBetaMajorVersion = 20

	// EL 8 must not request beta PG 20+ packages.
	config.OSCode = "el8"
	config.OSVersion = "8"
	el8Got, err := buildToolInstallCommand("", true)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(el8,beta) returned error: %v", err)
	}
	if slices.Contains(el8Got, "postgresql20-devel") || slices.Contains(el8Got, "postgresql20-server") {
		t.Fatalf("el8 beta command must not include PG20 packages: %v", el8Got)
	}
}

func TestBuildToolInstallCommandBetaAddsDebianBetaPackages(t *testing.T) {
	cleanup := withBuildToolTestEnv(t, config.DistroDEB, "12", "d12", []int{19, 18, 17, 16, 15})
	defer cleanup()
	ext.PostgresBetaMajorVersion = 20

	got, err := buildToolInstallCommand("", true)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(deb,beta) returned error: %v", err)
	}

	for _, pkg := range []string{
		fmt.Sprintf("postgresql-%d", ext.PostgresBetaMajorVersion),
		fmt.Sprintf("postgresql-server-dev-%d", ext.PostgresBetaMajorVersion),
	} {
		if !slices.Contains(got, pkg) {
			t.Fatalf("debian beta command missing %s:\n%v", pkg, got)
		}
	}
}

func TestBuildToolInstallCommandBetaMiniStillDropsPostgresBuildDependencies(t *testing.T) {
	cleanup := withBuildToolTestEnv(t, config.DistroEL, "10", "el10", []int{18, 17, 16, 15, 14})
	defer cleanup()

	got, err := buildToolInstallCommand("mini", true)
	if err != nil {
		t.Fatalf("buildToolInstallCommand(mini,beta) returned error: %v", err)
	}

	for _, token := range got {
		if strings.Contains(strings.ToLower(token), "postgresql") || strings.Contains(strings.ToLower(token), "pgdg") {
			t.Fatalf("mini beta command should not include PostgreSQL/PGDG dependency %q:\n%v", token, got)
		}
	}
}
