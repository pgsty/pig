/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>
*/
package ext

import (
	"encoding/json"
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func withExtResultEnv(t *testing.T, catalog *ExtensionCatalog, pg *PostgresInstall, osType, osCode, osArch, osVer string) {
	t.Helper()
	origCatalog := Catalog
	origPostgres := Postgres
	origOSType := config.OSType
	origOSCode := config.OSCode
	origOSArch := config.OSArch
	origOSVersion := config.OSVersion
	origOSMajor := config.OSMajor
	origShowPkg := ShowPkg
	origFormat := config.OutputFormat
	t.Cleanup(func() {
		Catalog = origCatalog
		Postgres = origPostgres
		config.OSType = origOSType
		config.OSCode = origOSCode
		config.OSArch = origOSArch
		config.OSVersion = origOSVersion
		config.OSMajor = origOSMajor
		ShowPkg = origShowPkg
		config.OutputFormat = origFormat
	})
	Catalog = catalog
	Postgres = pg
	if osType != "" {
		config.OSType = osType
	}
	if osCode != "" {
		config.OSCode = osCode
	}
	if osArch != "" {
		config.OSArch = osArch
	}
	if osVer != "" {
		config.OSVersion = osVer
	}
}

func makeTestCatalog(exts ...*Extension) *ExtensionCatalog {
	c := &ExtensionCatalog{
		Extensions: exts,
		ExtNameMap: make(map[string]*Extension, len(exts)),
		ExtPkgMap:  make(map[string]*Extension, len(exts)),
	}
	for _, e := range exts {
		if e.Name != "" {
			c.ExtNameMap[e.Name] = e
		}
		if e.Pkg != "" && (e.Lead || c.ExtPkgMap[e.Pkg] == nil) {
			c.ExtPkgMap[e.Pkg] = e
		}
	}
	return c
}

/********************
 * Summary & Info Mapping Tests
 ********************/

func TestExtensionToSummary(t *testing.T) {
	var nilExt *Extension
	if nilExt.ToSummary(17) != nil {
		t.Fatal("expected nil summary for nil Extension")
	}

	ext := &Extension{
		Name: "test_ext", Pkg: "test_pkg", Version: "1.0.0",
		Category: "TEST", License: "MIT", Repo: "PIGSTY",
		EnDesc: "A test extension", PgVer: []string{"17", "16"},
	}

	t.Run("unsupported OS falls back to theoretical pg_ver", func(t *testing.T) {
		extWithMatrix := &Extension{
			Name: "test_ext", Pkg: "test_pkg", Lead: true, PgVer: []string{"17"},
			Extra: map[string]interface{}{"matrix": []interface{}{"el9i:17:M:f"}},
		}
		withExtResultEnv(t, makeTestCatalog(extWithMatrix), nil, config.DistroMAC, "a23", "amd64", "")
		if s := extWithMatrix.ToSummary(17); s == nil || s.Status != "available" {
			t.Fatalf("expected status=available on unsupported OS fallback, got %+v", s)
		}
		if s := extWithMatrix.ToSummary(18); s == nil || s.Status != "not_avail" {
			t.Fatalf("expected status=not_avail for unsupported PG version, got %+v", s)
		}
	})

	t.Run("installed status takes precedence", func(t *testing.T) {
		pg := &PostgresInstall{
			MajorVersion: 17,
			ExtensionMap: map[string]*ExtensionInstall{"test_ext": {Extension: ext}},
		}
		withExtResultEnv(t, makeTestCatalog(ext), pg, config.DistroEL, "el9", "amd64", "9")
		if s := ext.ToSummary(17); s == nil || s.Status != "installed" {
			t.Fatalf("expected status=installed, got %+v", s)
		}
	})

	t.Run("matrix availability preferred over RpmPg for child extension", func(t *testing.T) {
		lead := &Extension{
			Name: "lead_ext", Pkg: "lead_pkg", Lead: true, PgVer: []string{"17"},
			Extra: map[string]interface{}{"matrix": []interface{}{"el9i:17:A:f:1:P:1.0.0"}},
			RpmPg: []string{}, RpmPkg: "lead_pkg_$v",
		}
		child := &Extension{
			Name: "child_ext", Pkg: "lead_pkg", Lead: false, LeadExt: "lead_ext",
			PgVer: []string{"17"}, RpmPkg: "lead_pkg_$v",
		}
		withExtResultEnv(t, makeTestCatalog(lead, child), nil, config.DistroEL, "el9", "amd64", "9")
		if s := child.ToSummary(17); s == nil || s.Status != "available" {
			t.Fatalf("expected status=available from lead matrix, got %+v", s)
		}
	})

	t.Run("matrix missing overrides RpmPg", func(t *testing.T) {
		missing := &Extension{
			Name: "test_ext", Pkg: "test_pkg", Lead: true, PgVer: []string{"17"},
			Extra: map[string]interface{}{"matrix": []interface{}{"el9i:17:M:f"}},
			RpmPg: []string{"17"}, RpmPkg: "test_pkg_$v",
		}
		withExtResultEnv(t, makeTestCatalog(missing), nil, config.DistroEL, "el9", "amd64", "9")
		if s := missing.ToSummary(17); s == nil || s.Status != "not_avail" {
			t.Fatalf("expected status=not_avail when matrix says missing, got %+v", s)
		}
	})
}

func TestExtensionToInfoData(t *testing.T) {
	var nilExt *Extension
	if nilExt.ToInfoData() != nil {
		t.Fatal("expected nil info for nil Extension")
	}

	ext := &Extension{
		Name: "test_ext", Pkg: "test_pkg", LeadExt: "test_ext",
		Category: "TEST", License: "MIT", Lang: "C", Version: "1.0.0",
		URL: "https://example.com", EnDesc: "A test extension", ZhDesc: "测试扩展",
		HasLib: true, NeedLoad: true, NeedDDL: true, Relocatable: "t", Trusted: "f",
		Requires: []string{"plpgsql"}, SeeAlso: []string{"other_ext"},
		PgVer: []string{"17", "16"}, Schemas: []string{"public"},
		RpmRepo: "PIGSTY", RpmPkg: "test_ext_$v", RpmVer: "1.0.0", RpmPg: []string{"17", "16"},
		Extra: map[string]interface{}{"lib": "test_lib"},
	}

	info := ext.ToInfoData()
	if info == nil || info.Name != "test_ext" {
		t.Fatalf("unexpected info: %+v", info)
	}
	if info.Properties == nil || !info.Properties.NeedLoad || info.Properties.Relocatable != "t" {
		t.Errorf("unexpected properties: %+v", info.Properties)
	}
	if info.Operations == nil || info.Operations.Config != "shared_preload_libraries = 'test_lib'" || info.Operations.Create != "CREATE EXTENSION test_ext CASCADE;" {
		t.Errorf("unexpected operations: %+v", info.Operations)
	}
	if info.RpmPackage == nil || info.RpmPackage.Repository != "PIGSTY" {
		t.Errorf("unexpected rpm package: %+v", info.RpmPackage)
	}

	// Nil Catalog should not panic and leave RequiredBy empty.
	withExtResultEnv(t, nil, nil, "", "", "", "")
	infoNoCat := ext.ToInfoData()
	if infoNoCat == nil || len(infoNoCat.RequiredBy) > 0 {
		t.Errorf("expected non-nil info with empty RequiredBy when Catalog is nil, got %+v", infoNoCat)
	}
}

/********************
 * Query Result Tests (List / Info / Status / Avail / Scan)
 ********************/

func TestExtensionInfoFallsBackToCollectedDataAfterCatalogReload(t *testing.T) {
	catalog := loadEmbeddedCatalogForTest(t)
	withExtResultEnv(t, catalog, nil, config.DistroEL, "el9", "amd64", "9")
	result := GetExtensionInfo([]string{"postgis"})
	info, ok := result.Data.(*ExtensionInfoData)
	if !ok || !result.Success {
		t.Fatalf("unexpected info result: %+v", result)
	}
	before := result.Text()
	for _, field := range []string{"RPM Package", "DEB Package", info.Operations.Install, info.Operations.Build} {
		if !strings.Contains(before, field) {
			t.Fatalf("catalog detail missing %q", field)
		}
	}
	wire, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	var decoded ExtensionInfoData
	if err := json.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Text() != info.Text() {
		t.Fatal("decoded details did not use the available catalog entry")
	}
	if err := catalog.Load([]byte("header\n")); err != nil {
		t.Fatal(err)
	}
	if after := info.Text(); after != decoded.Text() || !strings.Contains(after, info.Operations.Install) {
		t.Fatal("detached details lost their collected operation")
	}
	if !strings.HasPrefix(decoded.Text(), "Extension: postgis (") {
		t.Fatal("decoded details without a catalog entry lost their compact text format")
	}
}

func TestExtensionInfoUsesRowSelectedByPackage(t *testing.T) {
	first := &Extension{Name: "fixture", Pkg: "package_a", Lead: true, Version: "1", EnDesc: "first build"}
	second := &Extension{Name: "fixture", Pkg: "package_b", Lead: true, Version: "2", EnDesc: "second build"}
	catalog := makeTestCatalog(first, second)
	withExtResultEnv(t, catalog, nil, config.DistroEL, "el9", "amd64", "9")
	result := GetExtensionInfo([]string{first.Pkg})
	info := result.Data.(*ExtensionInfoData)
	if info.Pkg != first.Pkg || !strings.Contains(result.Text(), info.Operations.Install) || strings.Contains(result.Text(), second.Pkg) {
		t.Fatalf("package lookup must display %s, got %s", first.Pkg, result.Text())
	}
	// Reusing a package name and extension name for a newer revision cannot
	// supply extra table fields for the old result.
	first.Version = "3"
	if text := info.Text(); !strings.HasPrefix(text, "Extension: fixture (package_a)") || !strings.Contains(text, "  Version: 1 ") {
		t.Fatalf("expected the collected package and version after replacement, got %s", text)
	}
}

func TestExtensionInfoDecodeIntoCollectedResult(t *testing.T) {
	catalog := loadEmbeddedCatalogForTest(t)
	withExtResultEnv(t, catalog, nil, config.DistroEL, "el9", "amd64", "9")
	second := GetExtensionInfo([]string{"pg_trgm"}).Data.(*ExtensionInfoData)
	for _, codec := range []struct {
		name   string
		encode func(any) ([]byte, error)
		decode func([]byte, any) error
	}{
		{"JSON", json.Marshal, json.Unmarshal},
		{"YAML", yaml.Marshal, yaml.Unmarshal},
	} {
		t.Run(codec.name, func(t *testing.T) {
			first := GetExtensionInfo([]string{"pg_cron"}).Data.(*ExtensionInfoData)
			wire, err := codec.encode(second)
			if err != nil {
				t.Fatal(err)
			}
			if err := codec.decode(wire, first); err != nil {
				t.Fatal(err)
			}
			if first.Text() != second.Text() {
				t.Fatal("decoded result contains display fields from the previous extension")
			}
		})
	}
}

func TestExtensionInfoFullTableReflectsCatalogReload(t *testing.T) {
	catalog := loadEmbeddedCatalogForTest(t)
	withExtResultEnv(t, catalog, nil, "", "", "", "")
	// Collect from an older row that required preloading.
	catalog.ExtNameMap["pg_trgm"].NeedLoad = true
	info := GetExtensionInfo([]string{"pg_trgm"}).Data.(*ExtensionInfoData)
	if !strings.Contains(info.Text(), "shared_preload_libraries") {
		t.Fatal("expected the older entry to require preloading")
	}
	if err := catalog.Load(nil); err != nil {
		t.Fatal(err)
	}
	if info.Text() != catalog.ExtNameMap["pg_trgm"].FormatInfo() {
		t.Fatal("full table mixed collected fields with the reloaded catalog row")
	}
}

func TestExtensionInfoMatchesBothIndexesByVersion(t *testing.T) {
	lead := &Extension{Name: "fixture", Pkg: "bundle", Version: "1", Lead: true}
	other := &Extension{Name: "fixture", Pkg: "bundle", Version: "2"}
	withExtResultEnv(t, makeTestCatalog(lead, other), nil, "", "", "", "")
	for name, want := range map[string]*Extension{lead.Pkg: lead, other.Name: other} {
		info := GetExtensionInfo([]string{name}).Data.(*ExtensionInfoData)
		if info.Version != want.Version || info.Text() != want.FormatInfo() {
			t.Fatalf("lookup %q should display the full table for version %s", name, want.Version)
		}
	}
}

func TestExtensionInfoDisambiguatesIdenticalTripleAcrossIndexes(t *testing.T) {
	t.Run("differs_in_source_trusted_and_rpm_metadata", func(t *testing.T) {
		lead := &Extension{
			ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true,
			EnDesc: "SAME_DESC", Source: "src-a.tar.gz", Trusted: "t", Relocatable: "t",
			RpmRepo: "PGDG", RpmPkg: "fixture-a",
		}
		other := &Extension{
			ID: 2, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: false,
			EnDesc: "SAME_DESC", Source: "src-b.tar.gz", Trusted: "f", Relocatable: "f",
			RpmRepo: "PGDG", RpmPkg: "fixture-b",
		}
		withExtResultEnv(t, makeTestCatalog(lead, other), nil, "", "", "", "")
		for name, want := range map[string]*Extension{lead.Pkg: lead, other.Name: other} {
			info := GetExtensionInfo([]string{name}).Data.(*ExtensionInfoData)
			if info.Source != want.Source || info.Text() != want.FormatInfo() {
				t.Fatalf("live lookup %q diverged: source=%q text=\n%s", name, info.Source, info.Text())
			}
			wire, err := json.Marshal(info)
			if err != nil {
				t.Fatal(err)
			}
			var decoded ExtensionInfoData
			if err := json.Unmarshal(wire, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Text() != want.FormatInfo() {
				t.Fatalf("decoded lookup %q diverged:\ngot:\n%s\nwant:\n%s", name, decoded.Text(), want.FormatInfo())
			}
		}
	})

	t.Run("decoded_tie_falls_back_to_compact_without_guessing", func(t *testing.T) {
		lead := &Extension{ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true, EnDesc: "IDENTICAL", State: "available"}
		other := &Extension{ID: 2, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: false, EnDesc: "IDENTICAL", State: "deprecated"}
		withExtResultEnv(t, makeTestCatalog(lead, other), nil, "", "", "", "")

		live := GetExtensionInfo([]string{lead.Pkg}).Data.(*ExtensionInfoData)
		if live.Text() != lead.FormatInfo() {
			t.Fatalf("live lookup must stay pinned to lead row:\n%s", live.Text())
		}
		wire, err := json.Marshal(live)
		if err != nil {
			t.Fatal(err)
		}
		var decoded ExtensionInfoData
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		if text := decoded.Text(); !strings.HasPrefix(text, "Extension: fixture (bundle)") || strings.Contains(text, "deprecated") {
			t.Fatalf("ambiguous decoded tie should render compact collected fields, got:\n%s", text)
		}
	})

	t.Run("empty_pkg_or_version_does_not_match_nonempty_row", func(t *testing.T) {
		row := &Extension{ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true}
		withExtResultEnv(t, makeTestCatalog(row), nil, "", "", "", "")
		partial := &ExtensionInfoData{Name: "fixture", Pkg: "", Version: ""}
		if got := partial.matchingCatalogEntry(); got != nil {
			t.Fatalf("empty pkg/version should not match non-empty catalog row, got %+v", got)
		}
	})

	t.Run("reused_decode_resets_private_pin_for_same_triple", func(t *testing.T) {
		lead := &Extension{ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true, EnDesc: "SAME", Schemas: []string{"s1"}, Requires: []string{"r1"}}
		other := &Extension{ID: 2, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: false, EnDesc: "SAME", Schemas: []string{"s2"}, Requires: []string{"r2"}}
		withExtResultEnv(t, makeTestCatalog(lead, other), nil, "", "", "", "")
		otherInfo := GetExtensionInfo([]string{other.Name}).Data.(*ExtensionInfoData)
		for _, codec := range []struct {
			name   string
			encode func(any) ([]byte, error)
			decode func([]byte, any) error
		}{
			{"JSON", json.Marshal, json.Unmarshal},
			{"YAML", yaml.Marshal, yaml.Unmarshal},
		} {
			t.Run(codec.name, func(t *testing.T) {
				target := GetExtensionInfo([]string{lead.Pkg}).Data.(*ExtensionInfoData)
				wire, err := codec.encode(otherInfo)
				if err != nil {
					t.Fatal(err)
				}
				if err := codec.decode(wire, target); err != nil {
					t.Fatal(err)
				}
				if target.Text() != other.FormatInfo() {
					t.Fatalf("reused %s decode kept stale row pin:\ngot:\n%s\nwant:\n%s", codec.name, target.Text(), other.FormatInfo())
				}
			})
		}
	})

	t.Run("same_version_reload_rebinds_duplicate_row_by_lookup_index", func(t *testing.T) {
		lead1 := &Extension{ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true, EnDesc: "IDENTICAL", State: "available"}
		other1 := &Extension{ID: 2, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: false, EnDesc: "IDENTICAL", State: "deprecated"}
		withExtResultEnv(t, makeTestCatalog(lead1, other1), nil, "", "", "", "")

		livePkg := GetExtensionInfo([]string{"bundle"}).Data.(*ExtensionInfoData)
		liveName := GetExtensionInfo([]string{"fixture"}).Data.(*ExtensionInfoData)

		// Reload catalog with fresh row pointers at the same version.
		lead2 := &Extension{ID: 1, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: true, EnDesc: "IDENTICAL", State: "reloaded-lead"}
		other2 := &Extension{ID: 2, Name: "fixture", Pkg: "bundle", Version: "1.0", Lead: false, EnDesc: "IDENTICAL", State: "reloaded-other"}
		Catalog = makeTestCatalog(lead2, other2)

		if livePkg.Text() != lead2.FormatInfo() {
			t.Fatalf("pkg-indexed live result lost binding after reload:\n%s", livePkg.Text())
		}
		if liveName.Text() != other2.FormatInfo() {
			t.Fatalf("name-indexed live result lost binding after reload:\n%s", liveName.Text())
		}
	})
}

func TestFormatInfoUsesStandaloneDependencyIndex(t *testing.T) {
	extension := &Extension{Name: "fixture"}
	catalog := &ExtensionCatalog{Dependency: map[string][]string{"fixture": {"downstream"}}}
	withExtResultEnv(t, catalog, nil, "", "", "", "")
	if !strings.Contains(extension.FormatInfo(), "downstream") {
		t.Fatal("text omitted a reverse dependency from the catalog index")
	}
}

func TestListExtensions(t *testing.T) {
	t.Run("nil catalog fails", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, "", "", "", "")
		if res := ListExtensions("test", 17); res == nil || res.Success {
			t.Fatalf("expected failure when catalog is nil, got %+v", res)
		}
	})

	t.Run("empty catalog returns zero rows", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(), nil, "", "", "", "")
		res := ListExtensions("test", 17)
		data, ok := res.Data.(*ExtensionListData)
		if !res.Success || !ok || data.Count != 0 {
			t.Fatalf("expected success with 0 rows, got res=%+v data=%+v", res, data)
		}
	})

	t.Run("returns matching extensions", func(t *testing.T) {
		ext1 := &Extension{Name: "test_ext1", Pkg: "test_pkg1", Version: "1.0.0", Category: "TEST", Lead: true, PgVer: []string{"17", "16"}}
		ext2 := &Extension{Name: "test_ext2", Pkg: "test_pkg2", Version: "2.0.0", Category: "TEST", Lead: true, PgVer: []string{"17"}}
		withExtResultEnv(t, makeTestCatalog(ext1, ext2), nil, "", "", "", "")
		res := ListExtensions("", 17)
		data, ok := res.Data.(*ExtensionListData)
		if !res.Success || !ok || data.Count != 2 {
			t.Fatalf("expected 2 extensions, got res=%+v data=%+v", res, data)
		}
	})

	t.Run("includes utility and removed records and respects ShowPkg", func(t *testing.T) {
		extension := &Extension{Name: "example", Pkg: "example", Lead: true, NeedDDL: true}
		utility := &Extension{Name: "pg_relation_sql", Pkg: "pg_relation_sql", Lead: true, Extra: map[string]interface{}{"type": "puresql"}}
		removed := &Extension{Name: "removed_example", Pkg: "example", State: "removed", NeedDDL: true}
		withExtResultEnv(t, makeTestCatalog(extension, utility, removed), nil, "", "", "", "")

		ShowPkg = false
		res := ListExtensions("", 0)
		data, ok := res.Data.(*ExtensionListData)
		if !ok || data.Count != 3 || len(data.Extensions) != 3 || data.Extensions[1].Name != utility.Name || data.Extensions[2].Name != removed.Name {
			t.Fatalf("default list = %#v, want all three records", res.Data)
		}
		if Catalog.ExtensionCount() != 3 {
			t.Fatalf("ExtensionCount() = %d, want 3", Catalog.ExtensionCount())
		}

		res = ListExtensions("pg_relation_sql", 0)
		if data, ok = res.Data.(*ExtensionListData); !ok || data.Count != 1 || data.Extensions[0].Name != "pg_relation_sql" {
			t.Fatalf("explicit utility lookup = %#v, want pg_relation_sql", res.Data)
		}

		ShowPkg = true
		res = ListExtensions("", 0)
		if data, ok = res.Data.(*ExtensionListData); !ok || data.Count != 2 {
			t.Fatalf("package list count = %#v, want 2", res.Data)
		}
	})
}

