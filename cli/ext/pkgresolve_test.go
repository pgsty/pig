package ext

import (
	"fmt"
	"pig/internal/pgver"
	"reflect"
	"testing"

	"pig/internal/config"
)

func withResolveTestEnv(t *testing.T, osType, osVersion string, catalog *ExtensionCatalog) func() {
	t.Helper()

	oldOSType := config.OSType
	oldOSVersion := config.OSVersion
	oldCatalog := Catalog

	config.OSType = osType
	config.OSVersion = osVersion
	Catalog = catalog

	return func() {
		config.OSType = oldOSType
		config.OSVersion = oldOSVersion
		Catalog = oldCatalog
	}
}

func withResolveAliasTestEnv(t *testing.T, osType, osVersion, osCode, osArch string, catalog *ExtensionCatalog) func() {
	t.Helper()

	oldOSType := config.OSType
	oldOSVersion := config.OSVersion
	oldOSCode := config.OSCode
	oldOSArch := config.OSArch
	oldCatalog := Catalog

	config.OSType = osType
	config.OSVersion = osVersion
	config.OSCode = osCode
	config.OSArch = osArch
	Catalog = catalog

	return func() {
		config.OSType = oldOSType
		config.OSVersion = oldOSVersion
		config.OSCode = oldOSCode
		config.OSArch = oldOSArch
		Catalog = oldCatalog
	}
}

func newTestCatalog(ext *Extension) *ExtensionCatalog {
	return &ExtensionCatalog{
		Extensions: []*Extension{ext},
		ExtNameMap: map[string]*Extension{
			ext.Name: ext,
		},
		ExtPkgMap: map[string]*Extension{
			ext.Pkg: ext,
		},
		Dependency: map[string][]string{},
	}
}

func newEmptyTestCatalog() *ExtensionCatalog {
	return &ExtensionCatalog{
		Extensions: []*Extension{},
		ExtNameMap: map[string]*Extension{},
		ExtPkgMap:  map[string]*Extension{},
		Dependency: map[string][]string{},
	}
}

func TestSplitNameVersion(t *testing.T) {
	name, version := splitNameVersion("postgis=3.5.0", true)
	if name != "postgis" || version != "3.5.0" {
		t.Fatalf("unexpected split for single '=': %q %q", name, version)
	}

	name, version = splitNameVersion("postgis=3.5.0=extra", true)
	if name != "postgis=3.5.0=extra" || version != "" {
		t.Fatalf("unexpected split for multiple '=': %q %q", name, version)
	}

	name, version = splitNameVersion("postgis=3.5.0", false)
	if name != "postgis=3.5.0" || version != "" {
		t.Fatalf("unexpected split when parse disabled: %q %q", name, version)
	}
}

func TestResolveExtensionPackagesWithVersionSpec(t *testing.T) {
	ext := &Extension{
		Name:   "test_ext",
		Pkg:    "test_pkg",
		Lead:   true,
		RpmPkg: "test_ext_$v",
	}
	cleanup := withResolveTestEnv(t, config.DistroEL, "9", newTestCatalog(ext))
	defer cleanup()

	res := ResolveExtensionPackages(17, []string{"test_ext=1.2.3"}, true)
	if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	if len(res.Packages) != 1 {
		t.Fatalf("expected 1 package, got %d (%v)", len(res.Packages), res.Packages)
	}
	if res.Packages[0] != "test_ext_17-1.2.3" {
		t.Fatalf("unexpected package: %s", res.Packages[0])
	}
	if res.PackageOwner[res.Packages[0]] != "test_ext" {
		t.Fatalf("unexpected owner for %s: %s", res.Packages[0], res.PackageOwner[res.Packages[0]])
	}
}

