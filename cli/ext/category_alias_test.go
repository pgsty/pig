package ext

import (
	"fmt"
	"pig/internal/pgver"
	"reflect"
	"slices"
	"testing"

	"pig/internal/config"
)

func withCategoryAliasTestEnv(t *testing.T, osType, osCode, osArch string, exts []*Extension) func() {
	t.Helper()

	oldCatalog := Catalog
	oldOSType := config.OSType
	oldOSCode := config.OSCode
	oldOSArch := config.OSArch

	catalog := &ExtensionCatalog{
		Extensions: exts,
		ExtNameMap: map[string]*Extension{},
		ExtPkgMap:  map[string]*Extension{},
		Dependency: map[string][]string{},
	}
	for _, ext := range exts {
		catalog.ExtNameMap[ext.Name] = ext
		if ext.Pkg != "" && ext.Lead {
			catalog.ExtPkgMap[ext.Pkg] = ext
		}
	}

	Catalog = catalog
	config.OSType = osType
	config.OSCode = osCode
	config.OSArch = osArch

	return func() {

		Catalog = oldCatalog
		config.OSType = oldOSType
		config.OSCode = oldOSCode
		config.OSArch = oldOSArch
	}
}

func newTestCategoryExt(id int, name, pkg, category string, matrix []string) *Extension {
	matrixItems := make([]interface{}, 0, len(matrix))
	for _, m := range matrix {
		matrixItems = append(matrixItems, m)
	}
	return &Extension{
		ID:       id,
		Name:     name,
		Pkg:      pkg,
		Category: category,
		Lead:     true,
		Contrib:  false,
		Extra: map[string]interface{}{
			"matrix": matrixItems,
		},
	}
}

func TestResolveCategoryAliasVisibleOnly(t *testing.T) {
	extPGDG := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{"el9i:18:A:f:1:G:1.0"})
	extPGDG.RpmPkg, extPGDG.RpmRepo, extPGDG.RpmPg = "pg_cron_$v", "PGDG", []string{"18"}

	extPigsty := newTestCategoryExt(110, "pg_task", "pg_task", "TIME", []string{"el9i:18:A:f:1:P:1.0"})
	extPigsty.RpmPkg, extPigsty.RpmRepo, extPigsty.RpmPg = "pg_task_$v", "PIGSTY", []string{"18"}

	extHidden := newTestCategoryExt(120, "pg_hidden", "pg_hidden", "TIME", []string{"el9i:18:A:t:1:G:1.0"})
	extHidden.RpmPkg, extHidden.RpmRepo, extHidden.RpmPg = "pg_hidden_$v", "PGDG", []string{"18"}

	extBreak := newTestCategoryExt(130, "pg_break", "pg_break", "TIME", []string{"el9i:18:B:f:1:G:1.0"})
	extBreak.RpmPkg, extBreak.RpmRepo, extBreak.RpmPg = "pg_break_$v", "PGDG", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{
		extPGDG, extPigsty, extHidden, extBreak,
	})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-time"}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	want := []string{"pg_cron_18", "pg_task_18"}
	if !reflect.DeepEqual(res.Packages, want) {
		t.Fatalf("resolved packages mismatch\nwant: %v\ngot:  %v", want, res.Packages)
	}
}

func TestResolveBetaCategoryAliasUsesLatestStablePGDGTemplate(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	extPGDG := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{"el9i:19:A:f:1:G:1.0"})
	extPGDG.RpmPkg, extPGDG.RpmRepo, extPGDG.RpmPg = "pg_cron_$v", "PGDG", []string{"19"}

	// Non-delimited $v pattern: must be rendered for the target version directly,
	// not derived from the PG19 name via "_19" text rewriting.
	extNonDelim := newTestCategoryExt(105, "dbt2", "dbt2", "TIME", []string{"el9i:19:A:f:1:G:0.61"})
	extNonDelim.RpmPkg, extNonDelim.RpmRepo, extNonDelim.RpmPg = "dbt2-pg$v-extensions", "PGDG", []string{"19"}

	extPigsty := newTestCategoryExt(110, "pg_task", "pg_task", "TIME", []string{"el9i:19:A:f:1:P:1.0"})
	extPigsty.RpmPkg, extPigsty.RpmRepo, extPigsty.RpmPg = "pg_task_$v", "PIGSTY", []string{"19"}

	extHidden := newTestCategoryExt(120, "pg_hidden", "pg_hidden", "TIME", []string{"el9i:19:A:t:1:G:1.0"})
	extHidden.RpmPkg, extHidden.RpmRepo, extHidden.RpmPg = "pg_hidden_$v", "PGDG", []string{"19"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{
		extPGDG, extNonDelim, extPigsty, extHidden,
	})
	defer cleanup()

	alias := fmt.Sprintf("pg%d-time", pgver.BetaMajor)
	res := ResolveExtensionPackages(pgver.BetaMajor, []string{alias}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	want := []string{
		fmt.Sprintf("pg_cron_%d", pgver.BetaMajor),
		fmt.Sprintf("dbt2-pg%d-extensions", pgver.BetaMajor),
	}
	if !reflect.DeepEqual(res.Packages, want) {
		t.Fatalf("resolved packages mismatch\nwant: %v\ngot:  %v", want, res.Packages)
	}
}