func TestGetExtensionInfo(t *testing.T) {
	t.Run("no names returns invalid args", func(t *testing.T) {
		res := GetExtensionInfo(nil)
		if res == nil || res.Success || res.Code != output.CodeExtensionInvalidArgs {
			t.Fatalf("expected CodeExtensionInvalidArgs, got %+v", res)
		}
	})

	t.Run("nil catalog returns catalog error", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, "", "", "", "")
		res := GetExtensionInfo([]string{"test_ext"})
		if res == nil || res.Success || res.Code != output.CodeExtensionCatalogError {
			t.Fatalf("expected CodeExtensionCatalogError, got %+v", res)
		}
	})

	t.Run("not found fails", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(), nil, "", "", "", "")
		if res := GetExtensionInfo([]string{"nonexistent_extension"}); res == nil || res.Success {
			t.Fatalf("expected failure for missing extension, got %+v", res)
		}
	})

	t.Run("single multiple and partial not found", func(t *testing.T) {
		ext1 := &Extension{Name: "ext1", Pkg: "pkg1", PgVer: []string{"17"}}
		ext2 := &Extension{Name: "ext2", Pkg: "pkg2", PgVer: []string{"17"}}
		withExtResultEnv(t, makeTestCatalog(ext1, ext2), nil, "", "", "", "")

		res := GetExtensionInfo([]string{"ext1"})
		if info, ok := res.Data.(*ExtensionInfoData); !res.Success || !ok || info.Name != "ext1" {
			t.Fatalf("single lookup failed: %+v", res)
		}

		res = GetExtensionInfo([]string{"ext1", "ext2"})
		if infos, ok := res.Data.([]*ExtensionInfoData); !res.Success || !ok || len(infos) != 2 {
			t.Fatalf("multiple lookup failed: %+v", res)
		}

		res = GetExtensionInfo([]string{"ext1", "nonexistent"})
		if !res.Success || res.Detail == "" {
			t.Fatalf("partial lookup should succeed with not-found detail, got %+v", res)
		}
	})
}

