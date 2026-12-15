package ext

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/internal/pgver"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func loadEmbeddedCatalogForTest(t *testing.T) *ExtensionCatalog {
	t.Helper()

	ec := &ExtensionCatalog{}
	if err := ec.Load(nil); err != nil {
		t.Fatalf("failed to load embedded catalog: %v", err)
	}
	return ec
}

func TestEmbeddedCatalogCountsEveryRecord(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	origCatalog, origShowPkg := Catalog, ShowPkg
	Catalog, ShowPkg = ec, false
	t.Cleanup(func() { Catalog, ShowPkg = origCatalog, origShowPkg })

	want := len(ec.Extensions)
	if ec.ExtensionCount() != want {
		t.Fatalf("ExtensionCount() = %d, want all %d catalog records", ec.ExtensionCount(), want)
	}
	result := ListExtensions("", 0)
	data, ok := result.Data.(*ExtensionListData)
	if !ok || data.Count != want || len(data.Extensions) != want {
		t.Fatalf("default list = %#v, want %d records", result.Data, want)
	}
	utilityFound := false
	for _, item := range data.Extensions {
		if item.Name == "pg_relation_sql" {
			utilityFound = true
		}
	}
	if !utilityFound {
		t.Fatal("default list must include pg_relation_sql")
	}
	if !strings.Contains(data.Text(), fmt.Sprintf("(%d Rows)", want)) {
		t.Fatal("text list must report the full catalog count")
	}
	availability := GetExtensionAvailability(nil).Data.(*ExtensionAvailData).Text()
	if !strings.Contains(availability, fmt.Sprintf("with %d extensions", want)) {
		t.Fatal("availability summary must report the full catalog count")
	}
}

func countAvailableEntriesByOS(ec *ExtensionCatalog) map[string]int {
	counts := make(map[string]int)
	if ec == nil {
		return counts
	}
	for _, ext := range ec.Extensions {
		if ext == nil {
			continue
		}
		for _, entry := range ext.GetPkgMatrix() {
			if entry != nil && entry.State == PkgAvail {
				counts[entry.OS]++
			}
		}
	}
	return counts
}

func TestEmbeddedCatalogRetainsSupportedAvailabilityCoverage(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	counts := countAvailableEntriesByOS(ec)

	for _, osCode := range []string{"d12", "el9", "u22", "u24", "u26"} {
		if counts[osCode] == 0 {
			t.Fatalf("expected embedded catalog to retain non-zero available entries for %s, got counts=%v", osCode, counts)
		}
	}
}

func TestEmbeddedOpenHaloCatalog(t *testing.T) {
	extension := loadEmbeddedCatalogForTest(t).ExtNameMap["aux_mysql"]
	if extension == nil || extension.Version != "2.0" || !extension.NeedLoad || extension.GetExtraString("lib") != "aux_mysql" {
		t.Fatalf("expected the preloaded aux_mysql 2.0 extension, got %+v", extension)
	}
	for _, majors := range [][]string{extension.PgVer, extension.RpmPg, extension.DebPg} {
		if !slices.Equal(majors, []string{"19"}) {
			t.Fatalf("unexpected OpenHalo majors %v", majors)
		}
	}
	if extension.RpmPkg != "openhalodb-$v" || extension.DebPkg != "openhalodb-$v" || extension.Source != "openhalodb-19.0.0.tar.gz" {
		t.Fatalf("unexpected OpenHalo packages or source: %q, %q, %q", extension.RpmPkg, extension.DebPkg, extension.Source)
	}
	ops := extension.ToInfoData().Operations
	if ops.Install != "pig ext add openhalo-19" || !strings.Contains(ops.Build, "pig build pkg openhalo-19") || !strings.Contains(extension.FormatInfo(), ops.Install) {
		t.Fatalf("expected versioned OpenHalo install and build instructions, got %+v", ops)
	}
	matrix := extension.GetPkgMatrix()
	for _, osCode := range []string{"el9", "el10", "d12", "d13", "u22", "u24", "u26"} {
		for _, arch := range []string{"amd64", "arm64"} {
			cell := matrix.Get(osCode, arch, 19)
			if cell == nil || cell.State != PkgAvail || cell.Version != "19.0.0" || !cell.Hide {
				t.Errorf("%s/%s PG19 OpenHalo kernel availability = %+v", osCode, arch, cell)
			}
		}
	}
}