func TestResolveFutureInstallableCategoryAliasDoesNotUseBetaFallback(t *testing.T) {
	futureMajor := 21
	oldActive := pgver.ActiveMajors
	pgver.ActiveMajors = append([]int{futureMajor}, oldActive...)
	defer func() { pgver.ActiveMajors = oldActive }()

	extPGDG := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{"el9i:19:A:f:1:G:1.0"})
	extPGDG.RpmPkg, extPGDG.RpmRepo, extPGDG.RpmPg = "pg_cron_$v", "PGDG", []string{"19"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extPGDG})
	defer cleanup()

	alias := fmt.Sprintf("pg%d-time", futureMajor)
	res := ResolveExtensionPackages(futureMajor, []string{alias}, false)
	if len(res.Packages) != 0 {
		t.Fatalf("expected future non-beta alias not to borrow beta fallback, got packages: %v", res.Packages)
	}
	if len(res.NoPackage) != 1 || res.NoPackage[0] != alias {
		t.Fatalf("expected no_package for %s, got not_found=%v no_package=%v", alias, res.NotFound, res.NoPackage)
	}
}

func TestResolveBetaPgsqlCategoryAliasUsesLatestStableDEBTemplate(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	extPGDG := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{"u24i:19:A:f:1:G:1.0"})
	extPGDG.DebPkg, extPGDG.DebRepo, extPGDG.DebPg = "postgresql-$v-cron", "PGDG", []string{"19"}

	extPigsty := newTestCategoryExt(110, "pg_task", "pg_task", "TIME", []string{"u24i:19:A:f:1:P:1.0"})
	extPigsty.DebPkg, extPigsty.DebRepo, extPigsty.DebPg = "postgresql-$v-pg-task", "PIGSTY", []string{"19"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroDEB, "u24", "amd64", []*Extension{
		extPGDG, extPigsty,
	})
	defer cleanup()

	res := ResolveExtensionPackages(pgver.BetaMajor, []string{"pgsql-time"}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	want := []string{fmt.Sprintf("postgresql-%d-cron", pgver.BetaMajor)}
	if !reflect.DeepEqual(res.Packages, want) {
		t.Fatalf("resolved packages mismatch\nwant: %v\ngot:  %v", want, res.Packages)
	}
}

func TestResolvePG19CategoryAliasUsesNativeMatrixAndDefault19(t *testing.T) {
	extOnly18 := newTestCategoryExt(100, "timescaledb", "timescaledb", "TIME", []string{
		"el9i:19:M:f:0::",
		"el9i:18:A:f:1:P:2.31.0",
	})
	extOnly18.RpmPkg, extOnly18.RpmRepo, extOnly18.RpmPg = "timescaledb-tsl_$v", "PIGSTY", []string{"18"}

	extBoth := newTestCategoryExt(110, "pg_cron", "pg_cron", "TIME", []string{
		"el9i:19:A:f:1:G:1.6.7",
		"el9i:18:A:f:1:G:1.6.7",
		"el8i:19:M:f:0::",
		"el8i:18:A:f:1:G:1.6.7",
	})
	extBoth.RpmPkg, extBoth.RpmRepo, extBoth.RpmPg = "pg_cron_$v", "PGDG", []string{"19", "18"}

	t.Run("el9 defaults to PG19 without borrowing PG18 entries", func(t *testing.T) {
		cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extOnly18, extBoth})
		defer cleanup()

		defPkgs := ResolveExtensionPackages(0, []string{"pgsql-time"}, false).Packages
		if !reflect.DeepEqual(defPkgs, []string{"pg_cron_19"}) {
			t.Fatalf("default pgsql-time = %v, want PG19 packages", defPkgs)
		}
		pg19Res := ResolveExtensionPackages(18, []string{"pg19-time"}, false)
		if !reflect.DeepEqual(pg19Res.Packages, []string{"pg_cron_19"}) {
			t.Fatalf("pg19-time = %v, want [pg_cron_19]", pg19Res.Packages)
		}
	})

	t.Run("el8 PG19 category alias returns no_package without borrowing PG18", func(t *testing.T) {
		cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el8", "amd64", []*Extension{extOnly18, extBoth})
		defer cleanup()

		res := ResolveExtensionPackages(19, []string{"pg19-time"}, false)
		if len(res.Packages) != 0 || !reflect.DeepEqual(res.NoPackage, []string{"pg19-time"}) {
			t.Fatalf("el8 pg19-time = packages:%v no_package:%v, want empty no_package", res.Packages, res.NoPackage)
		}
	})
}