func TestGetExtStatus(t *testing.T) {
	t.Run("nil catalog and no PG fail with expected codes", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, "", "", "", "")
		if res := GetExtStatus(false); res == nil || res.Success || res.Code != output.CodeExtensionCatalogError {
			t.Fatalf("expected catalog error, got %+v", res)
		}

		withExtResultEnv(t, makeTestCatalog(), nil, "", "", "", "")
		if res := GetExtStatus(false); res == nil || res.Success {
			t.Fatalf("expected failure when Postgres is nil, got %+v", res)
		}
	})

	t.Run("totals stay independent of contrib filter", func(t *testing.T) {
		extContrib := &Extension{Name: "plpgsql", Pkg: "plpgsql", Repo: "CONTRIB", RpmRepo: "CONTRIB", PgVer: []string{"17"}}
		extPgdg := &Extension{Name: "postgis", Pkg: "postgis", Repo: "PGDG", RpmRepo: "PGDG", PgVer: []string{"17"}}
		pg := &PostgresInstall{
			Version: "PostgreSQL 17.0", MajorVersion: 17,
			BinPath: "/usr/pgsql-17/bin", ExtPath: "/usr/pgsql-17/share/extension",
			Extensions:   []*ExtensionInstall{{Extension: extContrib}, {Extension: extPgdg}},
			ExtensionMap: map[string]*ExtensionInstall{"plpgsql": {Extension: extContrib}, "postgis": {Extension: extPgdg}},
		}
		withExtResultEnv(t, makeTestCatalog(extContrib, extPgdg), pg, config.DistroEL, "el9", "amd64", "9")

		// Include contrib
		resAll := GetExtStatus(true)
		dataAll, ok := resAll.Data.(*ExtensionStatusData)
		if !resAll.Success || !ok || dataAll.PgInfo == nil || dataAll.PgInfo.MajorVersion != 17 || len(dataAll.Extensions) != 2 {
			t.Fatalf("status(contrib=true) unexpected: res=%+v data=%+v", resAll, dataAll)
		}

		// Hide contrib: shown list shrinks, totals remain complete
		resHide := GetExtStatus(false)
		dataHide, ok := resHide.Data.(*ExtensionStatusData)
		if !resHide.Success || !ok || dataHide.Summary == nil {
			t.Fatalf("status(contrib=false) unexpected: %+v", resHide)
		}
		if dataHide.Summary.TotalInstalled != 2 || dataHide.Summary.ByRepo["CONTRIB"] != 1 || dataHide.Summary.ByRepo["PGDG"] != 1 {
			t.Fatalf("unexpected totals: %+v", dataHide.Summary)
		}
		if len(dataHide.Extensions) != 1 || dataHide.Extensions[0].Name != "postgis" {
			t.Fatalf("expected only non-contrib extension shown, got %+v", dataHide.Extensions)
		}
	})
}