func TestCachedOpenHaloCatalogSelectsTheCurrentKernel(t *testing.T) {
	record := make([]string, 41)
	record[0], record[1], record[2], record[13] = "9420", "aux_mysql", "openhalo", "t"
	record[9], record[21], record[27], record[32] = "1.5", "{14}", "openhalodb-$v", "openhalodb-$v"
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	if err := w.WriteAll([][]string{make([]string, 41), record}); err != nil {
		t.Fatal(err)
	}
	var catalog ExtensionCatalog
	if err := catalog.Load(buf.Bytes()); err != nil {
		t.Fatal(err)
	}
	row := catalog.ExtNameMap["aux_mysql"]
	if row != catalog.ExtPkgMap["openhalo"] || row.Version != "2.0" || row.RpmPkg != "openhalodb-$v" || row.GetPkgMatrix() == nil {
		t.Fatalf("stale OpenHalo metadata was retained: %+v", row)
	}

	// Older PG19 catalogs can supply a newer extension version with a literal package name.
	record[9], record[21], record[27], record[32] = "2.1", "{19}", OpenHaloPackage, OpenHaloPackage
	row, err := parseCatalogExtension(record)
	if err != nil || row.Version != "2.1" || row.RpmPkg != OpenHaloPackage || row.DebPkg != OpenHaloPackage {
		t.Fatalf("current OpenHalo metadata = %+v, err = %v", row, err)
	}
}

func TestCachedPGTDECatalogSelectsTheCurrentKernel(t *testing.T) {
	header, err := csv.NewReader(bytes.NewReader(embedExtensionData)).Read()
	if err != nil {
		t.Fatal(err)
	}
	shipped := loadEmbeddedCatalogForTest(t).ExtNameMap["pg_tde"]
	const pattern = "pgtde-$v"
	for _, tc := range []struct {
		name, repo, majors, version, rpm, deb, source string
		legacy                                        bool
	}{
		{"percona kernel", "PIGSTY", "{18,17}", "2.1", "percona-postgresql$v", "percona-postgresql-$v", "", true},
		{"single tarball", "PIGSTY", "{18}", "2.2.1", pattern, pattern, "percona-pg_tde18-2.2.1.tar.gz", true},
		{"combined sources", "PIGSTY", "{18}", "2.2.2", pattern, pattern, "percona-postgresql-18.6.tar.gz percona-pg_tde18-2.2.2.tar.gz pgtde-pg-config", true},
		{"updated catalog", "PIGSTY", "{19,18}", "2.4", pattern, pattern, "release.sources.sha256", false},
		{"maintained 18-only recipe", "PIGSTY", "{18}", "2.2.2", pattern, pattern, "percona-pg_tde18-2.2.2.tar.gz pgtde-18.8.sources.sha256", false},
		{"custom provider", "LOCAL", "{18,17}", "2.1", "percona-postgresql$v", "percona-postgresql-$v", "local.tar.gz", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]string{
				"id": "7500", "name": "pg_tde", "pkg": "pg_tde", "lead": "t", "repo": tc.repo,
				"pg_ver": tc.majors, "version": tc.version, "rpm_pkg": tc.rpm, "deb_pkg": tc.deb, "source": tc.source,
			}
			record := make([]string, len(header))
			for i, key := range header {
				record[i] = fields[key]
			}
			var data bytes.Buffer
			if err := csv.NewWriter(&data).WriteAll([][]string{header, record}); err != nil {
				t.Fatal(err)
			}
			var catalog ExtensionCatalog
			if err := catalog.Load(data.Bytes()); err != nil {
				t.Fatal(err)
			}
			row := catalog.ExtNameMap["pg_tde"]
			if row == nil || row != catalog.ExtPkgMap["pg_tde"] {
				t.Fatal("pg_tde must have the same extension and package catalog entry")
			}
			if !tc.legacy {
				if row.Version != tc.version || row.Source != tc.source || row.RpmPkg != tc.rpm || row.DebPkg != tc.deb {
					t.Fatalf("unexpected change to current catalog entry: version %s, source %q, providers %s/%s", row.Version, row.Source, row.RpmPkg, row.DebPkg)
				}
				return
			}
			if row.Source != shipped.Source || row.Version != shipped.Version || row.GetPkgMatrix() == nil {
				t.Fatalf("legacy row still in use: version %s, sources %q", row.Version, row.Source)
			}
			t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "12", "d12", "arm64", &catalog))
			names := []string{"pg_tde"}
			got := ResolveInstallPackages(19, names, false)
			imports, failed, invalid := resolveImportPackages(newPackageAliases(&catalog), 19, names)
			want := []string{"pgtde-19"}
			if !slices.Equal(got.Packages, want) || !slices.Equal(imports, want) || len(failed) > 0 || invalid != "" {
				t.Fatalf("PG19 install = %v, import = %v, failed = %v, invalid = %q", got.Packages, imports, failed, invalid)
			}
			blocked := checkRemovalSafety(19, ResolveExtensionPackages(19, names, false))
			if len(blocked) != 1 || blocked[0].Package != want[0] {
				t.Fatalf("pg_tde removal must protect the selected kernel: %+v", blocked)
			}
		})
	}
}

