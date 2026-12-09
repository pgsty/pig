package ext

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
	"pig/internal/config"
)

func TestAvailabilityMatchesAllSummaryFormats(t *testing.T) {
	oldCatalog, oldPG := Catalog, Postgres
	oldOS, oldCode, oldArch := config.OSType, config.OSCode, config.OSArch
	t.Cleanup(func() {
		Catalog, Postgres = oldCatalog, oldPG
		config.OSType, config.OSCode, config.OSArch = oldOS, oldCode, oldArch
	})
	Postgres = nil
	for _, tc := range []struct {
		name, os, code, arch, matrix string
		versions                     []string
		pg                           int
		want                         bool
	}{
		{"matrix-overrides-metadata", config.DistroEL, "el9", "x86_64", "el9i:17:A:f:1:P:1.0", []string{}, 17, true},
		{"matrix-missing", config.DistroEL, "el9", "amd64", "el9i:17:M:f", []string{"17"}, 17, false},
		{"arm-alias", config.DistroDEB, "d12", "aarch64", "d12a:17:A:f:1:P:1.0", []string{}, 17, true},
		{"wrong-arch", config.DistroDEB, "d12", "amd64", "d12a:17:A:f:1:P:1.0", []string{"17"}, 17, false},
		{"wrong-pg", config.DistroDEB, "d12", "arm64", "d12a:17:A:f:1:P:1.0", []string{"18"}, 18, false},
		{"metadata-fallback", config.DistroDEB, "u24", "aarch64", "", []string{"17"}, 17, true},
		{"metadata-rejects", config.DistroEL, "el9", "x86_64", "", []string{"17"}, 18, false},
		{"badcase-alias", config.DistroEL, "el9", "aarch64", "", []string{"14"}, 14, false},
		{"mac-theoretical", config.DistroMAC, "a23", "arm64", "el9i:17:M:f", []string{"17"}, 17, true},
		{"mac-unsupported-pg", config.DistroMAC, "a23", "arm64", "", []string{"17"}, 18, false},
		{"mac-no-evidence", config.DistroMAC, "a23", "arm64", "", []string{}, 17, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config.OSType, config.OSCode, config.OSArch = tc.os, tc.code, tc.arch
			e := &Extension{Name: "pllua", Pkg: "pllua", Lead: true, PgVer: tc.versions, RpmPg: tc.versions, DebPg: tc.versions, RpmPkg: "pllua_$v", DebPkg: "postgresql-$v-pllua"}
			if tc.matrix != "" {
				e.Extra = map[string]interface{}{"matrix": []interface{}{tc.matrix}}
			}
			Catalog = &ExtensionCatalog{Extensions: []*Extension{e}, ExtNameMap: map[string]*Extension{e.Name: e}, ExtPkgMap: map[string]*Extension{e.Pkg: e}}
			wantStatus := "not_avail"
			if tc.want {
				wantStatus = "available"
			}
			if e.Available(tc.pg) != tc.want {
				t.Errorf("Available=%v, want %v", e.Available(tc.pg), tc.want)
			}
			summary := e.ToSummary(tc.pg)
			if summary.Status != wantStatus {
				t.Errorf("summary status=%s, want %s", summary.Status, wantStatus)
			}
			for _, marshal := range []func(any) ([]byte, error){json.Marshal, yaml.Marshal} {
				encoded, err := marshal(summary)
				if err != nil || !strings.Contains(string(encoded), wantStatus) {
					t.Fatalf("serialized summary=%s err=%v", encoded, err)
				}
			}
			text := (&ExtensionListData{PgVersion: tc.pg, Extensions: []*ExtensionSummary{summary}}).Text()
			if !strings.Contains(text, wantStatus) {
				t.Fatalf("text disagrees: %s", text)
			}
			if tc.os == config.DistroMAC && summary.PackageName != "" {
				t.Fatalf("theoretical support claimed a package: %s", summary.PackageName)
			}
		})
	}
}

func TestAvailabilityGlobalTextRecognizesArchitectureAliases(t *testing.T) {
	oldCatalog := Catalog
	t.Cleanup(func() { Catalog = oldCatalog })
	e := &Extension{Name: "fixture", Pkg: "fixture", Lead: true, Extra: map[string]interface{}{
		"matrix": []interface{}{"d12i:17:A:f:1:P:7.6.543", "d12a:17:A:f:1:P:7.6.543"},
	}}
	Catalog = &ExtensionCatalog{Extensions: []*Extension{e}}
	for _, tc := range []struct{ arch, label string }{
		{"amd64", "d12.x86_64"}, {"x86_64", "d12.x86_64"},
		{"arm64", "d12.aarch64"}, {"aarch64", "d12.aarch64"},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			result := getGlobalAvailability("d12", tc.arch)
			data := result.Data.(*ExtensionAvailData)
			if !result.Success || data.PackageCount != 1 || data.Packages[0].Versions["17"] != "7.6.543" {
				t.Fatalf("structured availability missing package: %+v", data)
			}
			if text := data.Text(); !strings.Contains(text, "7.6.543") || !strings.Contains(text, tc.label) {
				t.Fatalf("text disagrees with structured availability: %s", text)
			}
			if data.Arch != tc.arch {
				t.Fatalf("text rendering changed structured arch: %s", data.Arch)
			}
		})
	}
}