func TestGetExtensionAvailability(t *testing.T) {
	if buildExtensionAvailData(nil) != nil {
		t.Fatal("expected nil for nil Extension")
	}

	t.Run("nil catalog and not found fail", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, "", "", "", "")
		if res := GetExtensionAvailability(nil); res == nil || res.Success {
			t.Fatalf("expected failure for nil catalog, got %+v", res)
		}
		withExtResultEnv(t, makeTestCatalog(), nil, "", "", "", "")
		if res := GetExtensionAvailability([]string{"nonexistent"}); res == nil || res.Success {
			t.Fatalf("expected failure for missing extension, got %+v", res)
		}
		if res := getGlobalAvailability("el9", "amd64"); !res.Success || res.Data.(*ExtensionAvailData).PackageCount != 0 {
			t.Fatalf("expected empty global availability, got %+v", res)
		}
	})

	t.Run("global single by-pkg multiple and partial", func(t *testing.T) {
		ext1 := &Extension{
			Name: "postgis", Pkg: "postgis_pkg", Lead: true, LeadExt: "postgis", PgVer: []string{"17"},
			Extra: map[string]interface{}{"matrix": []interface{}{"el9i:17:A:f:1:P:3.5.0"}},
		}
		ext2 := &Extension{Name: "pgvector", Pkg: "pgvector", Lead: true, LeadExt: "pgvector", PgVer: []string{"17"}}
		withExtResultEnv(t, makeTestCatalog(ext1, ext2), nil, config.DistroEL, "el9", "amd64", "9")

		// Global mode (no args)
		resGlobal := GetExtensionAvailability(nil)
		dataGlobal, ok := resGlobal.Data.(*ExtensionAvailData)
		if !resGlobal.Success || !ok || dataGlobal.PackageCount != 1 || len(dataGlobal.Packages) != 1 || dataGlobal.Packages[0].Versions["17"] != "3.5.0" {
			t.Fatalf("unexpected global availability: res=%+v data=%+v", resGlobal, dataGlobal)
		}

		// Single by extension name and by package name
		if d := buildExtensionAvailData(ext1); d == nil || d.Extension != "postgis" {
			t.Fatalf("buildExtensionAvailData unexpected: %+v", d)
		}
		if res := getSingleExtensionAvailability("postgis", "el9", "amd64"); !res.Success || res.Data.(*ExtensionAvailData).Extension != "postgis" {
			t.Fatalf("single by name failed: %+v", res)
		}
		if res := getSingleExtensionAvailability("postgis_pkg", "el9", "amd64"); !res.Success || res.Data.(*ExtensionAvailData).Extension != "postgis" {
			t.Fatalf("single by pkg failed: %+v", res)
		}

		// Multiple extensions
		resMulti := GetExtensionAvailability([]string{"postgis", "pgvector"})
		slice, ok := resMulti.Data.([]*ExtensionAvailData)
		if !resMulti.Success || !ok || len(slice) != 2 || slice[0].Extension != "postgis" || slice[1].Extension != "pgvector" {
			t.Fatalf("multiple availability failed: %+v", resMulti)
		}

		// Partial match succeeds with detail
		resPartial := GetExtensionAvailability([]string{"postgis", "nonexistent"})
		if !resPartial.Success || resPartial.Detail == "" {
			t.Fatalf("partial match should succeed with detail: %+v", resPartial)
		}
	})
}