func TestEmbeddedCatalogAvailabilityMatrixRendersU26Rows(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	ext := ec.ExtNameMap["postgis"]
	if ext == nil {
		t.Fatal("expected embedded catalog to include postgis")
	}

	origCatalog := Catalog
	Catalog = ec
	defer func() { Catalog = origCatalog }()

	text := buildExtensionAvailData(ext).Text()
	if !strings.Contains(text, "u26.x86_64") {
		t.Fatalf("expected availability matrix to render u26.x86_64 row, got:\n%s", text)
	}
	if !strings.Contains(text, "u26.aarch64") {
		t.Fatalf("expected availability matrix to render u26.aarch64 row, got:\n%s", text)
	}
}

func TestEmbeddedCatalogPGAuditPackageResolution(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	for _, osCode := range []string{"el8", "el9", "el10"} {
		for _, arch := range []string{"amd64", "arm64"} {
			t.Run(osCode+"/"+arch, func(t *testing.T) {
				t.Cleanup(withCategoryAliasTestEnv(t, config.DistroEL, osCode, arch, ec.Extensions))
				// Retired PG 14 still supports direct package resolution without legacy names.
				t.Run("pg14/pgaudit", func(t *testing.T) {
					for _, res := range []*PackageResolveResult{
						ResolveExtensionPackages(14, []string{"pgaudit"}, false),
						ResolveInstallPackages(14, []string{"pgaudit"}, false),
					} {
						if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
							t.Fatalf("resolution failed: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
						}
						if !slices.Equal(res.Packages, []string{"pgaudit_14"}) {
							t.Fatalf("direct pg14 pgaudit = %v, want [pgaudit_14]", res.Packages)
						}
					}
				})

				for _, pgVer := range pgver.ActiveForOS(osCode) {
					want := fmt.Sprintf("pgaudit_%d", pgVer)
					for _, name := range []string{"pgaudit", fmt.Sprintf("pg%d-sec", pgVer), "pgsql-sec"} {
						t.Run(fmt.Sprintf("pg%d/%s", pgVer, name), func(t *testing.T) {
							for _, res := range []*PackageResolveResult{
								ResolveExtensionPackages(pgVer, []string{name}, false),
								ResolveInstallPackages(pgVer, []string{name}, false),
							} {
								if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
									t.Fatalf("resolution failed: not_found=%v no_package=%v", res.NotFound, res.NoPackage)
								}
								if !slices.Contains(res.Packages, want) {
									t.Fatalf("packages = %v, want normalized package %s", res.Packages, want)
								}
								for _, legacy := range []string{"pgaudit16_14", "pgaudit17_15"} {
									if slices.Contains(res.Packages, legacy) {
										t.Fatalf("packages still contain legacy name %s", legacy)
									}
								}
								if name == "pgaudit" && len(res.Packages) != 1 {
									t.Fatalf("direct pgaudit request = %v, want only %s", res.Packages, want)
								}
							}
						})
					}
				}
			})
		}
	}
}