func TestResolveExtensionPackagesBetaPGDirectExtension(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	ext := &Extension{
		Name:   "test_ext",
		Pkg:    "test_pkg",
		Lead:   true,
		RpmPkg: "test_ext_$v",
	}
	cleanup := withResolveTestEnv(t, config.DistroEL, "9", newTestCatalog(ext))
	defer cleanup()

	res := ResolveExtensionPackages(pgver.BetaMajor, []string{"test_ext"}, false)
	if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	if len(res.Packages) != 1 {
		t.Fatalf("expected 1 package, got %d (%v)", len(res.Packages), res.Packages)
	}
	if want := fmt.Sprintf("test_ext_%d", pgver.BetaMajor); res.Packages[0] != want {
		t.Fatalf("unexpected package: %s", res.Packages[0])
	}
}

func TestResolveExtensionPackagesAlias(t *testing.T) {
	ext := &Extension{
		Name:   "dummy",
		Pkg:    "dummy",
		Lead:   true,
		RpmPkg: "dummy_$v",
	}
	cleanup := withResolveTestEnv(t, config.DistroEL, "9", newTestCatalog(ext))
	defer cleanup()

	res := ResolveExtensionPackages(17, []string{"pg17"}, false)
	if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	if len(res.Packages) == 0 {
		t.Fatal("expected alias pg17 to resolve to packages")
	}
	for _, pkg := range res.Packages {
		if res.PackageOwner[pkg] != "pg17" {
			t.Fatalf("unexpected owner for %s: %s", pkg, res.PackageOwner[pkg])
		}
	}
}

func TestResolveExtensionPackagesNormalizesLegacyInfraAliases(t *testing.T) {
	legacy := []string{
		"blackbox_exporter",
		"kafka_exporter",
		"keepalived_exporter",
		"mongodb_exporter",
		"mysqld_exporter",
		"nginx_exporter",
		"node_exporter",
		"pg_exporter",
		"pg_timetable",
		"pgbackrest_exporter",
		"redis_exporter",
		"zfs_exporter",
	}
	canonical := []string{
		"blackbox-exporter",
		"kafka-exporter",
		"keepalived-exporter",
		"mongodb-exporter",
		"mysqld-exporter",
		"nginx-exporter",
		"node-exporter",
		"pg-exporter",
		"pg-timetable",
		"pgbackrest-exporter",
		"redis-exporter",
		"zfs-exporter",
	}
	tests := []struct {
		name     string
		osType   string
		osCode   string
		ivoryOld string
	}{
		{name: "el", osType: config.DistroEL, osCode: "el9", ivoryOld: "ivorysql5"},
		{name: "deb", osType: config.DistroDEB, osCode: "u24", ivoryOld: "ivorysql-5"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withResolveAliasTestEnv(t, tt.osType, "", tt.osCode, "amd64", newEmptyTestCatalog())
			defer cleanup()

			names := append(append([]string{}, legacy...), tt.ivoryOld)
			want := append(append([]string{}, canonical...), "ivorysql-18")
			res := ResolveExtensionPackages(18, names, false)
			if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
				t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
			}
			if !reflect.DeepEqual(res.Packages, want) {
				t.Fatalf("normalized packages = %v, want %v", res.Packages, want)
			}
		})
	}
}

func TestResolveExtensionPackagesStaticAliasOverridesPackageAlias(t *testing.T) {
	ivory := &Extension{
		Name:   "ivorysql_ora",
		Pkg:    "ivorysql",
		Lead:   true,
		RpmPkg: "ivorysql-$v",
	}
	cleanup := withResolveAliasTestEnv(t, config.DistroEL, "9", "el9", "amd64", newTestCatalog(ivory))
	defer cleanup()

	res := ResolveExtensionPackages(18, []string{"ivorysql"}, false)
	want := []string{"ivorysql-18", "ivorysql-18-contrib"}
	if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
		t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
	}
	if !reflect.DeepEqual(res.Packages, want) {
		t.Fatalf("ivorysql packages = %v, want %v", res.Packages, want)
	}

	direct := ResolveExtensionPackages(18, []string{"ivorysql_ora"}, false)
	if !reflect.DeepEqual(direct.Packages, []string{"ivorysql-18"}) {
		t.Fatalf("exact extension packages = %v, want [ivorysql-18]", direct.Packages)
	}
}