func TestAvailabilityEL8OmitsPG19InGlobalMatrixAndRendersNA(t *testing.T) {
	oldCatalog := Catalog
	oldOS, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() {
		Catalog = oldCatalog
		config.OSType, config.OSCode = oldOS, oldCode
	})

	e := &Extension{
		Name: "postgis", Pkg: "postgis", Lead: true,
		PgVer:   []string{"19", "18", "17", "16", "15"},
		RpmRepo: "PGDG",
		RpmPg:   []string{"19", "18", "17", "16", "15"},
		Extra: map[string]interface{}{
			"matrix": []interface{}{
				"el8i:19:N:f:0::",
				"el8i:18:A:f:1:G:3.7.0",
				"el8i:17:M:f:0::",
				"el9i:19:A:f:1:G:3.7.0",
			},
		},
	}
	Catalog = &ExtensionCatalog{Extensions: []*Extension{e}, ExtNameMap: map[string]*Extension{e.Name: e}}

	config.OSType, config.OSCode = config.DistroEL, "el8"
	if got := e.Availability("el8"); got != "15-18" {
		t.Fatalf("Availability(el8) = %q, want 15-18", got)
	}
	if got := e.Availability("el9"); got != "15-19" {
		t.Fatalf("Availability(el9) = %q, want 15-19", got)
	}

	res := getGlobalAvailability("el8", "amd64")
	data := res.Data.(*ExtensionAvailData)
	if !res.Success || data.PackageCount != 1 {
		t.Fatalf("unexpected global availability on el8: %+v", data)
	}
	if _, has19 := data.Packages[0].Versions["19"]; has19 {
		t.Fatalf("el8 global availability must not expose PG 19: %+v", data.Packages[0].Versions)
	}
	text := data.Text()
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Pkg") {
			if strings.Contains(line, "19") {
				t.Fatalf("el8 global matrix header must omit PG 19 column: %q", line)
			}
			if !strings.Contains(line, "18") || !strings.Contains(line, "15") {
				t.Fatalf("el8 global matrix header missing active columns: %q", line)
			}
		}
	}

	// Single-extension matrix keeps PG 19 column and renders PkgNA as n/a (not blank or ambiguous dash).
	single := buildExtensionAvailData(e).Text()
	if !strings.Contains(single, "n/a") {
		t.Fatalf("expected PkgNA cell in single-extension matrix to render n/a, got:\n%s", single)
	}
	if got := strings.TrimSpace(formatCell(&PkgMatrixEntry{State: PkgNA}, cellWidth)); got != "n/a" {
		t.Fatalf("formatCell(PkgNA) = %q, want n/a", got)
	}
	if got := strings.TrimSpace(formatCell(&PkgMatrixEntry{State: PkgMiss}, cellWidth)); got != "" {
		t.Fatalf("formatCell(PkgMiss) = %q, want blank", got)
	}
}

func TestGlobalAvailabilityEL8IncludesIvorySQL19(t *testing.T) {
	oldCatalog := Catalog
	t.Cleanup(func() { Catalog = oldCatalog })
	Catalog = &ExtensionCatalog{Extensions: []*Extension{
		{Pkg: "ivorysql", Lead: true, Extra: map[string]interface{}{
			"matrix": []interface{}{"el8i:19:A:t:1:P:6.0", "el8a:19:A:t:1:P:6.0"},
		}},
		{Pkg: "postgis", Lead: true, Extra: map[string]interface{}{
			"matrix": []interface{}{"el8i:19:A:f:1:G:3.7.0", "el8a:19:A:f:1:G:3.7.0"},
		}},
	}}
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			data := getGlobalAvailability("el8", arch).Data.(*ExtensionAvailData)
			if len(data.Packages) != 1 || data.Packages[0].Pkg != "ivorysql" || data.Packages[0].Versions["19"] != "6.0" {
				t.Fatalf("expected only IvorySQL 6.0 on PG 19: %+v", data.Packages)
			}
			table := strings.Join(strings.Fields(data.Text()), " ")
			if !strings.Contains(table, "Pkg 19 18 17 16 15") || !strings.Contains(table, "ivorysql 6.0") || strings.Contains(table, "3.7.0") {
				t.Fatalf("unexpected EL 8 table: %s", table)
			}
		})
	}
}