func TestEmbeddedCatalogPostGISPackageResolution(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	platforms := []struct {
		osType, osCode, postgis, standardizer, geocoder string
		versions                                        []int
	}{
		{config.DistroEL, "el8", "postgis37_%d", "address_standardizer_%d", "postgis_tiger_geocoder_%d", []int{15, 16, 17, 18}},
		{config.DistroEL, "el9", "postgis37_%d", "address_standardizer_%d", "postgis_tiger_geocoder_%d", []int{15, 16, 17, 18, 19}},
		{config.DistroDEB, "u24", "postgresql-%d-postgis-3", "postgresql-%d-address-standardizer", "postgresql-%d-postgis-tiger-geocoder", []int{15, 16, 17, 18, 19}},
	}
	for _, platform := range platforms {
		t.Run(platform.osCode, func(t *testing.T) {
			t.Cleanup(withCategoryAliasTestEnv(t, platform.osType, platform.osCode, "amd64", ec.Extensions))
			t.Run("pg14/direct", func(t *testing.T) {
				names := []string{"postgis", "postgis_topology", "postgis_raster", "postgis_sfcgal", "address_standardizer", "address_standardizer_data_us"}
				want := []string{fmt.Sprintf(platform.postgis, 14), fmt.Sprintf(platform.standardizer, 14)}
				for _, res := range []*PackageResolveResult{
					ResolveExtensionPackages(14, names, false),
					ResolveInstallPackages(14, names, false),
				} {
					if len(res.NotFound) != 0 || len(res.NoPackage) != 0 || !slices.Equal(res.Packages, want) {
						t.Fatalf("direct pg14 packages = %v (not_found=%v no_package=%v), want %v", res.Packages, res.NotFound, res.NoPackage, want)
					}
				}
			})
			for _, pgVer := range platform.versions {
				t.Run(fmt.Sprintf("pg%d", pgVer), func(t *testing.T) {
					names := []string{"postgis", "postgis_topology", "postgis_raster", "postgis_sfcgal", "address_standardizer", "address_standardizer_data_us"}
					want := []string{fmt.Sprintf(platform.postgis, pgVer), fmt.Sprintf(platform.standardizer, pgVer)}
					geocoder := fmt.Sprintf(platform.geocoder, pgVer)
					if pgVer >= 16 {
						names = append(names, "postgis_tiger_geocoder")
						want = append(want, geocoder)
					}
					for _, res := range []*PackageResolveResult{
						ResolveExtensionPackages(pgVer, names, false),
						ResolveInstallPackages(pgVer, names, false),
					} {
						if len(res.NotFound) != 0 || len(res.NoPackage) != 0 || !slices.Equal(res.Packages, want) {
							t.Fatalf("direct packages = %v (not_found=%v no_package=%v), want %v", res.Packages, res.NotFound, res.NoPackage, want)
						}
					}
					for _, alias := range []string{fmt.Sprintf("pg%d-gis", pgVer), "pgsql-gis"} {
						res := ResolveExtensionPackages(pgVer, []string{alias}, false)
						if len(res.NotFound) != 0 || len(res.NoPackage) != 0 {
							t.Fatalf("%s failed: not_found=%v no_package=%v", alias, res.NotFound, res.NoPackage)
						}
						for _, pkg := range want {
							if !slices.Contains(res.Packages, pkg) {
								t.Fatalf("%s packages = %v, missing %s", alias, res.Packages, pkg)
							}
						}
						if pgVer < 16 && slices.Contains(res.Packages, geocoder) {
							t.Fatalf("%s includes unsupported geocoder package %s", alias, geocoder)
						}
					}
				})
			}
			if platform.osCode == "el8" {
				res := ResolveExtensionPackages(19, []string{"pg19-gis"}, false)
				if !slices.Contains(res.NoPackage, "pg19-gis") {
					t.Fatalf("expected pg19-gis to have no package on el8, got packages=%v no_package=%v", res.Packages, res.NoPackage)
				}
			}
		})
	}
}