func TestScanExtensionsResult(t *testing.T) {
	var nilInstall *ExtensionInstall
	if nilInstall.ToScanEntry() != nil {
		t.Fatal("expected nil scan entry for nil ExtensionInstall")
	}

	ext := &Extension{Name: "postgis", Pkg: "postgis", Version: "3.5.0", EnDesc: "PostGIS"}
	inCat := (&ExtensionInstall{
		Extension: ext, ControlName: "postgis", InstallVersion: "3.5.0",
		Libraries: map[string]bool{"postgis-3": true}, ControlMeta: map[string]string{"superuser": "false"},
	}).ToScanEntry()
	if inCat == nil || inCat.Name != "postgis" || !inCat.InCatalog || len(inCat.Libraries) != 1 {
		t.Fatalf("unexpected in-catalog scan entry: %+v", inCat)
	}

	custom := (&ExtensionInstall{
		Extension: nil, ControlName: "custom_ext", InstallVersion: "1.0.0",
	}).ToScanEntry()
	if custom == nil || custom.InCatalog || custom.Name != "custom_ext" {
		t.Fatalf("unexpected custom scan entry: %+v", custom)
	}

	withExtResultEnv(t, nil, nil, "", "", "", "")
	if res := ScanExtensionsResult(); res == nil || res.Success || res.Code != output.CodeExtensionCatalogError {
		t.Fatalf("expected CodeExtensionCatalogError, got %+v", res)
	}

	withExtResultEnv(t, makeTestCatalog(), nil, "", "", "", "")
	if res := ScanExtensionsResult(); res == nil || res.Success || res.Code != output.CodeExtensionNoPG {
		t.Fatalf("expected CodeExtensionNoPG, got %+v", res)
	}
}

/********************
 * Mutation Operation Tests (Add / Rm / Upgrade / Import / Link)
 ********************/

func TestExtMutationGuards(t *testing.T) {
	noPkgExt := &Extension{Name: "no_pkg_ext", Pkg: "no_pkg", PgVer: []string{"17"}}

	t.Run("empty names", func(t *testing.T) {
		if res := AddExtensions(17, nil, true); res.Success || res.Code != output.CodeExtensionInvalidArgs {
			t.Errorf("AddExtensions empty: got %+v", res)
		}
		if res := RmExtensions(17, nil, true); res.Success || res.Code != output.CodeExtensionInvalidArgs {
			t.Errorf("RmExtensions empty: got %+v", res)
		}
		if res := UpgradeExtensions(17, nil, true); !res.Success {
			t.Errorf("UpgradeExtensions empty should be no-op success, got %+v", res)
		}
		if res := ImportExtensionsResult(17, nil, "/tmp/test"); res.Success || res.Code != output.CodeExtensionInvalidArgs {
			t.Errorf("ImportExtensionsResult empty: got %+v", res)
		}
	})

	t.Run("unsupported OS", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(), nil, config.DistroMAC, "", "", "")
		for name, res := range map[string]*output.Result{
			"add":     AddExtensions(17, []string{"postgis"}, true),
			"rm":      RmExtensions(17, []string{"postgis"}, true),
			"upgrade": UpgradeExtensions(17, []string{"postgis"}, true),
		} {
			if res.Success || res.Code != output.CodeExtensionUnsupportedOS {
				t.Errorf("%s unsupported OS: got %+v", name, res)
			}
		}
	})

	t.Run("nil catalog", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, config.DistroEL, "el9", "amd64", "9")
		for name, res := range map[string]*output.Result{
			"add":     AddExtensions(17, []string{"postgis"}, true),
			"rm":      RmExtensions(17, []string{"postgis"}, true),
			"upgrade": UpgradeExtensions(17, []string{"postgis"}, true),
			"import":  ImportExtensionsResult(17, []string{"postgis"}, "/tmp/test"),
		} {
			if res.Success || res.Code != output.CodeExtensionCatalogError {
				t.Errorf("%s nil catalog: got %+v", name, res)
			}
		}
	})

	t.Run("default PG version and not found", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(), nil, config.DistroEL, "el9", "amd64", "9")

		addRes := AddExtensions(0, []string{"missing"}, true)
		addData := addRes.Data.(*ExtensionAddData)
		if addRes.Success || addData.PgVersion != pgver.DefaultMajor || !addData.AutoConfirm || len(addData.Failed) != 1 || addData.Failed[0].Name != "missing" {
			t.Errorf("AddExtensions default/notfound unexpected: res=%+v data=%+v", addRes, addData)
		}

		rmRes := RmExtensions(0, []string{"missing"}, true)
		rmData := rmRes.Data.(*ExtensionRmData)
		if rmRes.Success || rmData.PgVersion != pgver.DefaultMajor || !rmData.AutoConfirm || len(rmData.Failed) != 1 || rmData.Failed[0].Name != "missing" {
			t.Errorf("RmExtensions default/notfound unexpected: res=%+v data=%+v", rmRes, rmData)
		}

		upRes := UpgradeExtensions(0, []string{"missing"}, true)
		upData := upRes.Data.(*ExtensionUpdateData)
		if upRes.Success || upData.PgVersion != pgver.DefaultMajor || !upData.AutoConfirm || len(upData.Failed) != 1 || upData.Failed[0].Name != "missing" {
			t.Errorf("UpgradeExtensions default/notfound unexpected: res=%+v data=%+v", upRes, upData)
		}
	})

	t.Run("no package available for OS", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(noPkgExt), nil, config.DistroEL, "el9", "amd64", "9")

		if d := AddExtensions(17, []string{"no_pkg_ext"}, true).Data.(*ExtensionAddData); len(d.Failed) != 1 || d.Failed[0].Code != output.CodeExtensionNoPackage {
			t.Errorf("AddExtensions no-pkg: %+v", d.Failed)
		}
		if d := RmExtensions(17, []string{"no_pkg_ext"}, true).Data.(*ExtensionRmData); len(d.Failed) != 1 || d.Failed[0].Code != output.CodeExtensionNoPackage {
			t.Errorf("RmExtensions no-pkg: %+v", d.Failed)
		}
		if d := UpgradeExtensions(17, []string{"no_pkg_ext"}, true).Data.(*ExtensionUpdateData); len(d.Failed) != 1 || d.Failed[0].Code != output.CodeExtensionNoPackage {
			t.Errorf("UpgradeExtensions no-pkg: %+v", d.Failed)
		}
	})
}

