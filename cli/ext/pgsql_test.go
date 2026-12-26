package ext

import (
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/pgver"
	"strings"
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

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	pgdg := filepath.Join(root, "pgdg", "19", "pg_config")
	mimus := filepath.Join(root, "mimus", "19", "pg_config")
	for _, path := range []string{pgdg, mimus} {
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("stub"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	config.OSType = config.DistroEL
	PostgresElSearchPath = []string{filepath.Join(root, "pgdg", "%s", "pg_config"), filepath.Join(root, "mimus", "%s", "pg_config")}
	Installs = map[int]*PostgresInstall{17: {MajorVersion: 17, PgConfigPath: "/stale"}}
	newPostgresInstall = func(got string) (*PostgresInstall, error) {
		return &PostgresInstall{PgConfig: got, PgConfigPath: got, MajorVersion: 19}, nil
	}

	for _, active := range []string{pgdg, mimus, ""} {
		getActivePgConfig = func() (string, error) {
			if active == "" {
				return "", os.ErrNotExist
			}
			return active, nil
		}
		if err := DetectPostgres(); err != nil {
			t.Fatal(err)
		}
		selected := pgdg
		if active != "" {
			selected = active
		}
		if len(Installs) != 1 || len(PathMap) != 2 || PathMap[pgdg] == nil || PathMap[mimus] == nil ||
			Installs[19] != PathMap[selected] || Active != PathMap[active] {
			t.Fatalf("with %q active: installs=%#v paths=%#v active=%#v", active, Installs, PathMap, Active)
		}
		var list strings.Builder
		writeInstalledPostgres(&list)
		for _, path := range []string{pgdg, mimus} {
			if strings.Count(list.String(), path) != 1 {
				t.Fatalf("installed list with %q active: %s", active, list.String())
			}
		}
	}
}

func TestPartialInstallRetainsScanFailureUntilRescan(t *testing.T) {
	root := t.TempDir()
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "13", "d13", "amd64", loadEmbeddedCatalogForTest(t)))
	oldPG, oldPaths, oldInstalls, oldActive := Postgres, PathMap, Installs, Active
	t.Cleanup(func() { Postgres, PathMap, Installs, Active = oldPG, oldPaths, oldInstalls, oldActive })
	pgConfig := filepath.Join(root, "pg_config")
	body := "#!/bin/sh\necho 'VERSION = PostgreSQL 19.0'\necho BINDIR=" + root + "\necho PKGLIBDIR=" + root + "\necho SHAREDIR=" + root + "\n"
	if err := os.WriteFile(pgConfig, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	pg := discoverPostgresInstall(pgConfig)
	if pg == nil || pg.MajorVersion != 19 || pg.scanErr == nil {
		t.Fatalf("missing partial install: %+v", pg)
	}
	Active, Postgres = pg, pg
	PathMap = map[string]*PostgresInstall{pg.PgConfigPath: pg}
	Installs = map[int]*PostgresInstall{19: pg}
	var list strings.Builder
	writeInstalledPostgres(&list)
	if !strings.Contains(list.String(), "Extensions unavailable") || GetExtStatus(false).Success {
		t.Fatalf("missing extension directory misreported as empty: %s", list.String())
	}
	if err := os.Mkdir(filepath.Join(root, "extension"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := pg.ScanExtensions(); err != nil || pg.scanErr != nil || !GetExtStatus(false).Success {
		t.Fatalf("successful rescan did not clear error: %v", err)
	}
}

func withSimulatedBetaPG(t *testing.T, betaMajor int) {
	t.Helper()
	oldBeta := pgver.BetaMajor
	pgver.BetaMajor = betaMajor
	t.Cleanup(func() {
		pgver.BetaMajor = oldBeta
	})
}

func TestLatestInstallPrefersStableOverBetaAndLegacy(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	pg14 := &PostgresInstall{MajorVersion: 14}
	pg18 := &PostgresInstall{MajorVersion: 18}
	pg19 := &PostgresInstall{MajorVersion: 19}
	pgBeta := &PostgresInstall{MajorVersion: pgver.BetaMajor}

	if got := latestInstall(map[int]*PostgresInstall{14: pg14, 18: pg18, 19: pg19, pgver.BetaMajor: pgBeta}); got != pg19 {
		t.Fatalf("expected stable PG19 to win over beta PG%d, got %+v", pgver.BetaMajor, got)
	}
	if got := latestInstall(map[int]*PostgresInstall{14: pg14, 18: pg18}); got != pg18 {
		t.Fatalf("expected active PG18 to win over legacy PG14, got %+v", got)
	}
	if got := latestInstall(map[int]*PostgresInstall{14: pg14}); got != pg14 {
		t.Fatalf("expected legacy-only PG14 host to fall back to PG14, got %+v", got)
	}
	if got := latestInstall(map[int]*PostgresInstall{pgver.BetaMajor: pgBeta}); got != pgBeta {
		t.Fatalf("expected beta-only host to fall back to PG%d, got %+v", pgver.BetaMajor, got)
	}
	if got := latestInstall(nil); got != nil {
		t.Fatalf("expected nil for empty install map, got %+v", got)
	}
}

func TestPackageExplicitActiveDiscoveredAndFallbackVersions(t *testing.T) {
	oldSearch, oldLink, oldType, oldCode := PostgresElSearchPath, PgLinkPath, config.OSType, config.OSCode
	oldActive, oldPG, oldInstalls, oldPaths, oldInited := Active, Postgres, Installs, PathMap, Inited
	t.Cleanup(func() {
		PostgresElSearchPath, PgLinkPath, config.OSType, config.OSCode = oldSearch, oldLink, oldType, oldCode
		Active, Postgres, Installs, PathMap, Inited = oldActive, oldPG, oldInstalls, oldPaths, oldInited
	})
	root := t.TempDir()
	PostgresElSearchPath = nil
	PgLinkPath = filepath.Join(root, "missing-link")
	config.OSType, config.OSCode = config.DistroEL, "el9"
	t.Setenv("PATH", root)
	probe := func(opts MajorProbeOptions, names []string, want int) {
		t.Helper()
		got, err := opts.ProbePackageVersion(names)
		if err != nil || got != want {
			t.Fatalf("%+v %v => %d, %v want %d", opts, names, got, err, want)
		}
	}
	names := []string{"pgtde", "vector"}
	probe(MajorProbeOptions{}, names, 19)
	probe(MajorProbeOptions{}, []string{"vector"}, 19)
	probe(MajorProbeOptions{}, []string{"babelfish", "vector"}, 18)
	probe(MajorProbeOptions{}, []string{"babelfishpg=6.2"}, 18)
	probe(MajorProbeOptions{Version: 19}, []string{"babelfish"}, 19)
	config.OSCode = "el8"
	for _, name := range []string{"pgsql", "pgsql-gis", "pgvector", "ivorysql", "babelfish"} {
		probe(MajorProbeOptions{}, []string{name}, 18)
	}
	probe(MajorProbeOptions{Version: 19}, []string{"ivorysql"}, 19)
	config.OSCode = "el9"
	if err := os.Mkdir(filepath.Join(root, "extension"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "pg_config")
	body := "#!/bin/sh\nprintf 'VERSION = PostgreSQL 18.7\\nPKGLIBDIR = %s\\nSHAREDIR = %s\\n' \"$PATH\" \"$PATH\"\n"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	probe(MajorProbeOptions{}, names, 18)
	probe(MajorProbeOptions{}, []string{"vector"}, 18)
	probe(MajorProbeOptions{PGConfig: path}, names, 18)
	if err := os.WriteFile(path, []byte(strings.Replace(body, "18.7", "19.0", 1)), 0700); err != nil {
		t.Fatal(err)
	}
	probe(MajorProbeOptions{}, []string{"babelfish"}, 18)
	probe(MajorProbeOptions{PGConfig: path}, []string{"babelfish"}, 19)
	existing := MajorProbeOptions{RequireMatchingMajor: true}
	if _, err := existing.ProbePackageVersion([]string{"babelfish", "vector"}); err == nil {
		t.Fatal("changed a detected major while operating on installed packages")
	}
	probe(MajorProbeOptions{RequireMatchingMajor: true, Version: 18}, []string{"babelfish"}, 18)
	probe(MajorProbeOptions{RequireMatchingMajor: true, PGConfig: path}, []string{"babelfish"}, 19)
	probe(MajorProbeOptions{}, []string{"vector"}, 19)
	config.OSCode = "el8"
	probe(MajorProbeOptions{}, []string{"vector"}, 18)
	if _, err := existing.ProbePackageVersion([]string{"vector"}); err == nil {
		t.Fatal("changed the detected major on EL 8")
	}
	config.OSCode = "el9"
	if err := os.WriteFile(path, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	// Neither PATH nor a new-install default should hide a prior PGDG install.
	dir := filepath.Join(root, "pg-18")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, filepath.Join(dir, "pg_config")); err != nil {
		t.Fatal(err)
	}
	PostgresElSearchPath = []string{filepath.Join(root, "pg-%s", "pg_config")}
	probe(MajorProbeOptions{}, []string{"vector"}, 18)
	if Active != nil || Postgres == nil || Postgres.MajorVersion != 18 {
		t.Fatal("expected a discovered installation outside PATH")
	}
	probe(MajorProbeOptions{Version: 19}, names, 19)
	config.OSCode = "el8"
	if _, err := (MajorProbeOptions{Version: 19}).ProbePackageVersion(names); err == nil {
		t.Fatal("explicit PG 19 was downgraded on EL 8")
	}
}