func TestResolveLegacyPG14CategoryAliasFallsBackWhenMatrixPruned(t *testing.T) {
	// Matrix contains only active 15..19 rows, while RpmPg still declares 14.
	extLegacy := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{
		"el9i:19:A:f:1:G:1.6.7",
		"el9i:18:A:f:1:G:1.6.7",
		"el9i:15:A:f:1:G:1.6.7",
	})
	extLegacy.RpmPkg, extLegacy.RpmRepo, extLegacy.RpmPg = "pg_cron_$v", "PGDG", []string{"19", "18", "15", "14"}

	extNo14 := newTestCategoryExt(110, "pg_only18", "pg_only18", "TIME", []string{"el9i:18:A:f:1:P:1.0"})
	extNo14.RpmPkg, extNo14.RpmRepo, extNo14.RpmPg = "pg_only18_$v", "PIGSTY", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extLegacy, extNo14})
	defer cleanup()

	for _, alias := range []string{"pg14-time", "pgsql-time"} {
		res := ResolveExtensionPackages(14, []string{alias}, false)
		if !reflect.DeepEqual(res.Packages, []string{"pg_cron_14"}) {
			t.Fatalf("%s -v 14 = %v, want [pg_cron_14]", alias, res.Packages)
		}
	}
}

func TestResolvePgsqlCategoryAliasUsesTargetVersion(t *testing.T) {
	extAll := newTestCategoryExt(100, "pg_cron", "pg_cron", "TIME", []string{
		"el9i:18:A:f:1:G:1.0",
		"el9i:17:A:f:1:G:1.0",
	})
	extAll.RpmPkg, extAll.RpmRepo, extAll.RpmPg = "pg_cron_$v", "PGDG", []string{"18", "17"}

	extOnly18 := newTestCategoryExt(110, "pg_topn", "pg_topn", "TIME", []string{"el9i:18:A:f:1:G:1.0"})
	extOnly18.RpmPkg, extOnly18.RpmRepo, extOnly18.RpmPg = "pg_topn_$v", "PGDG", []string{"18"}

	extOnly17 := newTestCategoryExt(120, "pg17_only", "pg17_only", "TIME", []string{"el9i:17:A:f:1:G:1.0"})
	extOnly17.RpmPkg, extOnly17.RpmRepo, extOnly17.RpmPg = "pg17_only_$v", "PGDG", []string{"17"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extAll, extOnly18, extOnly17})
	defer cleanup()

	for _, tc := range []struct {
		name  string
		pgVer int
		alias string
		want  []string
	}{
		{name: "pgsql explicit target", pgVer: 17, alias: "pgsql-time", want: []string{"pg_cron_17", "pg17_only_17"}},
		{name: "numbered alias", pgVer: 17, alias: "pg17-time", want: []string{"pg_cron_17", "pg17_only_17"}},
		{name: "pgsql explicit PG18", pgVer: 18, alias: "pgsql-time", want: []string{"pg_cron_18", "pg_topn_18"}},
		{name: "numbered PG18 on PG19", pgVer: 19, alias: "pg18-time", want: []string{"pg_cron_18", "pg_topn_18"}},
	} {
		t.Run(tc.name, func(t *testing.T) {

			res := ResolveExtensionPackages(tc.pgVer, []string{tc.alias}, false)
			if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
				t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
			}
			if !reflect.DeepEqual(res.Packages, tc.want) {
				t.Fatalf("resolved packages mismatch\nwant: %v\ngot:  %v", tc.want, res.Packages)
			}
		})
	}
}