func TestResolveInstallPackagesTranslateAndVersion(t *testing.T) {
	ext := &Extension{
		Name:   "test_ext",
		Pkg:    "test_pkg",
		Lead:   true,
		DebPkg: "postgresql-$v-test-ext",
	}
	cleanup := withResolveTestEnv(t, config.DistroDEB, "12", newTestCatalog(ext))
	defer cleanup()

	res := ResolveInstallPackages(17, []string{"test_pkg=2.0.0"}, false)
	if len(res.Packages) != 1 {
		t.Fatalf("expected 1 package, got %d (%v)", len(res.Packages), res.Packages)
	}
	if res.Packages[0] != "postgresql-17-test-ext=2.0.0*" {
		t.Fatalf("unexpected package: %s", res.Packages[0])
	}
	if res.PackageOwner[res.Packages[0]] != "test_ext" {
		t.Fatalf("unexpected owner: %s", res.PackageOwner[res.Packages[0]])
	}
}

func TestResolveInstallPackagesNoTranslation(t *testing.T) {
	cleanup := withResolveTestEnv(t, config.DistroDEB, "12", newTestCatalog(&Extension{
		Name:   "test_ext",
		Pkg:    "test_pkg",
		Lead:   true,
		DebPkg: "postgresql-$v-test-ext",
	}))
	defer cleanup()

	res := ResolveInstallPackages(17, []string{"nginx=1.2.3 "}, true)
	if len(res.Packages) != 1 {
		t.Fatalf("expected 1 package, got %d (%v)", len(res.Packages), res.Packages)
	}
	if res.Packages[0] != "nginx=1.2.3*" {
		t.Fatalf("unexpected package: %s", res.Packages[0])
	}
	if res.PackageOwner[res.Packages[0]] != "nginx" {
		t.Fatalf("unexpected owner: %s", res.PackageOwner[res.Packages[0]])
	}
}

func TestResolveInstallPackagesRawPreservesOperandBoundaries(t *testing.T) {
	cleanup := withResolveTestEnv(t, config.DistroDEB, "12", newEmptyTestCatalog())
	defer cleanup()

	rawRes := ResolveInstallPackages(18, []string{"two words", "foo$v", "a,b"}, true)
	wantRaw := []string{"two words", "foo$v", "a,b"}
	if !reflect.DeepEqual(rawRes.Packages, wantRaw) {
		t.Fatalf("noTranslation=true packages = %#v, want %#v", rawRes.Packages, wantRaw)
	}

	normalRes := ResolveInstallPackages(18, []string{"two words", "foo$v", "a,b"}, false)
	wantNormal := []string{"two", "words", "foo18", "a", "b"}
	if !reflect.DeepEqual(normalRes.Packages, wantNormal) {
		t.Fatalf("noTranslation=false packages = %#v, want %#v", normalRes.Packages, wantNormal)
	}
}

func TestValidateInstallPackageNamesRejectsOptionAndAPTRemovalSuffix(t *testing.T) {
	if err := ValidateInstallPackageNames([]string{"postgresql-18-"}, true); err == nil {
		t.Fatal("expected APT trailing '-' operand to be rejected")
	}
	if err := ValidateInstallPackageNames([]string{"pkg-"}, false); err != nil {
		t.Fatalf("non-APT trailing '-' should not trigger APT removal guard: %v", err)
	}
	if err := ValidateInstallPackageNames([]string{" --opt"}, false); err == nil {
		t.Fatal("expected leading '-' operand to be rejected")
	}
	if err := ValidatePackageNames([]string{"-x"}); err == nil {
		t.Fatal("expected leading '-' to be rejected by ValidatePackageNames")
	}
}

