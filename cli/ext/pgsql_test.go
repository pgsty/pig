package ext

import (
	"os"
	"path/filepath"
	"pig/internal/config"
	"reflect"
	"testing"
)

func TestDetectPostgresIsIdempotent(t *testing.T) {
	originalOSType := config.OSType
	originalSearch := PostgresElSearchPath
	originalInstalls, originalPathMap := Installs, PathMap
	originalActive, originalPostgres := Active, Postgres
	originalInited := Inited
	originalGetActive, originalNewInstall := getActivePgConfig, newPostgresInstall
	t.Cleanup(func() {
		config.OSType = originalOSType
		PostgresElSearchPath = originalSearch
		Installs, PathMap = originalInstalls, originalPathMap
		Active, Postgres, Inited = originalActive, originalPostgres, originalInited
		getActivePgConfig, newPostgresInstall = originalGetActive, originalNewInstall
	})

	root := t.TempDir()
	pattern := filepath.Join(root, "%s", "pg_config")
	path := filepath.Join(root, "18", "pg_config")
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("stub"), 0755); err != nil {
		t.Fatal(err)
	}
	config.OSType = config.DistroEL
	PostgresElSearchPath = []string{pattern}
	Installs = map[int]*PostgresInstall{17: {MajorVersion: 17, PgConfigPath: "/stale"}}
	getActivePgConfig = func() (string, error) { return path, nil }
	newPostgresInstall = func(got string) (*PostgresInstall, error) {
		return &PostgresInstall{PgConfig: got, PgConfigPath: got, MajorVersion: 18}, nil
	}

	for i := 0; i < 2; i++ {
		if err := DetectPostgres(); err != nil {
			t.Fatal(err)
		}
		if len(Installs) != 1 || Installs[18] == nil || len(PathMap) != 1 || Active == nil || Active.MajorVersion != 18 {
			t.Fatalf("detection %d state: installs=%#v paths=%#v active=%#v", i+1, Installs, PathMap, Active)
		}
	}
}

func withSimulatedBetaPG(t *testing.T, betaMajor int) {
	t.Helper()
	oldBeta := PostgresBetaMajorVersion
	oldInstallable := PostgresInstallableMajorVersions
	PostgresBetaMajorVersion = betaMajor
	PostgresInstallableMajorVersions = defaultInstallableMajorVersions()
	t.Cleanup(func() {
		PostgresBetaMajorVersion = oldBeta
		PostgresInstallableMajorVersions = oldInstallable
	})
}

func TestPG19ActiveLifecycleAndDefaultVersionContract(t *testing.T) {
	if PostgresBetaMajorVersion != 0 {
		t.Fatalf("expected no active beta PG major after PG19 GA, got %d", PostgresBetaMajorVersion)
	}
	if PostgresDefaultMajorVersion != 18 {
		t.Fatalf("expected default PG major to remain 18, got %d", PostgresDefaultMajorVersion)
	}
	if got := PostgresLatestMajorVersion(); got != 19 {
		t.Fatalf("expected latest active PG major to be 19, got %d", got)
	}
	if got, want := PostgresActiveMajorVersions, []int{19, 18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stable active versions mismatch: got %v want %v", got, want)
	}
	if got, want := PostgresInstallableMajorVersions, []int{19, 18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("installable versions mismatch: got %v want %v", got, want)
	}
	if IsBetaPGMajor(19) || IsBetaPGMajor(0) {
		t.Fatalf("expected neither PG19 nor 0 to be treated as beta")
	}
	if IsActivePGMajor(14) || IsInstallablePGMajor(14) {
		t.Fatalf("expected PG14 to leave the active/installable lifecycle window")
	}
	if !IsLegacyPGMajor(14) || !IsKnownPGMajor(14) {
		t.Fatalf("expected PG14 to remain a known legacy major for explicit operations")
	}
}

func TestBetaPGIsInstallableButNotStableDefault(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	if !IsInstallablePGMajor(PostgresBetaMajorVersion) {
		t.Fatalf("expected PG%d to be accepted as an installable beta major", PostgresBetaMajorVersion)
	}
	if IsActivePGMajor(PostgresBetaMajorVersion) {
		t.Fatalf("expected PG%d to stay out of the stable active display window", PostgresBetaMajorVersion)
	}
	if got := PostgresLatestMajorVersion(); got != 19 {
		t.Fatalf("expected latest active PG major to be 19, got %d", got)
	}
	if got, want := PostgresInstallableMajorVersions, []int{20, 19, 18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("installable versions mismatch: got %v want %v", got, want)
	}
}

func TestIsBetaPGMajorUsesPlaceholderAndStableWindow(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	if !IsBetaPGMajor(PostgresBetaMajorVersion) {
		t.Fatalf("expected PG%d to be treated as the current beta major", PostgresBetaMajorVersion)
	}
	if IsBetaPGMajor(PostgresLatestMajorVersion()) {
		t.Fatalf("expected latest stable PG%d not to be treated as beta", PostgresLatestMajorVersion())
	}

	oldActive := PostgresActiveMajorVersions
	defer func() { PostgresActiveMajorVersions = oldActive }()
	PostgresActiveMajorVersions = append([]int{PostgresBetaMajorVersion}, oldActive...)
	if IsBetaPGMajor(PostgresBetaMajorVersion) {
		t.Fatalf("expected PG%d to stop being beta once it enters the stable window", PostgresBetaMajorVersion)
	}
}