func TestResolveCategoryAliasFallbackRPM(t *testing.T) {
	extMatrix := newTestCategoryExt(100, "matrix_ext", "matrix_ext", "FUNC", []string{"el10i:18:A:f:1:G:1.0"})
	extMatrix.RpmPkg, extMatrix.RpmRepo, extMatrix.RpmPg = "matrix_ext_$v", "PGDG", []string{"18"}

	extMatrixPigsty := newTestCategoryExt(105, "matrix_pigsty_ext", "matrix_pigsty_ext", "FUNC", []string{"el10i:18:A:f:1:P:1.0"})
	extMatrixPigsty.RpmPkg, extMatrixPigsty.RpmRepo, extMatrixPigsty.RpmPg = "matrix_pigsty_ext_$v", "PIGSTY", []string{"18"}

	extRepoPGDG := newTestCategoryExt(110, "repo_ext", "repo_ext", "FUNC", nil)
	extRepoPGDG.RpmPkg, extRepoPGDG.RpmRepo, extRepoPGDG.RpmPg = "repo_ext_$v", "PGDG", []string{"18"}

	extRepoPigsty := newTestCategoryExt(120, "pigsty_ext", "pigsty_ext", "FUNC", nil)
	extRepoPigsty.RpmPkg, extRepoPigsty.RpmRepo, extRepoPigsty.RpmPg = "pigsty_ext_$v", "PIGSTY", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el11", "amd64", []*Extension{
		extMatrix, extMatrixPigsty, extRepoPGDG, extRepoPigsty,
	})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-func"}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}

	want := []string{"matrix_ext_18", "repo_ext_18"}
	if !reflect.DeepEqual(res.Packages, want) {
		t.Fatalf("resolved packages mismatch\nwant: %v\ngot:  %v", want, res.Packages)
	}
	if slices.Contains(res.Packages, "matrix_pigsty_ext_18") {
		t.Fatalf("matrix pigsty package should be filtered out in fallback mode: %v", res.Packages)
	}
}

func TestResolveCategoryAliasNoFallbackOnKnownOS(t *testing.T) {
	extRepoPGDG := newTestCategoryExt(100, "repo_ext", "repo_ext", "FUNC", nil)
	extRepoPGDG.RpmPkg, extRepoPGDG.RpmRepo, extRepoPGDG.RpmPg = "repo_ext_$v", "PGDG", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extRepoPGDG})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-func"}, false)
	if len(res.NotFound) != 0 {
		t.Fatalf("expected no not_found entries, got %v", res.NotFound)
	}
	if !reflect.DeepEqual(res.NoPackage, []string{"pg18-func"}) {
		t.Fatalf("expected no_package=[pg18-func], got %v", res.NoPackage)
	}
	if len(res.Packages) != 0 {
		t.Fatalf("expected no packages, got %v", res.Packages)
	}
}

func TestResolveCategoryAliasFallbackDEB(t *testing.T) {
	extMatrix := newTestCategoryExt(100, "matrix_ext", "matrix_ext", "LANG", []string{"d13i:18:A:f:1:G:1.0"})
	extMatrix.DebPkg, extMatrix.DebRepo, extMatrix.DebPg = "postgresql-$v-matrix-ext", "PGDG", []string{"18"}

	extMatrixPigsty := newTestCategoryExt(105, "matrix_pigsty_ext", "matrix_pigsty_ext", "LANG", []string{"d13i:18:A:f:1:P:1.0"})
	extMatrixPigsty.DebPkg, extMatrixPigsty.DebRepo, extMatrixPigsty.DebPg = "postgresql-$v-matrix-pigsty-ext", "PIGSTY", []string{"18"}

	extRepoPGDG := newTestCategoryExt(110, "repo_ext", "repo_ext", "LANG", nil)
	extRepoPGDG.DebPkg, extRepoPGDG.DebRepo, extRepoPGDG.DebPg = "postgresql-$v-repo-ext", "PGDG", []string{"18"}

	extRepoPigsty := newTestCategoryExt(120, "pigsty_ext", "pigsty_ext", "LANG", nil)
	extRepoPigsty.DebPkg, extRepoPigsty.DebRepo, extRepoPigsty.DebPg = "postgresql-$v-pigsty-ext", "PIGSTY", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroDEB, "u28", "amd64", []*Extension{
		extMatrix, extMatrixPigsty, extRepoPGDG, extRepoPigsty,
	})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-lang"}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}

	if !slices.Contains(res.Packages, "postgresql-18-matrix-ext") {
		t.Fatalf("expected matrix package in %v", res.Packages)
	}
	if !slices.Contains(res.Packages, "postgresql-18-repo-ext") {
		t.Fatalf("expected repo fallback package in %v", res.Packages)
	}
	if slices.Contains(res.Packages, "postgresql-18-matrix-pigsty-ext") {
		t.Fatalf("matrix pigsty package should be filtered out in fallback mode: %v", res.Packages)
	}
	if slices.Contains(res.Packages, "postgresql-18-pigsty-ext") {
		t.Fatalf("pigsty package should be filtered out: %v", res.Packages)
	}
}