func TestAddExtensionsBehavior(t *testing.T) {
	ext := &Extension{Name: "test_ext", Pkg: "test_pkg", PgVer: []string{"17"}, RpmPkg: "test-pkg-$v", DebPkg: "postgresql-$v-test"}

	t.Run("mixed valid and missing returns partial failure", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(ext), nil, config.DistroEL, "el9", "amd64", "9")
		installFakePackageManager(t, "dnf")
		res := AddExtensions(17, []string{"test_ext", "nonexistent"}, true)
		data := res.Data.(*ExtensionAddData)
		if res.Success || res.Code != output.CodeExtensionInstallFailed || len(data.Failed) != 1 || data.Failed[0].Name != "nonexistent" {
			t.Fatalf("unexpected mixed result: res=%+v data=%+v", res, data)
		}
	})

	t.Run("version pin formats EL package name", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(ext), nil, config.DistroEL, "el9", "amd64", "9")
		installFakePackageManager(t, "dnf")
		res := AddExtensions(17, []string{"test_ext=1.2.3"}, true)
		data := res.Data.(*ExtensionAddData)
		if !reflect.DeepEqual(data.Packages, []string{"test-pkg-17-1.2.3"}) {
			t.Fatalf("expected [test-pkg-17-1.2.3], got %v", data.Packages)
		}
	})

	t.Run("DEB package replaces $v placeholder", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(ext), nil, config.DistroDEB, "d12", "amd64", "12")
		installFakePackageManager(t, "apt-get")
		res := AddExtensions(17, []string{"test_ext"}, true)
		data := res.Data.(*ExtensionAddData)
		if !reflect.DeepEqual(data.Packages, []string{"postgresql-17-test"}) {
			t.Fatalf("expected [postgresql-17-test], got %v", data.Packages)
		}
	})
}

func TestRmAndUpgradeExtensionsWithCatalogAndAliases(t *testing.T) {
	t.Run("rm extension on DEB", func(t *testing.T) {
		ext := &Extension{Name: "postgis", Pkg: "postgis", RpmPkg: "postgis37_$v", DebPkg: "postgresql-$v-postgis-3", RpmPg: []string{"17", "16"}, DebPg: []string{"17", "16"}}
		withExtResultEnv(t, makeTestCatalog(ext), nil, config.DistroDEB, "d12", "amd64", "12")
		installFakePackageManager(t, "apt-get")
		res := RmExtensions(17, []string{"postgis"}, true)
		data := res.Data.(*ExtensionRmData)
		if !res.Success || data.PgVersion != 17 || !data.AutoConfirm || !reflect.DeepEqual(data.Requested, []string{"postgis"}) {
			t.Fatalf("unexpected RmExtensions result: res=%+v data=%+v", res, data)
		}
	})

	t.Run("rm pg17 alias resolves complete package set", func(t *testing.T) {
		cat := makeTestCatalog()
		withExtResultEnv(t, cat, nil, config.DistroDEB, "d12", "amd64", "12")
		installFakePackageManager(t, "apt-get")
		res := RmExtensions(17, []string{"pg17"}, true)
		data := res.Data.(*ExtensionRmData)
		want := []string{"postgresql-17", "postgresql-client-17", "postgresql-plpython3-17", "postgresql-plperl-17", "postgresql-pltcl-17"}
		if !res.Success || !reflect.DeepEqual(data.Packages, want) || !reflect.DeepEqual(data.Removed, want) {
			t.Fatalf("unexpected alias removal: res=%+v packages=%v removed=%v", res, data.Packages, data.Removed)
		}
	})

	t.Run("upgrade extension on EL", func(t *testing.T) {
		ext := &Extension{Name: "pgvector", Pkg: "pgvector", RpmPkg: "pgvector_$v", DebPkg: "postgresql-$v-pgvector", RpmPg: []string{"17", "16"}, DebPg: []string{"17", "16"}}
		withExtResultEnv(t, makeTestCatalog(ext), nil, config.DistroEL, "el9", "amd64", "9")
		installFakePackageManager(t, "dnf")
		res := UpgradeExtensions(17, []string{"pgvector"}, true)
		data := res.Data.(*ExtensionUpdateData)
		if !res.Success || data.PgVersion != 17 || !reflect.DeepEqual(data.Packages, []string{"pgvector_17"}) || !reflect.DeepEqual(data.Updated, []string{"pgvector_17"}) {
			t.Fatalf("unexpected upgrade result: res=%+v data=%+v", res, data)
		}
	})

	t.Run("upgrade alias lookup preserves AutoConfirm=false", func(t *testing.T) {
		cat := makeTestCatalog()
		withExtResultEnv(t, cat, nil, config.DistroEL, "el8", "amd64", "8")
		installFakePackageManager(t, "dnf")
		res := UpgradeExtensions(17, []string{"pg-core"}, false)
		data := res.Data.(*ExtensionUpdateData)
		if res == nil || data.AutoConfirm {
			t.Fatalf("expected AutoConfirm=false, got res=%+v data=%+v", res, data)
		}
	})

	t.Run("import not found returns CodeExtensionNoPackage", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(), nil, config.DistroDEB, "u22", "amd64", "22")
		installFakePackageManager(t, "apt-get")
		res := ImportExtensionsResult(17, []string{"nonexistent_ext"}, t.TempDir())
		data := res.Data.(*ImportResultData)
		if res.Success || res.Code != output.CodeExtensionNoPackage || !reflect.DeepEqual(data.Failed, []string{"nonexistent_ext"}) || len(data.Packages) != 0 {
			t.Fatalf("unexpected import result: res=%+v data=%+v", res, data)
		}
	})
}