func TestLatestInstallPrefersStableOverBetaAndLegacy(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	pg14 := &PostgresInstall{MajorVersion: 14}
	pg18 := &PostgresInstall{MajorVersion: 18}
	pg19 := &PostgresInstall{MajorVersion: 19}
	pgBeta := &PostgresInstall{MajorVersion: PostgresBetaMajorVersion}

	if got := latestInstall(map[int]*PostgresInstall{14: pg14, 18: pg18, 19: pg19, PostgresBetaMajorVersion: pgBeta}); got != pg19 {
		t.Fatalf("expected stable PG19 to win over beta PG%d, got %+v", PostgresBetaMajorVersion, got)
	}
	if got := latestInstall(map[int]*PostgresInstall{14: pg14, 18: pg18}); got != pg18 {
		t.Fatalf("expected active PG18 to win over legacy PG14, got %+v", got)
	}
	if got := latestInstall(map[int]*PostgresInstall{14: pg14}); got != pg14 {
		t.Fatalf("expected legacy-only PG14 host to fall back to PG14, got %+v", got)
	}
	if got := latestInstall(map[int]*PostgresInstall{PostgresBetaMajorVersion: pgBeta}); got != pgBeta {
		t.Fatalf("expected beta-only host to fall back to PG%d, got %+v", PostgresBetaMajorVersion, got)
	}
	if got := latestInstall(nil); got != nil {
		t.Fatalf("expected nil for empty install map, got %+v", got)
	}
}

func TestSupportsOSPGAndPlatformVersionHelpers(t *testing.T) {
	if SupportsOSPG("el8", 19) || SupportsOSPG("el8", 20) || !SupportsOSPG("el8", 18) || !SupportsOSPG("el8", 15) {
		t.Fatalf("el8 OSxPG boundary mismatch")
	}
	if SupportsOSPG("d11", 19) || !SupportsOSPG("d11", 18) {
		t.Fatalf("d11 OSxPG boundary mismatch")
	}
	if SupportsOSPG("el7", 16) || SupportsOSPG("el7", 19) || !SupportsOSPG("el7", 15) || !SupportsOSPG("el7", 14) {
		t.Fatalf("el7 OSxPG boundary mismatch")
	}
	for _, osCode := range []string{"el9", "el10", "d12", "d13", "u22", "u24", "u26", ""} {
		if !SupportsOSPG(osCode, 19) || !SupportsOSPG(osCode, 15) {
			t.Fatalf("expected %q to support PG 15..19", osCode)
		}
	}
	if SupportsOSPG("el9", 0) || SupportsOSPG("el9", -1) {
		t.Fatalf("expected non-positive PG versions to be unsupported")
	}

	if got, want := PostgresActiveMajorVersionsForOS("el8"), []int{18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("PostgresActiveMajorVersionsForOS(el8) = %v, want %v", got, want)
	}
	if got, want := PostgresActiveMajorVersionsAscForOS("el8"), []int{15, 16, 17, 18}; !reflect.DeepEqual(got, want) {
		t.Fatalf("PostgresActiveMajorVersionsAscForOS(el8) = %v, want %v", got, want)
	}
	if got, want := PostgresActiveMajorVersionsForOS("el9"), []int{19, 18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("PostgresActiveMajorVersionsForOS(el9) = %v, want %v", got, want)
	}
	if got, want := PostgresInstallableVersionStringForOS("el8"), "15,16,17,18"; got != want {
		t.Fatalf("PostgresInstallableVersionStringForOS(el8) = %q, want %q", got, want)
	}
	if got, want := PostgresInstallableVersionStringForOS("el7"), "15"; got != want {
		t.Fatalf("PostgresInstallableVersionStringForOS(el7) = %q, want %q", got, want)
	}
	if IsInstallablePGMajorForOS("el8", 19) || !IsInstallablePGMajorForOS("el8", 18) || IsInstallablePGMajorForOS("el9", 14) {
		t.Fatalf("IsInstallablePGMajorForOS mismatch")
	}

	withSimulatedBetaPG(t, 20)
	if IsInstallablePGMajorForOS("el8", 20) || !IsInstallablePGMajorForOS("el9", 20) {
		t.Fatalf("beta PG 20 OSxPG check mismatch")
	}
	if got, want := PostgresInstallableVersionStringForOS("el8"), "15,16,17,18"; got != want {
		t.Fatalf("el8 installable versions with beta PG20 = %q, want %q", got, want)
	}
	if got, want := PostgresInstallableVersionStringForOS("el9"), "15,16,17,18,19,20"; got != want {
		t.Fatalf("el9 installable versions with beta PG20 = %q, want %q", got, want)
	}
}