func TestApplyPackageVersionDebWildcardOnlyForExplicitPin(t *testing.T) {
	cleanup := withResolveTestEnv(t, config.DistroDEB, "12", newEmptyTestCatalog())
	defer cleanup()

	if got := applyPackageVersion("postgresql-17-test-ext", "2.0.0"); got != "postgresql-17-test-ext=2.0.0*" {
		t.Fatalf("applyPackageVersion with explicit DEB pin = %q", got)
	}
	if got := applyPackageVersion("postgresql-17-test-ext", ""); got != "postgresql-17-test-ext" {
		t.Fatalf("applyPackageVersion without version should not add wildcard, got %q", got)
	}
}

func TestResolveExtensionPackagesDeduplicatesAcrossRequests(t *testing.T) {
	ext := &Extension{
		Name:   "test_ext",
		Pkg:    "test_pkg",
		Lead:   true,
		RpmPkg: "test_ext_$v",
	}
	cleanup := withResolveTestEnv(t, config.DistroEL, "9", newTestCatalog(ext))
	defer cleanup()

	res := ResolveExtensionPackages(17, []string{"test_ext", "test_ext"}, false)
	if len(res.Packages) != 1 {
		t.Fatalf("expected deduplicated package list length 1, got %d (%v)", len(res.Packages), res.Packages)
	}
	if res.Packages[0] != "test_ext_17" {
		t.Fatalf("unexpected package: %s", res.Packages[0])
	}
}

func TestResolveExtensionPackagesKeepsFirstOwnerOnDuplicatePackage(t *testing.T) {
	catalog := &ExtensionCatalog{
		Extensions: []*Extension{},
		ExtNameMap: map[string]*Extension{},
		ExtPkgMap:  map[string]*Extension{},
		Dependency: map[string][]string{},
	}
	cleanup := withResolveTestEnv(t, config.DistroEL, "9", catalog)
	defer cleanup()

	res := ResolveExtensionPackages(17, []string{"pg17", "pgsql"}, false)
	if len(res.Packages) == 0 {
		t.Fatal("expected alias resolution to produce packages")
	}

	if owner := res.PackageOwner["postgresql17"]; owner != "pg17" {
		t.Fatalf("expected first owner pg17 for duplicated package postgresql17, got %q", owner)
	}
}

func TestResolveOrioleDBAliasUsesTargetPGVersion(t *testing.T) {
	tests := []struct {
		name      string
		osType    string
		osVersion string
		osCode    string
		pgVer     int
		want      []string
	}{
		{
			name:      "el_pg16",
			osType:    config.DistroEL,
			osVersion: "9",
			osCode:    "el9",
			pgVer:     16,
			want:      []string{"orioledb-16"},
		},
		{
			name:      "el_pg18",
			osType:    config.DistroEL,
			osVersion: "9",
			osCode:    "el9",
			pgVer:     18,
			want:      []string{"orioledb-18"},
		},
		{
			name:      "deb_pg16",
			osType:    config.DistroDEB,
			osVersion: "24",
			osCode:    "u24",
			pgVer:     16,
			want:      []string{"orioledb-16"},
		},
		{
			name:      "deb_pg18",
			osType:    config.DistroDEB,
			osVersion: "24",
			osCode:    "u24",
			pgVer:     18,
			want:      []string{"orioledb-18"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cleanup := withResolveAliasTestEnv(t, tt.osType, tt.osVersion, tt.osCode, "amd64", newEmptyTestCatalog())
			defer cleanup()

			res := ResolveExtensionPackages(tt.pgVer, []string{"orioledb"}, false)
			if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
				t.Fatalf("unexpected resolution errors: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
			}
			if !reflect.DeepEqual(res.Packages, tt.want) {
				t.Fatalf("unexpected packages: want %v, got %v", tt.want, res.Packages)
			}
			for _, pkg := range res.Packages {
				if res.PackageOwner[pkg] != "orioledb" {
					t.Fatalf("unexpected owner for %s: %s", pkg, res.PackageOwner[pkg])
				}
			}
		})
	}
}