func TestDownloadRPMCommandSelection(t *testing.T) {
	tests := []struct {
		name  string
		major int
		bin   string
		pkg   string
		want  string
	}{
		{"EL9 uses dnf", 9, "dnf", "postgis_17", "download\n--resolve\n--alldeps\n--arch\nx86_64,noarch\npostgis_17\n"},
		{"EL7 uses repotrack", 7, "repotrack", "postgis_14", "--arch\nx86_64,noarch\npostgis_14\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withExtResultEnv(t, Catalog, Postgres, "", "", "amd64", "")
			config.OSMajor = tt.major
			argsFile := filepath.Join(t.TempDir(), "args")
			installRecordingPackageManager(t, tt.bin, argsFile)
			downloaded, err := DownloadRPM([]string{tt.pkg}, t.TempDir())
			if err != nil {
				t.Fatalf("DownloadRPM error: %v", err)
			}
			if !reflect.DeepEqual(downloaded, []string{tt.pkg}) {
				t.Fatalf("downloaded = %v, want [%s]", downloaded, tt.pkg)
			}
			got, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("read recorded args: %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("args = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestLinkPostgresResultValidation(t *testing.T) {
	invalidCases := []struct {
		name string
		args []string
	}{
		{"no args", nil},
		{"too many args", []string{"17", "18"}},
		{"below minimum version", []string{"5"}},
		{"above maximum version", []string{"35"}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			res := LinkPostgresResult(tc.args...)
			if res == nil || res.Success || res.Code != output.CodeExtensionInvalidArgs {
				t.Fatalf("LinkPostgresResult(%v) = %+v, want CodeExtensionInvalidArgs", tc.args, res)
			}
		})
	}

	t.Run("unlink keywords recognized", func(t *testing.T) {
		for _, kw := range []string{"null", "none", "nil", "nop", "no"} {
			res := LinkPostgresResult(kw)
			if res == nil {
				t.Fatalf("expected non-nil result for %q", kw)
			}
			if data, ok := res.Data.(*LinkResultData); ok && data.Action != "unlink" {
				t.Errorf("keyword %q: action=%q, want unlink", kw, data.Action)
			}
		}
	})

	t.Run("pg prefix rejects unsupported OS", func(t *testing.T) {
		withExtResultEnv(t, Catalog, Postgres, "unsupported-test-os", "", "", "")
		res := LinkPostgresResult("pg17")
		if res == nil || res.Success || res.Code != output.CodeExtensionUnsupportedOS || !strings.Contains(res.Message, "unsupported OS distribution") {
			t.Fatalf("unexpected result: %+v", res)
		}
	})
}

/********************
 * Text() Rendering Tests
 ********************/

func TestResultDataTextNilSafe(t *testing.T) {
	// Also serves as a compile-time check that every result DTO implements output.Texter.
	texters := []output.Texter{
		(*ExtensionListData)(nil),
		(*ExtensionInfoData)(nil),
		(*ExtensionStatusData)(nil),
		(*ScanResultData)(nil),
		(*ExtensionAvailData)(nil),
		(*ExtensionAddData)(nil),
		(*ExtensionRmData)(nil),
		(*ExtensionUpdateData)(nil),
		(*ImportResultData)(nil),
		(*LinkResultData)(nil),
		(*ReloadResultData)(nil),
	}
	for _, item := range texters {
		if got := item.Text(); got != "" {
			t.Errorf("%T(nil).Text() = %q, want empty", item, got)
		}
	}
}

func TestExtensionListDataText(t *testing.T) {
	verMode := (&ExtensionListData{
		PgVersion: 17,
		Extensions: []*ExtensionSummary{
			{Name: "postgis", Version: "3.5.0", Category: "GIS", License: "GPLv2", Repo: "PGDG", PackageName: "postgis34_17", Description: "PostGIS", PgVer: []string{"17", "16", "15"}},
			{Name: "pg_stat_statements", Version: "1.10", Category: "STAT", License: "PostgreSQL", Repo: "CONTRIB", Description: "Stats"},
		},
	}).Text()
	for _, want := range []string{"postgis", "pg_stat_statements", "(2 Rows)"} {
		if !strings.Contains(verMode, want) {
			t.Errorf("version mode Text() missing %q:\n%s", want, verMode)
		}
	}

	commonMode := (&ExtensionListData{
		PgVersion:  0,
		Extensions: []*ExtensionSummary{{Name: "postgis", Version: "3.5.0", Category: "GIS", License: "GPLv2", PgVer: []string{"17", "16"}}},
	}).Text()
	if !strings.Contains(commonMode, "postgis") || !strings.Contains(commonMode, "(1 Rows)") {
		t.Errorf("common mode Text() unexpected:\n%s", commonMode)
	}

	emptyMode := (&ExtensionListData{PgVersion: 17, Extensions: []*ExtensionSummary{}}).Text()
	if !strings.Contains(emptyMode, "(0 Rows)") {
		t.Errorf("empty mode Text() expected (0 Rows):\n%s", emptyMode)
	}
}

func TestExtensionInfoStatusAndScanText(t *testing.T) {
	withExtResultEnv(t, nil, nil, "", "", "", "")

	infoText := (&ExtensionInfoData{
		Name: "postgis", Pkg: "postgis", Category: "GIS", License: "GPLv2", Language: "C",
		Version: "3.5.0", PgVer: []string{"17", "16", "15"}, Description: "PostGIS", URL: "https://postgis.net",
		Operations: &ExtensionOperations{Install: "pig ext add postgis", Config: "shared_preload_libraries = 'postgis'", Create: "CREATE EXTENSION postgis;"},
	}).Text()
	for _, want := range []string{"postgis", "GIS", "https://postgis.net", "pig ext add postgis"} {
		if !strings.Contains(infoText, want) {
			t.Errorf("ExtensionInfoData.Text() missing %q", want)
		}
	}

	statusText := (&ExtensionStatusData{
		PgInfo:     &PostgresInfo{MajorVersion: 17, Version: "17.2", BinDir: "/usr/pgsql-17/bin", ExtensionDir: "/usr/pgsql-17/share/extension"},
		Summary:    &ExtensionSummaryInfo{TotalInstalled: 75, ByRepo: map[string]int{"PIGSTY": 10, "PGDG": 15, "CONTRIB": 50}},
		Extensions: []*ExtensionSummary{{Name: "postgis", Version: "3.5.0", Category: "GIS", License: "GPLv2", Repo: "PIGSTY", PackageName: "postgis34_17", Description: "PostGIS"}},
	}).Text()
	for _, want := range []string{"PostgreSQL 17", "/usr/pgsql-17/bin", "Extension Stat", "postgis", "(1 Rows)"} {
		if !strings.Contains(statusText, want) {
			t.Errorf("ExtensionStatusData.Text() missing %q", want)
		}
	}
	if nf := (&ExtensionStatusData{NotFound: []string{"foo", "bar"}}).Text(); !strings.Contains(nf, "Not found in catalog: foo, bar") {
		t.Errorf("ExtensionStatusData.Text() missing not-found line: %q", nf)
	}

	scanText := (&ScanResultData{
		PgInfo:        &PostgresInfo{MajorVersion: 17, Version: "17.2", BinDir: "/usr/pgsql-17/bin", ExtensionDir: "/usr/pgsql-17/share/extension"},
		Extensions:    []*ScanExtEntry{{Name: "plpgsql", Version: "1.0", Description: "PL/pgSQL", ControlMeta: map[string]string{"module_pathname": "$libdir/plpgsql"}, Libraries: []string{"plpgsql"}}},
		EncodingLibs:  []string{"utf8_and_euc_cn"},
		BuiltInLibs:   []string{"libpq"},
		UnmatchedLibs: []string{"unknown_lib"},
	}).Text()
	for _, want := range []string{"PostgreSQL 17", "plpgsql", "Encoding Libs", "Built-in Libs", "Unmatched Shared Libraries"} {
		if !strings.Contains(scanText, want) {
			t.Errorf("ScanResultData.Text() missing %q", want)
		}
	}
}

func TestExtensionAvailDataText(t *testing.T) {
	t.Run("single and global fallback without catalog", func(t *testing.T) {
		withExtResultEnv(t, nil, nil, "", "", "", "")

		single := (&ExtensionAvailData{
			Extension: "postgis", LatestVer: "3.5.0", Summary: "84/84 avail",
			Matrix: []*MatrixEntry{{OS: "el9", Arch: "amd64", PG: 17, State: "A", Version: "3.5.0", Org: "P"}},
		}).Text()
		if !strings.Contains(single, "postgis") || !strings.Contains(single, "3.5.0") {
			t.Errorf("single avail fallback unexpected: %q", single)
		}

		global := (&ExtensionAvailData{
			OSCode: "el9", Arch: "amd64", PackageCount: 200,
			Packages: []*PackageAvailability{{Pkg: "postgis", Versions: map[string]string{"17": "3.5.0"}}},
		}).Text()
		if !strings.Contains(global, "el9") || !strings.Contains(global, "200") {
			t.Errorf("global avail fallback unexpected: %q", global)
		}
	})

	t.Run("unsupported OS shows fallback matrix note", func(t *testing.T) {
		withExtResultEnv(t, makeTestCatalog(&Extension{Name: "postgis", Pkg: "postgis", Lead: true}), nil, "", "", "", "")
		text := (&ExtensionAvailData{OSCode: "a25", Arch: "arm64", Packages: []*PackageAvailability{}}).Text()
		if !strings.Contains(text, "Current OS 'a25' is not a supported Linux distribution") || !strings.Contains(text, "Showing matrix for el9.x86_64 as example") {
			t.Fatalf("unexpected unsupported OS fallback text: %s", text)
		}
	})

	t.Run("plain text mode omits ANSI escapes", func(t *testing.T) {
		ext := &Extension{Name: "postgis", Pkg: "postgis", Lead: true, Extra: map[string]interface{}{"matrix": []interface{}{"el9i:17:A:f:1:P:3.5.0"}}}
		withExtResultEnv(t, makeTestCatalog(ext), nil, "", "", "", "")
		config.OutputFormat = config.OUTPUT_TEXT
		text := (&ExtensionAvailData{
			OSCode: "el9", Arch: "amd64", PackageCount: 1,
			Packages: []*PackageAvailability{{Pkg: "postgis", Versions: map[string]string{"17": "3.5.0"}}},
		}).Text()
		if strings.Contains(text, "\x1b[") {
			t.Fatalf("plain text output should not contain ANSI escape codes: %q", text)
		}
	})
}

func TestOperationResultDataText(t *testing.T) {
	addText := (&ExtensionAddData{
		PgVersion: 17, DurationMs: 1234,
		Installed: []*InstalledExtItem{{Name: "postgis", Package: "postgis34_17"}},
		Failed:    []*FailedExtItem{{Name: "foo", Error: "not found"}},
	}).Text()
	wantAdd := "Installed 1 package(s) for PostgreSQL 17:\n  - postgis (postgis34_17)\nFailed 1 package(s):\n  - foo: not found\nDuration: 1234ms\n"
	if addText != wantAdd {
		t.Fatalf("ExtensionAddData.Text() = %q, want %q", addText, wantAdd)
	}

	rmText := (&ExtensionRmData{
		PgVersion: 17, DurationMs: 567,
		Removed: []string{"postgis", "pg_trgm"},
		Failed:  []*FailedExtItem{{Name: "bar", Error: "permission denied"}},
	}).Text()
	wantRm := "Removed 2 package(s) for PostgreSQL 17:\n  - postgis\n  - pg_trgm\nFailed 1 package(s):\n  - bar: permission denied\nDuration: 567ms\n"
	if rmText != wantRm {
		t.Fatalf("ExtensionRmData.Text() = %q, want %q", rmText, wantRm)
	}

	upText := (&ExtensionUpdateData{PgVersion: 17, DurationMs: 890, Updated: []string{"postgis"}}).Text()
	wantUp := "Updated 1 package(s) for PostgreSQL 17:\n  - postgis\nDuration: 890ms\n"
	if upText != wantUp {
		t.Fatalf("ExtensionUpdateData.Text() = %q, want %q", upText, wantUp)
	}

	impText := (&ImportResultData{
		PgVersion: 17, RepoDir: "/www/pigsty", DurationMs: 5000,
		Downloaded: []string{"postgis34_17", "pg_trgm_17"}, Failed: []string{"bad_pkg"},
	}).Text()
	for _, want := range []string{"/www/pigsty", "Downloaded 2 package(s)", "Failed 1 package(s)", "5000ms"} {
		if !strings.Contains(impText, want) {
			t.Errorf("ImportResultData.Text() missing %q", want)
		}
	}

	linkText := (&LinkResultData{
		Action: "link", PgHome: "/usr/pgsql-17", SymlinkPath: "/usr/pgsql",
		ProfilePath: "/etc/profile.d/pgsql.sh", ActivatedCmd: ". /etc/profile.d/pgsql.sh",
	}).Text()
	if !strings.Contains(linkText, "Linked /usr/pgsql -> /usr/pgsql-17") || !strings.Contains(linkText, "Activate: . /etc/profile.d/pgsql.sh") {
		t.Errorf("LinkResultData(link).Text() unexpected: %q", linkText)
	}
	if unlinkText := (&LinkResultData{Action: "unlink", SymlinkPath: "/usr/pgsql"}).Text(); !strings.Contains(unlinkText, "Unlinked PostgreSQL from /usr/pgsql") {
		t.Errorf("LinkResultData(unlink).Text() unexpected: %q", unlinkText)
	}

	reloadText := (&ReloadResultData{
		SourceURL: "https://pigsty.io/ext/data/extension.csv", ExtensionCount: 508,
		CatalogPath: "/root/.pig/extension.csv", DurationMs: 350,
	}).Text()
	for _, want := range []string{"pigsty.io", "508", "/root/.pig/extension.csv", "350ms"} {
		if !strings.Contains(reloadText, want) {
			t.Errorf("ReloadResultData.Text() missing %q", want)
		}
	}
}

func TestFlagsFromSummarySafe(t *testing.T) {
	if flagsFromSummary(nil) != "" {
		t.Error("flagsFromSummary(nil) should return empty string")
	}
	withExtResultEnv(t, nil, nil, "", "", "", "")
	if flagsFromSummary(&ExtensionSummary{Name: "postgis"}) != "" {
		t.Error("flagsFromSummary with nil catalog should return empty string")
	}
}

func TestExtensionInfoMutatedLiveSnapshotDoesNotFallBackToOriginalRow(t *testing.T) {
	cat := loadEmbeddedCatalogForTest(t)
	withExtResultEnv(t, cat, nil, config.DistroEL, "el9", "amd64", "")

	res := GetExtensionInfo([]string{"postgis"})
	if res == nil || !res.Success {
		t.Fatalf("GetExtensionInfo(postgis) = %+v", res)
	}
	info, ok := res.Data.(*ExtensionInfoData)
	if !ok {
		t.Fatalf("unexpected data type: %T", res.Data)
	}
	info.Description = "CUSTOM_MUTATED_DESCRIPTION"
	got := info.Text()
	if !strings.Contains(got, "CUSTOM_MUTATED_DESCRIPTION") {
		t.Fatalf("mutated live ExtensionInfoData.Text() dropped custom description:\n%s", got)
	}
	if err := cat.Load(nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(info.Text(), info.Description) {
		t.Fatal("same-version catalog reload replaced the edited description")
	}
}

func TestExtensionInfoEditsLeaveCatalogIntact(t *testing.T) {
	row := &Extension{Name: "fixture", Pkg: "fixture", Requires: []string{"base"}, SeeAlso: []string{"other"}, Schemas: []string{"public"},
		RpmRepo: "PIGSTY", RpmDeps: []string{"rpm-lib"}, DebRepo: "PIGSTY", DebDeps: []string{"deb-lib"}}
	cat := makeTestCatalog(row)
	cat.Dependency = map[string][]string{row.Name: {"consumer"}}
	withExtResultEnv(t, cat, nil, "", "", "", "")
	info := row.ToInfoData()
	for _, values := range [][]string{info.Requires, info.SeeAlso, info.Schemas, info.RequiredBy, info.RpmPackage.Deps, info.DebPackage.Deps} {
		values[0] = "edited"
	}
	if row.Requires[0] != "base" || row.SeeAlso[0] != "other" || row.Schemas[0] != "public" || row.DependsOn()[0] != "consumer" || row.RpmDeps[0] != "rpm-lib" || row.DebDeps[0] != "deb-lib" {
		t.Error("editing a result modified the catalog")
	}
	info = row.ToInfoData()
	info.Operations = nil
	if strings.Contains(info.Text(), "pig ext add") {
		t.Error("removing collected operations brought back the catalog install command")
	}
	info = row.ToInfoData()
	info.RequiredBy = []string{"edited"}
	if info.matchingCatalogEntry() != nil {
		t.Error("an edited reverse dependency was overwritten by the catalog")
	}
}

func TestUpgradeExtensionsRejectsVersionSpecifier(t *testing.T) {
	cat := loadEmbeddedCatalogForTest(t)
	withExtResultEnv(t, cat, nil, config.DistroEL, "el9", "amd64", "")

	res := UpgradeExtensions(19, []string{"openhalo=1.0"}, true)
	if res == nil || res.Success || res.Code != output.CodeExtensionInvalidArgs {
		t.Fatalf("UpgradeExtensions(openhalo=1.0) = %+v, want CodeExtensionInvalidArgs", res)
	}
}