func TestEmbeddedCatalogPG19ContribAndActiveAvailabilityWindow(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	origCatalog := Catalog
	Catalog = ec
	t.Cleanup(func() { Catalog = origCatalog })

	planAdvice := ec.ExtNameMap["pg_plan_advice"]
	stashAdvice := ec.ExtNameMap["pg_stash_advice"]
	if planAdvice == nil || stashAdvice == nil {
		t.Fatalf("expected pg_plan_advice and pg_stash_advice in embedded catalog, got %v / %v", planAdvice, stashAdvice)
	}
	if !planAdvice.Contrib || !planAdvice.HasLib || planAdvice.NeedDDL {
		t.Fatalf("pg_plan_advice must be a contrib shared-library module with NeedDDL=false, got Contrib=%v HasLib=%v NeedDDL=%v", planAdvice.Contrib, planAdvice.HasLib, planAdvice.NeedDDL)
	}
	if !stashAdvice.Contrib || !stashAdvice.NeedDDL {
		t.Fatalf("pg_stash_advice must be a contrib DDL extension, got Contrib=%v NeedDDL=%v", stashAdvice.Contrib, stashAdvice.NeedDDL)
	}

	t.Run("el9_contrib", func(t *testing.T) {
		t.Cleanup(withCategoryAliasTestEnv(t, config.DistroEL, "el9", "amd64", ec.Extensions))
		res := ResolveExtensionPackages(19, []string{"pg_plan_advice", "pg_stash_advice"}, false)
		if len(res.NotFound) != 0 || len(res.NoPackage) != 0 || !slices.Equal(res.Packages, []string{"postgresql19-contrib"}) {
			t.Fatalf("EL9 PG19 contrib resolution = %+v, want [postgresql19-contrib]", res)
		}
	})

	t.Run("u24_contrib", func(t *testing.T) {
		t.Cleanup(withCategoryAliasTestEnv(t, config.DistroDEB, "u24", "amd64", ec.Extensions))
		res := ResolveExtensionPackages(19, []string{"pg_plan_advice", "pg_stash_advice"}, false)
		if len(res.NotFound) != 0 || len(res.NoPackage) != 0 || !slices.Equal(res.Packages, []string{"postgresql-19"}) {
			t.Fatalf("Ubuntu 24 PG19 contrib resolution = %+v, want [postgresql-19]", res)
		}
	})

	for _, platform := range []struct{ typ, code string }{{config.DistroEL, "el9"}, {config.DistroDEB, "u24"}} {
		t.Run(platform.code+"_pg18", func(t *testing.T) {
			t.Cleanup(withCategoryAliasTestEnv(t, platform.typ, platform.code, "amd64", ec.Extensions))
			names := []string{"pg_plan_advice", "pg_stash_advice"}
			res := ResolveExtensionPackages(18, names, false)
			if !slices.Equal(res.NoPackage, names) || len(res.Packages) != 0 {
				t.Fatalf("PG18 resolved PG19-only modules: %+v", res)
			}
		})
	}

	postgisAvail := buildExtensionAvailData(ec.ExtNameMap["postgis"])
	for _, entry := range postgisAvail.Matrix {
		if entry.PG < 15 || entry.PG > 19 {
			t.Fatalf("availability matrix exposed out-of-window PG %d in %+v", entry.PG, entry)
		}
	}
	if !strings.Contains(postgisAvail.Summary, "/80 avail") {
		t.Fatalf("expected active 16-target x 5-PG summary (/80 avail), got %q", postgisAvail.Summary)
	}
	if !strings.Contains(postgisAvail.Text(), "n/a") {
		t.Fatalf("expected postgis availability table to show n/a for el8 PG 19 slots")
	}

	// IvorySQL ships its own PG19 kernel on both EL8 architectures.
	pg19ByOS := make(map[string]int)
	el8IvorySQL := make(map[string]bool)
	for _, item := range ec.Extensions {
		for _, entry := range item.GetPkgMatrix() {
			if entry == nil || entry.PG != 19 {
				continue
			}
			if entry.State == PkgAvail {
				pg19ByOS[entry.OS]++
			}
			if entry.OS == "el8" {
				if item.Pkg == "ivorysql" {
					if entry.State != PkgAvail || entry.Org != OrgPigsty {
						t.Errorf("expected Pigsty IvorySQL on EL8 %s, got %+v", entry.Arch, entry)
					}
					el8IvorySQL[entry.Arch] = true
				} else if entry.State != PkgNA {
					t.Errorf("expected %s to be N/A on EL8 %s PG19, got %s", item.Name, entry.Arch, entry.State)
				}
			}
		}
	}
	if !el8IvorySQL["amd64"] || !el8IvorySQL["arm64"] {
		t.Fatalf("missing EL8 PG19 IvorySQL architecture in %v", el8IvorySQL)
	}
	for _, osCode := range []string{"el9", "el10", "d12", "d13", "u22", "u24", "u26"} {
		if pg19ByOS[osCode] < 500 {
			t.Fatalf("expected substantial PG 19 matrix availability on %s (>=500 slots), got %d", osCode, pg19ByOS[osCode])
		}
	}
}

func TestEmbeddedCatalogReferentialIntegrity(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	for _, ext := range ec.Extensions {
		if ext == nil {
			continue
		}
		for _, dep := range ext.Requires {
			if ec.ExtNameMap[dep] == nil {
				t.Errorf("extension %q requires unknown extension %q", ext.Name, dep)
			}
		}
		for _, rev := range ext.RequireBy {
			if ec.ExtNameMap[rev] == nil {
				t.Errorf("extension %q require_by references unknown extension %q", ext.Name, rev)
			}
		}
		for _, rel := range ext.SeeAlso {
			if ec.ExtNameMap[rel] == nil {
				t.Errorf("extension %q see_also references unknown extension %q", ext.Name, rel)
			}
		}
	}
}