func TestResolveCategoryAliasKnownU26UsesNativeMatrix(t *testing.T) {
	extMatrix := newTestCategoryExt(100, "matrix_ext", "matrix_ext", "LANG", []string{"u26i:18:A:f:1:G:1.0"})
	extMatrix.DebPkg, extMatrix.DebRepo, extMatrix.DebPg = "postgresql-$v-matrix-ext", "PGDG", []string{"18"}

	extRepoPGDG := newTestCategoryExt(110, "repo_ext", "repo_ext", "LANG", nil)
	extRepoPGDG.DebPkg, extRepoPGDG.DebRepo, extRepoPGDG.DebPg = "postgresql-$v-repo-ext", "PGDG", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroDEB, "u26", "amd64", []*Extension{
		extMatrix, extRepoPGDG,
	})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-lang"}, false)
	if len(res.NotFound) > 0 || len(res.NoPackage) > 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}

	if !slices.Contains(res.Packages, "postgresql-18-matrix-ext") {
		t.Fatalf("expected native u26 matrix package in %v", res.Packages)
	}
	if slices.Contains(res.Packages, "postgresql-18-repo-ext") {
		t.Fatalf("known u26 should not fall back to repo metadata when matrix is present: %v", res.Packages)
	}
}

func TestResolveCategoryAliasNoPackage(t *testing.T) {
	extHidden := newTestCategoryExt(100, "hidden_etl", "hidden_etl", "ETL", []string{"el9i:18:A:t:1:G:1.0"})
	extHidden.RpmPkg, extHidden.RpmRepo, extHidden.RpmPg = "hidden_etl_$v", "PGDG", []string{"18"}

	cleanup := withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{extHidden})
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"pg18-etl"}, false)
	if len(res.NotFound) != 0 {
		t.Fatalf("expected no not_found entries, got %v", res.NotFound)
	}
	if !reflect.DeepEqual(res.NoPackage, []string{"pg18-etl"}) {
		t.Fatalf("expected no_package=[pg18-etl], got %v", res.NoPackage)
	}
}

func TestCategoryResolutionObservesReloadedCatalog(t *testing.T) {
	e := newTestCategoryExt(1, "fixture", "fixture", "TIME", []string{"el9i:18:A:f:1:G:1.0"})
	e.RpmPkg, e.RpmRepo, e.RpmPg = "fixture_$v", "PGDG", []string{"18"}
	t.Cleanup(withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", []*Extension{e}))
	if got := ResolveExtensionPackages(18, []string{"pg18-time"}, false); !slices.Equal(got.Packages, []string{"fixture_18"}) {
		t.Fatalf("before reload: %+v", got)
	}
	if err := Catalog.Load([]byte("header\n")); err != nil {
		t.Fatal(err)
	}
	if got := ResolveExtensionPackages(18, []string{"pg18-time"}, false); len(got.Packages) != 0 || !slices.Equal(got.NoPackage, []string{"pg18-time"}) {
		t.Fatalf("after reload: %+v", got)
	}
}

func TestConcurrentPackageAliasResolution(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroEL, "9", "el9", "amd64", newEmptyTestCatalog()))
	for _, name := range []string{"agens", "agensgraph"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := ResolveInstallPackages(17, []string{name}, false)
			if !slices.Equal(got.Packages, []string{"agensgraph-17"}) {
				t.Errorf("%s resolved to %v", name, got.Packages)
			}
		})
	}
}