func TestEmbeddedCatalogOptInPackages(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	for _, name := range []string{"faker", "firebird_fdw", "mysql_fdw", "omnigres", "pg_snakeoil", "pgbson", "pgpdf", "pgroonga", "pgrouting", "plphp", "plruby"} {
		ext := ec.ExtPkgMap[name]
		if ext == nil {
			t.Fatalf("missing package alias %s", name)
		}
		available := ext.GetPkgMatrix().FilterAvailable()
		if len(available) == 0 {
			t.Errorf("no available packages for %s", name)
		}
		for _, cell := range available {
			if !cell.Hide {
				t.Errorf("%s is visible in categories on %s/%s PG%d", name, cell.OS, cell.Arch, cell.PG)
			}
		}
	}
}

func TestOptInPackageAliasResolution(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	for _, tt := range []struct{ osType, osCode, alias, category, want string }{
		{config.DistroEL, "el9", "pgrouting", "gis", "pgrouting_18"},
		{config.DistroEL, "el9", "faker", "lang", "postgresql_faker_18"},
		{config.DistroDEB, "d13", "pg_snakeoil", "sec", "postgresql-18-snakeoil"},
		{config.DistroDEB, "d13", "omni", "feat", "postgresql-18-omnigres"},
		{config.DistroDEB, "d13", "omnigres", "feat", "postgresql-18-omnigres"},
	} {
		t.Run(tt.osCode+"/"+tt.alias, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, tt.osType, "", tt.osCode, "amd64", ec))
			for command, resolve := range map[string]func(int, []string, bool) *PackageResolveResult{
				"install": ResolveInstallPackages,
				"ext":     ResolveExtensionPackages,
			} {
				if direct := resolve(18, []string{tt.alias}, false); !slices.Equal(direct.Packages, []string{tt.want}) {
					t.Errorf("%s %s = %v, want [%s]", command, tt.alias, direct.Packages, tt.want)
				}
				for _, alias := range []string{"pg18-" + tt.category, "pgsql-" + tt.category} {
					packages := resolve(18, []string{alias}, false).Packages
					if len(packages) == 0 || slices.Contains(packages, tt.want) {
						t.Errorf("%s %s = %v, want a populated group without %s", command, alias, packages, tt.want)
					}
				}
			}
		})
	}
}

func TestEmbeddedCatalogPgpoolAdmAndPgVariablesDEBPG19(t *testing.T) {
	ec := loadEmbeddedCatalogForTest(t)
	pgpoolAdm := ec.ExtNameMap["pgpool_adm"]
	pgVariables := ec.ExtNameMap["pg_variables"]
	if pgpoolAdm == nil || pgVariables == nil {
		t.Fatalf("expected pgpool_adm and pg_variables in embedded catalog, got %v / %v", pgpoolAdm, pgVariables)
	}
	if !slices.Contains(pgpoolAdm.DebPg, "19") {
		t.Fatalf("expected pgpool_adm deb_pg to include 19, got %v", pgpoolAdm.DebPg)
	}
	if !slices.Contains(pgVariables.DebPg, "19") {
		t.Fatalf("expected pg_variables deb_pg to include 19, got %v", pgVariables.DebPg)
	}

	pgpoolMatrix := pgpoolAdm.GetPkgMatrix()
	pgVarsMatrix := pgVariables.GetPkgMatrix()
	for _, osCode := range []string{"d12", "d13", "u22", "u24", "u26"} {
		for _, arch := range []string{"amd64", "arm64"} {
			t.Cleanup(withCategoryAliasTestEnv(t, config.DistroDEB, osCode, arch, ec.Extensions))
			if cell := pgpoolMatrix.Get(osCode, arch, 19); cell == nil || cell.State != PkgAvail {
				t.Errorf("pgpool_adm %s/%s PG19 cell = %+v, want PkgAvail", osCode, arch, cell)
			}
			if !pgpoolAdm.Available(19) {
				t.Errorf("pgpool_adm Available(19) = false on %s/%s, want true", osCode, arch)
			}
			if cell := pgVarsMatrix.Get(osCode, arch, 19); cell == nil || cell.State != PkgAvail || cell.Org != OrgPigsty {
				t.Errorf("pg_variables %s/%s PG19 cell = %+v, want an available Pigsty package", osCode, arch, cell)
			}
			if !pgVariables.Available(19) {
				t.Errorf("pg_variables Available(19) = false on %s/%s, want true", osCode, arch)
			}
		}
	}
}

func TestCatalogOperationTargets(t *testing.T) {
	for _, platform := range []struct{ distro, code string }{{config.DistroDEB, "d13"}, {config.DistroEL, "el9"}} {
		t.Run(platform.code, func(t *testing.T) {
			t.Cleanup(withResolveAliasTestEnv(t, platform.distro, "", platform.code, "amd64", loadEmbeddedCatalogForTest(t)))
			for _, entry := range Catalog.Extensions {
				info := entry.ToInfoData()
				if !info.operationsEqual(entry) {
					t.Fatalf("inconsistent operation rendering for %s", entry.Name)
				}
				name := strings.TrimPrefix(info.Operations.Install, "pig ext add ")
				for _, major := range pgver.ActiveForOS(platform.code) {
					target := entry.PackageName(major)
					if target == "" || !entry.Available(major) {
						continue
					}
					got := ResolveExtensionPackages(major, []string{name}, true)
					if !slices.Contains(got.Packages, target) {
						t.Errorf("PG%d %s: %q resolves to %v, missing %s", major, entry.Name, info.Operations.Install, got.Packages, target)
					}
				}
			}
			dev := Catalog.ExtNameMap["pg_statecharts_dev"].ToInfoData().Operations
			if dev.Install != "pig ext add pg_statecharts_dev" || !strings.Contains(dev.Build, "pig build pkg pg_statecharts;") {
				t.Errorf("dev install and source package: %+v", dev)
			}
			uuid := Catalog.ExtNameMap["uuid-ossp"].ToInfoData()
			if uuid.Operations.Create != "CREATE EXTENSION \"uuid-ossp\";" || !strings.Contains(uuid.Text(), uuid.Operations.Create) {
				t.Errorf("uuid-ossp DDL: %+v", uuid.Operations)
			}
			pkgs, failed, invalid := resolveImportPackages(newPackageAliases(Catalog), 18, []string{"vector", "unknown_ext", "pgvector", "vector"})
			if invalid != "" || !slices.Equal(failed, []string{"unknown_ext"}) || !slices.Equal(pkgs, []string{Catalog.ExtNameMap["vector"].PackageName(18)}) {
				t.Errorf("duplicate import: %v, failed=%v, invalid=%q", pkgs, failed, invalid)
			}
		})
	}
}

// Run in a fresh process so test order cannot warm the embedded fallback.
func TestCatalogLoadsOnlyWhenSelected(t *testing.T) {
	const key = "PIG_TEST_LAZY_CATALOG"
	if os.Getenv(key) != "1" {
		child := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCatalogLoadsOnlyWhenSelected$")
		child.Env = append(os.Environ(), key+"=1")
		if text, err := child.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, text)
		}
		return
	}
	if Catalog != embeddedDefault || len(embeddedDefault.Extensions) != 0 {
		t.Fatal("package initialization parsed the extension catalog")
	}
	config.ConfigDir = t.TempDir()
	path := filepath.Join(config.ConfigDir, "extension.csv")
	if err := os.WriteFile(path, []byte("header\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := ReloadCatalog(); err != nil {
		t.Fatal(err)
	}
	if selected := ActiveCatalog(); selected == nil || selected.DataPath != path || len(embeddedDefault.Extensions) != 0 {
		t.Fatal("configured catalog should bypass the default")
	}
	Catalog = embeddedDefault
	results := make(chan *ExtensionCatalog, 16)
	for range cap(results) {
		go func() { results <- ActiveCatalog() }()
	}
	for range cap(results) {
		if got := <-results; got != embeddedDefault || got.ExtNameMap["vector"] == nil || got.DataPath != "embedded" {
			t.Fatal("incomplete embedded catalog")
		}
	}
	if err := ReloadCatalog(); err != nil || ActiveCatalog().DataPath != path {
		t.Fatal("embedded fallback superseded a configured reload")
	}
	Catalog = nil
	if ActiveCatalog() != nil {
		t.Fatal("explicitly disabled catalog was silently reactivated")
	}
}
