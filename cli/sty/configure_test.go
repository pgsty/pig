package sty

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/internal/utils"
	"pig/inventory"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func mutateTemplateDocument(content string, opts mutationOptions) (*templateMutationResult, error) {
	doc, err := inventory.Parse(opts.Mode+".yml", []byte(content))
	if err != nil {
		return nil, err
	}
	prepared, err := preparePGTemplate(doc, opts.Mode, opts.PGVersion)
	if err != nil {
		return nil, err
	}
	if err := validateConfigureIPReplacementPlanDoc(prepared.Document, opts.Mode, configureMutationIPs(opts)); err != nil {
		return nil, err
	}
	return renderTemplateDocument(prepared, opts)
}

func mutateTemplate(content string, opts mutationOptions) (string, []string, []string, error) {
	result, err := mutateTemplateDocument(content, opts)
	if err != nil {
		return "", nil, nil, err
	}
	return string(result.Document.Bytes()), result.Generated, result.Warnings, nil
}

func betaPGMajorString() string {
	return fmt.Sprintf("%d", pgver.BetaMajor)
}

func betaPGMode() string {
	return fmt.Sprintf("pg%d", pgver.BetaMajor)
}

func betaPGMainPackage() string {
	return fmt.Sprintf("pg%d-main", pgver.BetaMajor)
}

func betaPGVersionLine() string {
	return fmt.Sprintf("pg_version: %d", pgver.BetaMajor)
}

func withSimulatedBetaPG(t *testing.T, betaMajor int) {
	t.Helper()
	oldBeta := pgver.BetaMajor
	pgver.BetaMajor = betaMajor
	t.Cleanup(func() {
		pgver.BetaMajor = oldBeta
	})
}

func TestNormalizeConfigureMode(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "default", input: "", want: "meta"},
		{name: "normal", input: "ha/full", want: "ha/full"},
		{name: "suffix", input: "full.yml", want: "full"},
		{name: "prefix", input: "conf/ha/full", want: "ha/full"},
		{name: "relative file", input: "./conf/ha/full.yml", want: "ha/full"},
		{name: "root file", input: "conf/meta.yml", want: "meta"},
		{name: "backslash", input: `ha\full`, want: "ha/full"},
		{name: "traversal", input: "../meta", wantErr: true},
		{name: "internal traversal", input: "ha/../meta", wantErr: true},
		{name: "prefixed traversal", input: "conf/../meta.yml", wantErr: true},
		{name: "absolute", input: "/tmp/meta", wantErr: true},
		{name: "empty stem", input: "conf/.yml", wantErr: true},
		{name: "invalid char", input: "meta$1", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeConfigureMode(tt.input)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got mode=%q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("mode=%q, want=%q", got, tt.want)
			}
		})
	}
}

func TestResolveOutputPath(t *testing.T) {
	home := "/tmp/pigsty"
	rel := resolveOutputPath(home, "foo.yml")
	if rel != filepath.Join(home, "foo.yml") {
		t.Fatalf("relative output path mismatch: %q", rel)
	}
	abs := resolveOutputPath(home, "/tmp/bar.yml")
	if abs != "/tmp/bar.yml" {
		t.Fatalf("absolute output path mismatch: %q", abs)
	}
}

func TestConfigurePathsSameFile(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "template.yml")
	if err := os.WriteFile(source, []byte("all: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	same, err := configurePathsSameFile(source, filepath.Join(dir, ".", "template.yml"))
	if err != nil || !same {
		t.Fatalf("exact source alias: same=%v err=%v", same, err)
	}

	hardlink := filepath.Join(dir, "hardlink.yml")
	if err := os.Link(source, hardlink); err == nil {
		same, err = configurePathsSameFile(source, hardlink)
		if err != nil || !same {
			t.Fatalf("hardlink source alias: same=%v err=%v", same, err)
		}
	}

	other := filepath.Join(dir, "other.yml")
	if err := os.WriteFile(other, []byte("all: { vars: {} }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	same, err = configurePathsSameFile(source, other)
	if err != nil || same {
		t.Fatalf("independent output: same=%v err=%v", same, err)
	}
	same, err = configurePathsSameFile(source, filepath.Join(dir, "missing.yml"))
	if err != nil || same {
		t.Fatalf("missing output: same=%v err=%v", same, err)
	}
}

func TestParsePrimaryIPs(t *testing.T) {
	ten := make([]string, MaxConfigureIPs)
	for index := range ten {
		ten[index] = fmt.Sprintf("192.0.2.%d", index+1)
	}
	tests := []struct {
		name    string
		raw     string
		want    []string
		wantErr string
	}{
		{name: "single", raw: " 192.0.2.1 ", want: []string{"192.0.2.1"}},
		{name: "multiple", raw: "192.0.2.1, 192.0.2.2", want: []string{"192.0.2.1", "192.0.2.2"}},
		{name: "maximum", raw: strings.Join(ten, ","), want: ten},
		{name: "too many", raw: strings.Join(append(append([]string{}, ten...), "192.0.2.11"), ","), wantErr: "at most 10"},
		{name: "empty item", raw: "192.0.2.1,,192.0.2.3", wantErr: "position 2"},
		{name: "duplicate", raw: "192.0.2.1,192.0.2.1", wantErr: "duplicate primary ip at position 2"},
		{name: "ipv6", raw: "2001:db8::1", wantErr: "position 1"},
		{name: "invalid", raw: "not-an-ip", wantErr: "position 1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePrimaryIPs(tt.raw)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("parsePrimaryIPs(%q) error = %v, want %q", tt.raw, err, tt.wantErr)
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Fatalf("parsePrimaryIPs(%q) = %v, %v; want %v", tt.raw, got, err, tt.want)
			}
		})
	}
}

func TestNormalizeConfigureDomain(t *testing.T) {
	for _, test := range []struct {
		input   string
		want    string
		wantErr bool
	}{
		{want: DefaultConfigureDomain},
		{input: " infra.example.com ", want: "infra.example.com"},
		{input: "bad domain", wantErr: true},
		{input: "-bad.example", wantErr: true},
		{input: "bad..example", wantErr: true},
	} {
		got, err := normalizeConfigureDomain(test.input)
		if test.wantErr {
			if err == nil {
				t.Fatalf("normalizeConfigureDomain(%q) = %q, want error", test.input, got)
			}
			continue
		}
		if err != nil || got != test.want {
			t.Fatalf("normalizeConfigureDomain(%q) = %q, %v; want %q", test.input, got, err, test.want)
		}
	}
}

func TestReplaceConfigurePlaceholders(t *testing.T) {
	primaryIPs := []string{
		"10.10.10.11", "192.0.2.11", "192.0.2.12", "192.0.2.13", "192.0.2.14",
		"192.0.2.15", "192.0.2.16", "192.0.2.17", "192.0.2.18", "192.0.2.19",
	}
	content := strings.Join([]string{
		"ip10=10.10.10.10",
		"ip11=10.10.10.11",
		"ip19=10.10.10.19",
		"ip20=10.10.10.20",
		"ip100=10.10.10.100",
		"domain=i.pigsty",
		"domains=i.pigsty i.pigsty",
		"other=cli.pigsty i.pigsty.cc",
	}, "\n")
	result := replaceConfigurePlaceholdersDetailed(content, mutationOptions{
		Mode:       "meta",
		PrimaryIPs: primaryIPs,
		Domain:     "infra.example.com",
	})
	got := result.Content
	for _, expected := range []string{
		"ip10=10.10.10.11",
		"ip11=192.0.2.11",
		"ip19=192.0.2.19",
		"ip20=10.10.10.20",
		"ip100=10.10.10.100",
		"domain=infra.example.com",
		"domains=infra.example.com infra.example.com",
		"other=cli.pigsty i.pigsty.cc",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("placeholder replacement omitted %q:\n%s", expected, got)
		}
	}
	if len(result.Replacements) != 3 || len(result.DiscardedIPs) != 7 {
		t.Fatalf("replacement accounting = %d applied, %d discarded; want 3 and 7",
			len(result.Replacements), len(result.DiscardedIPs))
	}
	if result.Replacements[0] != (ConfigureIPReplacement{From: "10.10.10.10", To: "10.10.10.11"}) ||
		result.Replacements[2] != (ConfigureIPReplacement{From: "10.10.10.19", To: "192.0.2.19"}) {
		t.Fatalf("unexpected replacement mappings: %+v", result.Replacements)
	}
}

func TestValidateConfigureIPReplacementPlan(t *testing.T) {
	content := `all:
  children:
    infra:
      hosts:
        10.10.10.10: { infra_seq: 1 }
        10.10.10.11: { infra_seq: 2 }
        10.10.10.12: { infra_seq: 3 }
  vars:
    admin_ip: 10.10.10.10
`
	doc, err := inventory.Parse("trio.yml", []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	err = validateConfigureIPReplacementPlanDoc(doc, "ha/trio", []string{"10.10.10.11"})
	if err == nil || !strings.Contains(err.Error(), "collides with unreplaced template key 10.10.10.11") {
		t.Fatalf("expected actionable collision, got %v", err)
	}
	if err := validateConfigureIPReplacementPlanDoc(doc, "ha/trio", []string{"10.10.10.11", "10.10.10.12", "10.10.10.13"}); err != nil {
		t.Fatalf("complete placeholder remap should be valid: %v", err)
	}
	if err := validateConfigureIPReplacementPlanDoc(doc, "ha/trio", []string{"192.0.2.10"}); err != nil {
		t.Fatalf("non-placeholder address should be valid: %v", err)
	}
}

func TestMutateTemplateBasic(t *testing.T) {
	content := `all:
  children:
    app:
      vars:
        #docker_registry_mirrors: ["https://example"]
        #PIP_MIRROR_URL: https://example
  vars:
    admin_ip: 10.10.10.10
    region: default
    node_tune: oltp
    node_repo_modules: 'node,infra,pgsql'
    pg_version: 18
    pg_conf: oltp.yml
    pg_packages: [ pg18-main ]
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:            "meta",
		PrimaryIP:       "192.168.10.10",
		Region:          "china",
		PGVersion:       17,
		CPUCount:        2,
		LocaleAvailable: false,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "10.10.10.10") {
		t.Fatalf("expected placeholder IP replaced, got:\n%s", got)
	}
	if !strings.Contains(got, "192.168.10.10") {
		t.Fatalf("expected primary ip in output, got:\n%s", got)
	}
	if !strings.Contains(got, "region: china") {
		t.Fatalf("expected region replacement, got:\n%s", got)
	}
	if !strings.Contains(got, "node_tune: tiny") || !strings.Contains(got, "pg_conf: tiny.yml") {
		t.Fatalf("expected tiny tuning replacement, got:\n%s", got)
	}
	parsed, err := inventory.Parse("mutated.yml", []byte(got))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []inventory.Path{
		inventory.Keys("all", "children", "app", "vars", "docker_registry_mirrors"),
		inventory.Keys("all", "children", "app", "vars", "PIP_MIRROR_URL"),
	} {
		if _, ok := parsed.Lookup(path); !ok {
			t.Fatalf("expected active china mirror at %s, got:\n%s", path.String(), got)
		}
	}
	if !strings.Contains(got, "pg_version: 17") || !strings.Contains(got, "pg17-main") {
		t.Fatalf("expected pg version replacement, got:\n%s", got)
	}
	if !strings.Contains(got, "pg_locale: C.UTF-8") {
		t.Fatalf("expected locale settings inserted, got:\n%s", got)
	}
}

func TestMutateTemplatePG19StableDoesNotInjectBeta(t *testing.T) {
	content := `all:
  vars:
    node_repo_modules: 'node,infra,pgsql'
    repo_modules: node,infra,pgsql
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PGVersion: 19,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "beta") {
		t.Fatalf("stable PG 19 must not inject beta repo module, got:\n%s", got)
	}
	if !strings.Contains(got, "pg_version: 19") || !strings.Contains(got, "pg19-main") {
		t.Fatalf("expected pg_version 19 and pg19-main replacement, got:\n%s", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings for stable PG 19: %v", warnings)
	}
}

func TestConfigurePG19PreservesExtensions(t *testing.T) {
	const template = `all:
  vars:
    pg_version: 18
    pg_libs: 'citus, timescaledb, pg_stat_statements, auto_explain' # keep
    pg_parameters: {shared_preload_libraries: "'$libdir/timescaledb, citus'"}
    pg_extensions: [ postgis, timescaledb, timescaledb_toolkit, citus ]
    pg_packages: [ timescaledb-tsl_$v, citus_$v, postgresql-19-citus ]
    repo_packages: [ pgsql-time, pgsql-olap, 'pg18-main jq timescaledb,citus,pgvector', timescaledb-utils ]
    repo_extra_packages: [ 'postgresql-${pg_version}-timescaledb-tsl', 'postgresql-${pg_version}-citus', postgresql-18-timescaledb, citus_18 ]
    pg_default_extensions: [{name: timescaledb, schema: public}, citus]
    pg_databases:
      - name: timescaledb
        extensions:
          - timescaledb # keep
          # keep this comment
          - {name: citus, schema: citus}
          - {name: vector, schema: public}
      - {name: metrics, extensions: [vector, {name: timescaledb}, citus_columnar, citus]}
    other: {extensions: [timescaledb, citus], pg_extensions: [timescaledb, citus]}
  children:
    legacy:
      vars: {pg_version: 18, pg_packages: [pg18-main], pg_extensions: [timescaledb, citus]}
      children:
        nested:
          vars: {pg_libs: timescaledb, pg_packages: [pg18-time]}
          hosts:
            db1: {pg_version: 19, pg_packages: [pg18-main], pg_extensions: [timescaledb, citus]}
    metrics:
      vars: {pg_libs: timescaledb, pg_extensions: ['{{ timescaledb }}']}
    shard:
      vars: {pg_mode: citus, pg_version: 18, pg_extensions: [citus]}
`
	// Only the global version and aliases in scopes selecting PG 19 change.
	want := strings.Replace(template, "pg_version: 18", "pg_version: 19", 1)
	want = strings.Replace(want, "pg18-main jq", "pg19-main jq", 1)
	want = strings.Replace(want, "db1: {pg_version: 19, pg_packages: [pg18-main]", "db1: {pg_version: 19, pg_packages: [pg19-main]", 1)
	for _, tc := range []struct {
		source string
		major  int
	}{{template, 19}, {want, 0}, {want, 19}} {
		doc, err := inventory.Parse("custom.yml", []byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		result, err := preparePGTemplate(doc, "custom", tc.major)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(result.Document.Bytes()); got != want {
			t.Errorf("PG %d changed extension declarations or unrelated content:\n%s", tc.major, got)
		}
	}
}

func TestConfigureCitusKeepsTemplateMajor(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, tc := range []struct {
		file, input, requested, preset, extra string
	}{
		{"fork/citus", "fork/citus", "20", "17", ""},
		{"citus", "citus", "20", "18", ""},
		{"fork/sharded", "fork/sharded", "20", "18", "    pg_mode: citus\n"},
		{"custom", "custom", "20", "18", "  children: {shard: {vars: {pg_mode: citus}, hosts: {10.10.10.10: {}}}}\n"},
	} {
		t.Run(tc.file+"/"+tc.requested, func(t *testing.T) {
			home := t.TempDir()
			source := "all:\n  vars:\n    admin_ip: 10.10.10.10\n"
			if tc.preset != "" {
				source += "    pg_version: " + tc.preset + "\n    pg_packages: [pg" + tc.preset + "-main]\n"
			}
			source += "    node_repo_modules: pgsql\n    pg_extensions: [citus, timescaledb]\n" +
				"    pg_libs: 'citus, pg_stat_statements'\n    pg_databases: [{name: db, extensions: [citus]}]\n" + tc.extra
			if tc.file != "custom" {
				source += "  children: {}\n"
			}
			writeConfigureTemplate(t, home, tc.file, source)
			opts := ConfigureOptions{PigstyHome: home, Mode: tc.input, Region: "default", Skip: true, DisablePreflight: true}
			defaults := ConfigureNative(opts)
			if !defaults.Success {
				t.Fatal(defaults.Message)
			}
			out := filepath.Join(home, "pigsty.yml")
			want, err := os.ReadFile(out)
			if err != nil {
				t.Fatal(err)
			}
			opts.PGVersion = tc.requested
			opts.Force = true
			result := ConfigureNative(opts)
			if !result.Success {
				t.Fatal(result.Message)
			}
			data := result.Data.(*ConfigureData)
			warnings := strings.Join(data.Warnings, "\n")
			if data.PGVersion != tc.requested || data.EffectivePGVersion != tc.preset ||
				!strings.Contains(warnings, "Citus does not support PostgreSQL 20") || strings.Contains(warnings, "beta") {
				t.Fatalf("request=%s, effective=%s, warnings=%s", data.PGVersion, data.EffectivePGVersion, warnings)
			}
			if tc.preset == "" && strings.Contains(data.Text(), "pg_version = "+tc.requested) {
				t.Fatal("text output reported the ignored request as the effective major")
			}
			got, err := os.ReadFile(out)
			if err != nil || string(got) != string(want) {
				t.Fatalf("ignored version changed the generated inventory: %v", err)
			}
		})
	}
}

func TestConfigurePG19FollowsEffectiveMajor(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	home := t.TempDir()
	outputPath := filepath.Join(home, "result.yml")
	const fields = "    pg_extensions: [timescaledb, citus]\n    node_repo_modules: 'node,pgsql,beta'\n    repo_modules: pgsql,beta\n"
	for _, tc := range []struct {
		mode                string
		template, requested int
		repo                string
	}{
		{"pg19", 19, 0, "pgsql"},
		{"pg19", 19, 19, "pgsql"},
		{"pg18", 18, 19, "pgsql,beta"},
		{"meta", 18, 20, "pgsql,beta"},
		{"meta", 19, 0, "pgsql,beta"},
	} {
		input := fmt.Sprintf("all:\n  children: {}\n  vars:\n    admin_ip: 10.10.10.10\n    pg_version: %d\n%s", tc.template, fields)
		writeConfigureTemplate(t, home, tc.mode, input)
		result := ConfigureNative(ConfigureOptions{
			PigstyHome: home, Mode: tc.mode, PGVersion: formatOptionalPGVersion(tc.requested),
			OutputFile: outputPath, Region: "default", Skip: true, NonInteractive: true, DisablePreflight: true, Force: true,
		})
		if !result.Success {
			t.Fatalf("%s -v %d: %s", tc.mode, tc.requested, result.Message)
		}
		warnings := strings.Join(result.Data.(*ConfigureData).Warnings, "\n")
		if strings.Contains(warnings, "is a beta major") != (tc.mode == "meta" && tc.requested == 20) {
			t.Errorf("%s -v %d: unexpected beta warning result: %s", tc.mode, tc.requested, warnings)
		}
		data, err := os.ReadFile(outputPath)
		got := string(data)
		if err != nil || !strings.Contains(got, "pg_extensions: [timescaledb, citus]\n") ||
			!strings.Contains(got, "node_repo_modules: 'node,"+tc.repo+"'\n") || !strings.Contains(got, "repo_modules: "+tc.repo+"\n") {
			t.Errorf("%s -v %d: %v\n%s", tc.mode, tc.requested, err, got)
		}
	}
}

func TestMutateTemplateBetaPGEnablesBetaRepoModule(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	content := `all:
  vars:
    node_repo_modules: 'node,infra,pgsql'
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if !strings.Contains(got, "node_repo_modules: 'node,infra,pgsql,beta'") {
		t.Fatalf("expected beta repo module for PG%d, got:\n%s", pgver.BetaMajor, got)
	}
	if !strings.Contains(got, betaPGVersionLine()) || !strings.Contains(got, betaPGMainPackage()) {
		t.Fatalf("expected beta pg version and package alias replacement, got:\n%s", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestMutateTemplateBetaPGRepoModuleIdempotent(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	// node_repo_modules already has beta (like dedicated beta templates), repo_modules does not:
	// the former must stay single-beta, the latter must gain beta.
	content := fmt.Sprintf(`all:
  vars:
    node_repo_modules: 'node,infra,pgsql,beta'
    repo_modules: node,infra,pgsql
    pg_version: %d
    pg_packages: [ %s ]
`, pgver.BetaMajor, betaPGMainPackage())
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      betaPGMode(),
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "beta,beta") {
		t.Fatalf("beta repo module duplicated, got:\n%s", got)
	}
	if !strings.Contains(got, "node_repo_modules: 'node,infra,pgsql,beta'") {
		t.Fatalf("expected node_repo_modules to keep single beta, got:\n%s", got)
	}
	if !strings.Contains(got, "repo_modules: node,infra,pgsql,beta") {
		t.Fatalf("expected repo_modules to gain beta, got:\n%s", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestMutateTemplateBetaPGRepoModuleOrderVariants(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	// Module lists with non-standard order (supabase: node,pgsql,infra and
	// build/oss: infra,node,pgsql) must still gain beta right after pgsql.
	content := `all:
  vars:
    node_repo_modules: node,pgsql,infra   # supabase order
    repo_modules: infra,node,pgsql
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "custom",
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if !strings.Contains(got, "node_repo_modules: node,pgsql,beta,infra") {
		t.Fatalf("expected beta inserted after pgsql in reordered list, got:\n%s", got)
	}
	if !strings.Contains(got, "repo_modules: infra,node,pgsql,beta") {
		t.Fatalf("expected beta appended after pgsql, got:\n%s", got)
	}
	if !strings.Contains(got, betaPGVersionLine()) || !strings.Contains(got, betaPGMainPackage()) {
		t.Fatalf("expected beta pg version and package alias replacement, got:\n%s", got)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestMutateTemplateBetaPGRepoModuleMissingWarns(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	// rich-style local-only repo modules: version rewrite still applies,
	// but the beta module cannot be enabled and a warning must be raised.
	content := `all:
  vars:
    node_repo_modules: local
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "custom",
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "beta") {
		t.Fatalf("unexpected beta module injection, got:\n%s", got)
	}
	if !strings.Contains(got, betaPGVersionLine()) || !strings.Contains(got, betaPGMainPackage()) {
		t.Fatalf("expected beta pg version and package alias replacement, got:\n%s", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "beta repo module not enabled") {
		t.Fatalf("expected beta module warning, got: %v", warnings)
	}
}

func TestMutateTemplateBetaPGRepoModuleIgnoresComments(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	// A commented-out module list must neither be rewritten nor suppress
	// the missing-beta warning.
	content := `all:
  vars:
    #node_repo_modules: 'node,infra,pgsql'
    pg_version: 18
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if !strings.Contains(got, "#node_repo_modules: 'node,infra,pgsql'") {
		t.Fatalf("expected commented module list untouched, got:\n%s", got)
	}
	if strings.Contains(got, "beta") {
		t.Fatalf("unexpected beta injection into comment, got:\n%s", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "beta repo module not enabled") {
		t.Fatalf("expected beta module warning, got: %v", warnings)
	}
}

func TestConfigureForkPGVersions(t *testing.T) {
	for _, tc := range []struct {
		mode, clusterMode       string
		preset, requested, want int // zero want denotes an unsupported request
	}{
		{"fork/mssql", "mssql", 17, 0, 17}, {"mssql", "mssql", 18, 17, 17}, {"fork/mssql", "mssql", 17, 19, 0},
		{"fork/halo", "mysql", 14, 0, 14}, {"fork/mysql", "mysql", 14, 19, 19}, {"mysql", "mysql", 14, 18, 0},
		{"fork/mimus", "mimus", 19, 0, 19}, {"mimus", "mimus", 19, 19, 19}, {"fork/mimus", "mimus", 19, 18, 0},
		{"fork/oriole", "oriole", 18, 17, 17}, {"fork/oriole", "oriole", 18, 19, 0}, {"fork/pgedge", "pgedge", 18, 15, 15},
		{"fork/pgedge", "pgedge", 18, 19, 19},
		{"fork/mongo", "", 18, 15, 0}, {"fork/pgtde", "pgtde", 18, 19, 0}, {"fork/polar", "polar", 17, 20, 0},
		{"fork/pgtde", "pgtde", 19, 0, 19}, {"pgtde", "pgtde", 19, 18, 18}, {"fork/pgtde", "pgtde", 19, 17, 0},
		{"fork/pgsql", "", 18, 19, 19}, {"fork/custom", "", 16, 17, 0},
		{"fork/mongo", "", 18, 0, 18}, {"fork/mongo", "", 18, 19, 19},
		{"fat", "", 18, 15, 15}, {"fat", "", 18, 19, 19},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.mode, tc.requested), func(t *testing.T) {
			content := fmt.Sprintf("all:\n  vars: {node_repo_modules: pgsql, pg_version: %d, pg_packages: [pg%d-main]}\n", tc.preset, tc.preset)
			pins := 1
			if tc.clusterMode != "" {
				content += fmt.Sprintf("  children:\n    db:\n      vars: {pg_mode: %s, pg_version: %d}\n", tc.clusterMode, tc.preset)
				pins++
			}
			result, err := mutateTemplateDocument(content, mutationOptions{Mode: tc.mode, PGVersion: tc.requested})
			if tc.want == 0 {
				if err == nil || output.StatusCodeOf(err, 0) != output.CodeStyConfigureInvalidArgs ||
					!strings.Contains(err.Error(), fmt.Sprintf("does not support PostgreSQL %d", tc.requested)) {
					t.Fatalf("expected unsupported kernel version, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := string(result.Document.Bytes())
			wantWarnings := []string(nil)
			if tc.mode == "fork/mongo" && tc.want == 19 {
				wantWarnings = []string{"Mongo on PostgreSQL 19 requires PG 19 DocumentDB packages on the deployment hosts. Use PostgreSQL 16–18 if those packages are unavailable."}
			}
			if result.EffectivePGVersion != tc.want || strings.Count(got, fmt.Sprintf("pg_version: %d", tc.want)) != pins ||
				!strings.Contains(got, fmt.Sprintf("[pg%d-main]", tc.want)) || !slices.Equal(result.Warnings, wantWarnings) {
				t.Fatalf("want PG %d at %d declarations, got:\n%s\nwarnings: %v", tc.want, pins, got, result.Warnings)
			}
		})
	}
}

func TestMutateTemplatePGMajorTemplateSkipsVersionRewrite(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	for _, tt := range []struct {
		mode   string
		locked int
	}{
		{mode: "pg17", locked: 17},
		{mode: betaPGMode(), locked: pgver.BetaMajor},
		{mode: "pg21", locked: 21},
	} {
		t.Run(tt.mode, func(t *testing.T) {
			content := fmt.Sprintf(`all:
  vars:
    node_repo_modules: node,infra,pgsql,beta
    pg_version: %d
    pg_packages: [ pg%d-main ]
`, tt.locked, tt.locked)
			got, _, warnings, err := mutateTemplate(content, mutationOptions{
				Mode:      tt.mode,
				PGVersion: 18,
			})
			if err != nil {
				t.Fatalf("mutateTemplate error: %v", err)
			}
			if !strings.Contains(got, fmt.Sprintf("pg_version: %d", tt.locked)) {
				t.Fatalf("expected %s to keep pg_version %d, got:\n%s", tt.mode, tt.locked, got)
			}
			if strings.Contains(got, "pg_version: 18") || strings.Contains(got, "pg18-main") {
				t.Fatalf("expected %s to ignore requested PG18, got:\n%s", tt.mode, got)
			}
			if !strings.Contains(got, fmt.Sprintf("pg%d-main", tt.locked)) {
				t.Fatalf("expected %s to keep locked package aliases, got:\n%s", tt.mode, got)
			}
			if len(warnings) != 1 || !strings.Contains(warnings[0], "ignored") || !strings.Contains(warnings[0], strconv.Itoa(tt.locked)) {
				t.Fatalf("expected effective-version warning for %s: %v", tt.mode, warnings)
			}
		})
	}
}

func TestMutateTemplateBetaSkippedOnceMajorIsStable(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	// GA tripwire: once the current beta enters the stable active window, it
	// must no longer inject the beta repo module.
	oldActive := pgver.ActiveMajors
	pgver.ActiveMajors = []int{pgver.BetaMajor, 19, 18, 17, 16}
	defer func() { pgver.ActiveMajors = oldActive }()

	content := `all:
  vars:
    node_repo_modules: node,infra,pgsql
    pg_version: 18
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "beta") {
		t.Fatalf("beta module must not be injected for stable major, got:\n%s", got)
	}
	if !strings.Contains(got, betaPGVersionLine()) {
		t.Fatalf("expected pg_version updated to beta PG%d, got:\n%s", pgver.BetaMajor, got)
	}
	if len(warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", warnings)
	}
}

func TestMutateTemplateFixedPGMajorUsesEffectiveVersion(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	content := `all:
  vars:
    node_repo_modules: node,infra,pgsql
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{
		Mode: "pg18", PGVersion: pgver.BetaMajor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got, "beta") || strings.Contains(got, betaPGVersionLine()) || !strings.Contains(got, "pg_version: 18") {
		t.Fatalf("fixed PG18 template followed requested beta version:\n%s", got)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "pins PostgreSQL 18") {
		t.Fatalf("effective-version warnings = %v", warnings)
	}
}

func TestConfigureKernelDefaultWithoutVersionDeclaration(t *testing.T) {
	const content = "all:\n  vars:\n    node_repo_modules: pgsql\n"
	for mode, major := range map[string]int{"mssql": 18, "halo": 19} {
		result, err := mutateTemplateDocument(content, mutationOptions{Mode: mode})
		if err != nil {
			t.Fatal(err)
		}
		if result.EffectivePGVersion != major || !strings.Contains(string(result.Document.Bytes()), fmt.Sprintf("pg_version: %d", major)) {
			t.Fatalf("%s: missing default PG %d", mode, major)
		}
	}
}

func TestMutateTemplatePackageAliasUsesDeclaredTemplateVersion(t *testing.T) {
	content := `all:
  vars:
    pg_version: 17
    pg_packages: [ pg17-main ]
    note: pg17-client
`
	got, _, _, err := mutateTemplate(content, mutationOptions{Mode: "meta", PGVersion: 16})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "pg_packages: [ pg16-main ]") || !strings.Contains(got, "note: pg17-client") {
		t.Fatalf("declared package alias was not updated:\n%s", got)
	}
}

func TestConfigureCitusRewritesOnlyPackageAliases(t *testing.T) {
	const template = `all:
  vars:
    pg_version: 18
    pg_mode: citus
    repo_packages: ['pg18-core,pg18-full  pg18-time', vendor-pg18-addon, pg18-main-extra, pg18-archive]
    repo_extra_packages: [pg18-client, '{{ pg18-main }}']
    node_packages: pg18-devel
    node_default_packages: [pg18-basic]
    pg_packages: [pg18-main, citus] # pg18-main stays in this comment
    pg_extensions: [pg18-olap, citus, timescaledb]
    pg_libs: citus,timescaledb
    pg_databases: [{name: pg18-archive, extensions: [citus, timescaledb]}]
    path: /srv/pg18-history
    custom: {pg_packages: [pg18-main]}
  children:
    old:
      vars: {pg_version: 18, pg_packages: [pg18-main]}
      hosts:
        pg18-node: {pg_version: 19, pg_packages: [pg18-server], note: pg18-main}
`
	opts := mutationOptions{Mode: "ha/citus", PGVersion: 19}
	for _, input := range []string{template, strings.Replace(template, "    pg_version: 18\n", "", 1)} {
		got, _, _, err := mutateTemplate(input, opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{
			"pg_version: 19", "'pg19-core,pg19-full  pg19-time', vendor-pg18-addon, pg18-main-extra, pg18-archive",
			"[pg19-client, '{{ pg18-main }}']", "node_packages: pg19-devel", "node_default_packages: [pg19-basic]",
			"[pg19-main, citus] # pg18-main stays in this comment", "[pg19-olap, citus, timescaledb]", "pg_libs: citus,timescaledb",
			"name: pg18-archive, extensions: [citus, timescaledb]", "path: /srv/pg18-history", "custom: {pg_packages: [pg18-main]}",
			"vars: {pg_version: 18, pg_packages: [pg18-main]}",
			"pg18-node: {pg_version: 19, pg_packages: [pg19-server], note: pg18-main}",
		} {
			if !strings.Contains(got, part) {
				t.Errorf("missing %q in:\n%s", part, got)
			}
		}
		if again, _, _, err := mutateTemplate(got, opts); err != nil || again != got {
			t.Fatalf("not idempotent: %v\n%s", err, again)
		}
	}
}

func TestMutateTemplateProxyInsertion(t *testing.T) {
	content := `all:
  vars:
    region: default
    proxy_env:
      no_proxy: "localhost"
      http_proxy: "http://old-proxy"
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PrimaryIP: defaultPrimaryIP,
		Region:    "default",
		Proxy: map[string]string{
			"http_proxy":  "http://new-http",
			"https_proxy": "http://new-https",
			"no_proxy":    "localhost,127.0.0.1",
		},
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "old-proxy") {
		t.Fatalf("expected old proxy removed, got:\n%s", got)
	}
	if !strings.Contains(got, `http_proxy: "http://new-http"`) ||
		!strings.Contains(got, `https_proxy: "http://new-https"`) ||
		!strings.Contains(got, `no_proxy: "localhost,127.0.0.1"`) {
		t.Fatalf("expected proxy block inserted, got:\n%s", got)
	}
}

func TestMutateTemplateImplicitPGVersionPreservesPinsAndExplicitLocale(t *testing.T) {
	content := `all:
  children:
    pinned:
      vars:
        pg_version: 18
        pg_extensions: [pg18-gis]
  vars:
    repo_packages: [pg18-core, vendor-pg18-addon]
    pg_locale: C # explicit
    pg_lc_collate: POSIX
`
	got, _, _, err := mutateTemplate(content, mutationOptions{Mode: "ha/simu", PGVersion: 15, LocaleAvailable: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pg_version: 15", "pg_extensions: [pg18-gis]", "pg15-core", "vendor-pg18-addon", "pg_locale: C # explicit", "pg_lc_collate: POSIX", "pg_lc_ctype: C.UTF-8"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestMutateTemplateLocaleNeedsPgVersionLine(t *testing.T) {
	content := `all:
  vars:
    region: default
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:            "meta",
		PrimaryIP:       defaultPrimaryIP,
		Region:          "default",
		LocaleAvailable: true,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if strings.Contains(got, "pg_locale: C.UTF-8") {
		t.Fatalf("unexpected locale injection without pg_version line, got:\n%s", got)
	}
}

func TestMutateTemplateInsertedLocalesPreserveSurroundingStyle(t *testing.T) {
	content := `all:
  vars:
    version: v4.4.0                   # pigsty version string
    node_repo_modules: node,infra,pgsql
    pg_version: 18                    # default postgres version
    pg_conf: oltp.yml                 # pgsql tuning spec
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:            "meta",
		PrimaryIP:       defaultPrimaryIP,
		Region:          "default",
		PGVersion:       17,
		CPUCount:        8,
		LocaleAvailable: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{"pg_locale", "pg_lc_collate", "pg_lc_ctype"}
	versionCommentColumn := inlineCommentColumnForKey(t, got, "pg_version")
	previous := strings.Index(got, "pg_version:")
	for _, key := range keys {
		index := strings.Index(got, key+":")
		if index <= previous {
			t.Fatalf("locale key %s is missing or out of order:\n%s", key, got)
		}
		previous = index
		if column := inlineCommentColumnForKey(t, got, key); column != versionCommentColumn {
			t.Fatalf("%s comment column=%d, want %d:\n%s", key, column, versionCommentColumn, got)
		}
	}

	withoutInserted := got
	for _, key := range keys {
		lines := strings.SplitAfter(withoutInserted, "\n")
		withoutInserted = ""
		for _, line := range lines {
			if strings.HasPrefix(line, "    "+key+":") {
				continue
			}
			withoutInserted += line
		}
	}
	withoutInserted = strings.Replace(withoutInserted, "pg_version: 17", "pg_version: 18", 1)
	if withoutInserted != content {
		t.Fatalf("configure changed bytes outside pg_version and inserted locale lines\nwant:\n%s\ngot:\n%s", content, withoutInserted)
	}
}

func TestMutateTemplateNewVersionAndLocalesStayTogether(t *testing.T) {
	content := `all:
  vars:
    node_repo_modules: node,infra,pgsql  # repository modules
    pg_conf: oltp.yml                    # tuning spec
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:            "meta",
		PrimaryIP:       defaultPrimaryIP,
		PGVersion:       17,
		CPUCount:        8,
		LocaleAvailable: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	assertKeyOrder(t, got, "node_repo_modules", "pg_version", "pg_locale", "pg_lc_collate", "pg_lc_ctype", "pg_conf")
}

func TestMutateTemplateNewRegionAndProxyStayTogether(t *testing.T) {
	content := `all:
  vars:
    admin_ip: 10.10.10.10              # admin address
    node_tune: oltp                     # tuning spec
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode:      "meta",
		PrimaryIP: defaultPrimaryIP,
		Region:    "europe",
		Proxy: map[string]string{
			"http_proxy": "http://proxy.example",
			"no_proxy":   "localhost",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	assertKeyOrder(t, got, "admin_ip", "region", "proxy_env", "node_tune")
}

func assertKeyOrder(t *testing.T, source string, keys ...string) {
	t.Helper()
	previous := -1
	for _, key := range keys {
		index := strings.Index(source, key+":")
		if index < 0 {
			t.Fatalf("key %s is missing:\n%s", key, source)
		}
		if index <= previous {
			t.Fatalf("key %s is out of order in %v:\n%s", key, keys, source)
		}
		previous = index
	}
}

func inlineCommentColumnForKey(t *testing.T, source, key string) int {
	t.Helper()
	for _, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if !strings.HasPrefix(trimmed, key+":") {
			continue
		}
		column := strings.IndexByte(line, '#')
		if column < 0 {
			t.Fatalf("key %s has no inline comment in %q", key, line)
		}
		return column + 1
	}
	t.Fatalf("key %s not found", key)
	return 0
}

func TestMutateTemplatePasswordGeneration(t *testing.T) {
	content := `all:
  vars:
    grafana_admin_password: pigsty
    pg_admin_password: DBUser.DBA
    pg_monitor_password: DBUser.Monitor
    pg_replication_password: DBUser.Replicator
    patroni_password: Patroni.API
    haproxy_admin_password: pigsty
    minio_secret_key: S3User.MinIO
    etcd_root_password: Etcd.Root
    mysql_root_password: demo-root
    mysql_monitor_password: demo-monitor
    mysql_cluster_password: demo-cluster
    sample_token: DBUser.Meta
`
	got, generated, _, err := mutateTemplate(content, mutationOptions{
		Mode:             "meta",
		PrimaryIP:        defaultPrimaryIP,
		GeneratePassword: true,
	})
	if err != nil {
		t.Fatalf("mutateTemplate error: %v", err)
	}
	if len(generated) == 0 {
		t.Fatal("expected generated secrets metadata")
	}
	if len(generated) != 12 || strings.Contains(got, ": demo-") {
		t.Fatalf("expected eleven rotated password keys plus the DBUser.Meta token, got identifiers %v", generated)
	}
	for _, token := range []string{"DBUser.Meta", "S3User.Backup", "Vibe.Coding"} {
		if strings.Contains(got, token) {
			t.Fatalf("expected token %q replaced, got:\n%s", token, got)
		}
	}
	re := regexp.MustCompile(`(?m)^\s*grafana_admin_password:\s*([A-Za-z0-9]{24})\s*$`)
	if !re.MatchString(got) {
		t.Fatalf("expected generated password format, got:\n%s", got)
	}
}

func TestMutateTemplatePasswordGenerationRewritesCommentTokens(t *testing.T) {
	content := `all:
  vars:
    grafana_view_password: CHANGE_ME_GRAFANA_VIEW
    backup_secret: S3User.Backup # example: S3User.Backup
    # minio_users:
    #   - { access_key: pgbackrest, secret_key: S3User.Backup, policy: pgsql }
    #   - { access_key: s3user_meta, secret_key: S3User.Meta, policy: meta }
`
	got, generated, _, err := mutateTemplate(content, mutationOptions{
		Mode:             "meta",
		PrimaryIP:        defaultPrimaryIP,
		GeneratePassword: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"S3User.Backup", "S3User.Meta", "CHANGE_ME_GRAFANA_VIEW"} {
		if strings.Contains(got, token) {
			t.Fatalf("comment retained public token %q:\n%s", token, got)
		}
		if !slices.Contains(generated, token) {
			t.Fatalf("generated identifiers omitted comment token %q: %v", token, generated)
		}
	}
	match := regexp.MustCompile(`(?m)^\s*backup_secret:\s*([A-Za-z0-9]{24})\s+# example: ([A-Za-z0-9]{24})$`).FindStringSubmatch(got)
	if len(match) != 3 || match[1] != match[2] {
		t.Fatalf("active value and comment did not share one generated password:\n%s", got)
	}
}

func TestMutateTemplateChinaLeavesAbsentMirrorDeclarationsAbsent(t *testing.T) {
	got, _, _, err := mutateTemplate("all:\n  vars:\n    region: default\n", mutationOptions{Mode: "custom", Region: "china"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "region: china") || strings.Contains(got, "docker_registry_mirrors") || strings.Contains(got, "PIP_MIRROR_URL") {
		t.Fatalf("China mutation should change region without inventing template-specific mirrors:\n%s", got)
	}
}

func TestMutateTemplateScopesPGVersionToAllVars(t *testing.T) {
	content := `all:
  children:
    pg-a:
      hosts: { 10.10.10.10: { pg_seq: 1, pg_role: primary, pg_version: 16 } }
      vars: { pg_cluster: pg-a, pg_version: 16 }
    pg-b:
      hosts: { 10.10.10.11: { pg_seq: 1, pg_role: primary } }
      vars:
        pg_cluster: pg-b
        pg_version: 17
  vars:
    pg_version: 18
    pg_packages: [ pg18-main ]
`
	got, _, warnings, err := mutateTemplate(content, mutationOptions{Mode: "meta", PrimaryIP: "192.0.2.10", PGVersion: 15})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "vars: { pg_cluster: pg-a, pg_version: 16 }") ||
		!strings.Contains(got, "        pg_version: 17") {
		t.Fatalf("cluster-specific pg_version changed:\n%s", got)
	}
	if !strings.Contains(got, "    pg_version: 15") || !strings.Contains(got, "pg15-main") {
		t.Fatalf("all.vars version or package alias not updated:\n%s", got)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "/hosts/192.0.2.10/pg_version") {
		t.Fatalf("override warning omitted the rendered host path: %v", warnings)
	}
}

func TestMutateTemplateProxyPreservesHintsAndUnrelatedFields(t *testing.T) {
	content := `all:
  vars:
    region: default
    proxy_env:                        # keep proxy block comment
      custom_proxy_flag: keep
      no_proxy: "old"
      http_proxy: "http://old"
      # https_proxy: http://hint.example # keep this hint
`
	got, _, _, err := mutateTemplate(content, mutationOptions{
		Mode: "meta", PrimaryIP: defaultPrimaryIP,
		Proxy: map[string]string{
			"http_proxy":  "http://new-http",
			"https_proxy": "http://new-https",
			"no_proxy":    "localhost,127.0.0.1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"proxy_env:                        # keep proxy block comment",
		"custom_proxy_flag: keep",
		"# https_proxy: http://hint.example # keep this hint",
		`http_proxy: "http://new-http"`,
		`https_proxy: "http://new-https"`,
		`no_proxy: "localhost,127.0.0.1"`,
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("missing %q after proxy upsert:\n%s", expected, got)
		}
	}
}

func TestMutateRepresentativePigstyTemplates(t *testing.T) {
	confRoot := pigstyConfTestRoot(t)
	cases := []struct {
		mode string
		opts mutationOptions
	}{
		{mode: "meta", opts: mutationOptions{Mode: "meta", PrimaryIP: "192.168.10.10", Region: "china", PGVersion: 17, CPUCount: 2}},
		{mode: "rich", opts: mutationOptions{Mode: "rich", PrimaryIP: "192.168.10.10", Region: "default", PGVersion: 17, CPUCount: 8}},
		{mode: "ha/trio", opts: mutationOptions{Mode: "ha/trio", PrimaryIP: "192.168.10.10", Region: "default", PGVersion: 17, CPUCount: 8}},
		{mode: "app/dify", opts: mutationOptions{Mode: "app/dify", PrimaryIP: "192.168.10.10", Region: "china", PGVersion: 17, CPUCount: 2}},
		{mode: "build/oss", opts: mutationOptions{Mode: "build/oss", PrimaryIP: "192.168.10.10", Region: "default", PGVersion: 17, CPUCount: 8}},
		{mode: "demo/kernel", opts: mutationOptions{Mode: "demo/kernel", PrimaryIP: defaultPrimaryIP, Region: "default", CPUCount: 8}},
	}
	for _, tt := range cases {
		t.Run(strings.ReplaceAll(tt.mode, "/", "_"), func(t *testing.T) {
			path := filepath.Join(confRoot, filepath.FromSlash(tt.mode)+".yml")
			source, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got, _, _, err := mutateTemplate(string(source), tt.opts)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := inventory.Parse(path, []byte(got)); err != nil {
				t.Fatalf("mutated template does not parse: %v", err)
			}
			if tt.mode == "build/oss" && !strings.Contains(got, defaultPrimaryIP) {
				t.Fatal("build/* template unexpectedly replaced primary IP placeholder")
			}
		})
	}
}

func TestMutateChinaPigstyCorpusActivatesTemplateKeys(t *testing.T) {
	root := pigstyConfTestRoot(t)
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || strings.ToLower(filepath.Ext(path)) != ".yml" {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		mode := strings.TrimSuffix(filepath.ToSlash(relative), ".yml")
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		before, err := inventory.Parse(path, source)
		if err != nil {
			return err
		}
		counts := map[string]int{
			"docker_registry_mirrors": before.CommentedKeyCount("docker_registry_mirrors"),
			"PIP_MIRROR_URL":          before.CommentedKeyCount("PIP_MIRROR_URL"),
		}
		got, _, _, err := mutateTemplate(string(source), mutationOptions{
			Mode: mode, PrimaryIP: defaultPrimaryIP, Region: "china", CPUCount: 8,
		})
		if err != nil {
			return fmt.Errorf("%s: %w", relative, err)
		}
		after, err := inventory.Parse(path+"#china", []byte(got))
		if err != nil {
			return err
		}
		for key, count := range counts {
			if count == 0 {
				continue
			}
			if remaining := after.CommentedKeyCount(key); remaining != 0 {
				return fmt.Errorf("%s: %s still has %d inactive entries", relative, key, remaining)
			}
			if active := len(after.PathsByKey(key)); active < count {
				return fmt.Errorf("%s: %s active=%d, want at least %d", relative, key, active, count)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMutatePasswordGenerationPigstyCorpus(t *testing.T) {
	root := pigstyConfTestRoot(t)
	tokens := []string{
		"DBUser.Meta", "DBUser.Viewer", "CHANGE_ME_GRAFANA_VIEW", "S3User.Backup", "S3User.Meta",
		"S3User.Data", "DBUser.Supa", "Vibe.Coding",
	}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || strings.ToLower(filepath.Ext(path)) != ".yml" {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		mode := strings.TrimSuffix(filepath.ToSlash(relative), ".yml")
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		got, _, _, err := mutateTemplate(string(source), mutationOptions{
			Mode: mode, PrimaryIP: defaultPrimaryIP, CPUCount: 8, GeneratePassword: true,
		})
		if err != nil {
			return fmt.Errorf("%s: %w", relative, err)
		}
		if _, err := inventory.Parse(path+"#passwords", []byte(got)); err != nil {
			return fmt.Errorf("%s: generated inventory does not parse: %w", relative, err)
		}
		for _, token := range tokens {
			if strings.Contains(got, token) {
				return fmt.Errorf("%s: generated inventory retains public token %s", relative, token)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestMutateDemoKernelKeepsClusterSpecificPGVersions(t *testing.T) {
	path := filepath.Join(pigstyConfTestRoot(t), "demo", "kernel.yml")
	source, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	before, err := inventory.Parse(path, source)
	if err != nil {
		t.Fatal(err)
	}
	got, _, _, err := mutateTemplate(string(source), mutationOptions{
		Mode: "demo/kernel", PrimaryIP: defaultPrimaryIP, CPUCount: 8,
	})
	if err != nil {
		t.Fatal(err)
	}
	after, err := inventory.Parse(path, []byte(got))
	if err != nil {
		t.Fatal(err)
	}
	global := inventory.AllVars("pg_version").String()
	for _, path := range before.PathsByKey("pg_version") {
		if path.String() == global {
			continue
		}
		beforeValue, _ := before.Lookup(path)
		afterValue, ok := after.Lookup(path)
		if !ok || beforeValue.Scalar == nil || afterValue.Scalar == nil || beforeValue.Scalar.Raw != afterValue.Scalar.Raw {
			t.Fatalf("cluster-specific %s changed: before=%+v after=%+v", path.String(), beforeValue, afterValue)
		}
	}
	if _, _, _, err := mutateTemplate(string(source), mutationOptions{Mode: "demo/kernel", PGVersion: 16}); output.StatusCodeOf(err, 0) != output.CodeStyConfigureInvalidArgs {
		t.Fatalf("demo/kernel accepted a global version override: %v", err)
	}
}

func pigstyConfTestRoot(t *testing.T) string {
	t.Helper()
	if configured := os.Getenv("PIGSTY_CONF_DIR"); configured != "" {
		info, err := os.Stat(configured)
		if err != nil {
			t.Fatalf("PIGSTY_CONF_DIR %q: %v", configured, err)
		}
		if !info.IsDir() {
			t.Fatalf("PIGSTY_CONF_DIR %q is not a directory", configured)
		}
		return filepath.Clean(configured)
	}
	candidates := make([]string, 0, 2)
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, "pigsty", "conf"))
	}
	candidates = append(candidates, filepath.Join("..", "..", "..", "pigsty", "conf"))
	for _, candidate := range candidates {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return filepath.Clean(candidate)
		}
	}
	t.Skip("Pigsty conf corpus is unavailable; set PIGSTY_CONF_DIR to enable it")
	return ""
}

func TestConfigureNativeEndToEndAbsoluteOutput(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	template := `all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    region: default
    node_tune: oltp
    pg_version: 18
    pg_conf: oltp.yml
`
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte(template), 0644); err != nil {
		t.Fatalf("write template: %v", err)
	}

	outPath := filepath.Join(tmp, "abs-out.yml")
	locale := false
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		PrimaryIP:        "192.168.0.10",
		Region:           "default",
		OutputFile:       outPath,
		NonInteractive:   true,
		CPUCount:         8,
		LocaleAvailable:  &locale,
		Generate:         false,
		Skip:             false,
		UseProxy:         false,
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got: %+v", result)
	}
	resultData, ok := result.Data.(*ConfigureData)
	if !ok || resultData.Kind != ConfigureKind {
		t.Fatalf("configure data = %#v, want kind %q", result.Data, ConfigureKind)
	}
	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	got := string(data)
	if strings.Contains(got, defaultPrimaryIP) {
		t.Fatalf("expected ip replacement in output, got:\n%s", got)
	}
	if !strings.Contains(got, "192.168.0.10") {
		t.Fatalf("expected configured primary ip, got:\n%s", got)
	}
}

func TestConfigureNativeMultipleIPsAndDomain(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	template := `all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    second_ip: 10.10.10.11
    third_ip: 10.10.10.12
    fourth_ip: 10.10.10.13
    fifth_ip: 10.10.10.14
    sixth_ip: 10.10.10.15
    seventh_ip: 10.10.10.16
    eighth_ip: 10.10.10.17
    ninth_ip: 10.10.10.18
    tenth_ip: 10.10.10.19
    untouched_ip: 10.10.10.20
    infra_portal:
      home: { domain: i.pigsty }
      other: { domain: cli.pigsty }
    node_etc_hosts: '${admin_ip} i.pigsty'
    region: default
    pg_version: 18
`
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte(template), 0644); err != nil {
		t.Fatal(err)
	}

	outPath := filepath.Join(tmp, "multi.yml")
	locale := false
	primaryIPs := make([]string, MaxConfigureIPs)
	for index := range primaryIPs {
		primaryIPs[index] = fmt.Sprintf("192.0.2.%d", index+10)
	}
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		PrimaryIP:        strings.Join(primaryIPs, ","),
		Domain:           "infra.example.com",
		Region:           "default",
		OutputFile:       outPath,
		CPUCount:         8,
		LocaleAvailable:  &locale,
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got: %+v", result)
	}
	data, ok := result.Data.(*ConfigureData)
	if !ok {
		t.Fatalf("configure data type = %T", result.Data)
	}
	if data.PrimaryIP != "192.0.2.10" || !slices.Equal(data.PrimaryIPs, primaryIPs) {
		t.Fatalf("unexpected reported primary IPs: primary=%q all=%v", data.PrimaryIP, data.PrimaryIPs)
	}
	if data.Domain != "infra.example.com" {
		t.Fatalf("reported domain = %q", data.Domain)
	}

	rendered, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(rendered)
	for _, expected := range []string{
		"admin_ip: 192.0.2.10",
		"second_ip: 192.0.2.11",
		"third_ip: 192.0.2.12",
		"fourth_ip: 192.0.2.13",
		"fifth_ip: 192.0.2.14",
		"sixth_ip: 192.0.2.15",
		"seventh_ip: 192.0.2.16",
		"eighth_ip: 192.0.2.17",
		"ninth_ip: 192.0.2.18",
		"tenth_ip: 192.0.2.19",
		"untouched_ip: 10.10.10.20",
		"domain: infra.example.com",
		"domain: cli.pigsty",
		"${admin_ip} infra.example.com",
	} {
		if !strings.Contains(got, expected) {
			t.Fatalf("configured output omitted %q:\n%s", expected, got)
		}
	}
}

func TestConfigureNativeReportsAppliedAndDiscardedIPs(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	t.Setenv("PATH", t.TempDir())
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	template := `all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    second_ip: 10.10.10.11
    region: default
    pg_version: 18
`
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte(template), 0644); err != nil {
		t.Fatal(err)
	}

	provided := []string{"192.0.2.10", "192.0.2.11", "192.0.2.12"}
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		PrimaryIP:        strings.Join(provided, ","),
		Region:           "default",
		OutputFile:       "partial.yml",
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("configure failed: %+v", result)
	}
	data, ok := result.Data.(*ConfigureData)
	if !ok {
		t.Fatalf("configure data type = %T", result.Data)
	}
	wantReplacements := []ConfigureIPReplacement{
		{From: "10.10.10.10", To: "192.0.2.10"},
		{From: "10.10.10.11", To: "192.0.2.11"},
	}
	if !slices.Equal(data.IPReplacements, wantReplacements) || !slices.Equal(data.DiscardedIPs, []string{"192.0.2.12"}) {
		t.Fatalf("replacement report = %+v discarded=%v", data.IPReplacements, data.DiscardedIPs)
	}
	warning := "3 IPs given, only 2 replaced; discard: 192.0.2.12"
	if !slices.Contains(data.Warnings, warning) {
		t.Fatalf("missing discard warning %q in %v", warning, data.Warnings)
	}

	text := data.Text()
	mapping := strings.Join([]string{
		"[ OK ] Replace IP placeholder:",
		"    10.10.10.10  ->  192.0.2.10",
		"    10.10.10.11  ->  192.0.2.11",
	}, "\n")
	if !strings.Contains(text, mapping) || !strings.Contains(text, "[WARN] "+warning) {
		t.Fatalf("formatted replacement report missing:\n%s", text)
	}
	if strings.Contains(text, "10.10.10.12  ->") || strings.Contains(text, "192.0.2.10,192.0.2.11,192.0.2.12") {
		t.Fatalf("replacement report included an unused mapping or raw IP list:\n%s", text)
	}
}

func TestConfigureNativeOutputUsesPrivateFileMode(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	template := `all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    region: default
    pg_version: 18
    grafana_admin_password: pigsty
`
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte(template), 0644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmp, "generated.yml")
	t.Setenv("PATH", t.TempDir())
	locale := false
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		PrimaryIP:        "192.168.0.10",
		Region:           "default",
		OutputFile:       outPath,
		Generate:         true,
		LocaleAvailable:  &locale,
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("expected success, got %+v", result)
	}
	info, err := os.Stat(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Fatalf("generated config mode = %04o, want 0600", got)
	}
}

func TestConfigureNativeRejectsTemplateAsOutput(t *testing.T) {
	for _, test := range []struct {
		name       string
		outputFile func(*testing.T, string, string) string
	}{
		{name: "exact path", outputFile: func(_ *testing.T, _, _ string) string { return filepath.Join("conf", "meta.yml") }},
		{name: "hardlink alias", outputFile: func(t *testing.T, home, templatePath string) string {
			path := filepath.Join(home, "template-hardlink.yml")
			if err := os.Link(templatePath, path); err != nil {
				t.Skipf("hardlink unavailable: %v", err)
			}
			return path
		}},
		{name: "symlinked parent", outputFile: func(t *testing.T, home, _ string) string {
			alias := filepath.Join(home, "conf-alias")
			if err := os.Symlink(filepath.Join(home, "conf"), alias); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			return filepath.Join(alias, "meta.yml")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			home := t.TempDir()
			confDir := filepath.Join(home, "conf")
			if err := os.MkdirAll(confDir, 0755); err != nil {
				t.Fatal(err)
			}
			original := []byte("all:\n  vars:\n    admin_ip: 10.10.10.10\n    region: default\n    pg_version: 18\n")
			templatePath := filepath.Join(confDir, "meta.yml")
			if err := os.WriteFile(templatePath, original, 0644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", t.TempDir())
			locale := false
			result := ConfigureNative(ConfigureOptions{
				PigstyHome:       home,
				Mode:             "meta",
				Region:           "default",
				OutputFile:       test.outputFile(t, home, templatePath),
				Skip:             true,
				LocaleAvailable:  &locale,
				DisablePreflight: true,
			})
			if result == nil || result.Success || result.Code != output.CodeStyConfigureInvalidArgs {
				t.Fatalf("expected invalid-argument rejection, got %+v", result)
			}
			if !strings.Contains(result.Message, "must not overwrite its source template") {
				t.Fatalf("unexpected error: %q", result.Message)
			}
			got, err := os.ReadFile(templatePath)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, original) {
				t.Fatalf("source template changed after rejection:\n%s", got)
			}
		})
	}
}

func TestConfigureNativeReportsIPCollisionAsInvalidArgument(t *testing.T) {
	home := t.TempDir()
	confDir := filepath.Join(home, "conf", "ha")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	template := `all:
  children:
    infra:
      hosts:
        10.10.10.10: { infra_seq: 1 }
        10.10.10.11: { infra_seq: 2 }
  vars:
    admin_ip: 10.10.10.10
    region: default
    pg_version: 18
`
	if err := os.WriteFile(filepath.Join(confDir, "trio.yml"), []byte(template), 0644); err != nil {
		t.Fatal(err)
	}
	outputPath := filepath.Join(home, "generated.yml")
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       home,
		Mode:             "ha/trio",
		PrimaryIP:        "10.10.10.11",
		Region:           "default",
		OutputFile:       outputPath,
		NonInteractive:   true,
		DisablePreflight: true,
	})
	if result == nil || result.Success || result.Code != output.CodeStyConfigureInvalidArgs {
		t.Fatalf("expected invalid-argument collision, got %+v", result)
	}
	if !strings.Contains(result.Message, "collides with unreplaced template key 10.10.10.11") || strings.Contains(result.Message, "failed to parse inventory template") {
		t.Fatalf("unexpected collision diagnostic: %q", result.Message)
	}
	if _, err := os.Stat(outputPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("collision should not create output, stat error=%v", err)
	}
}

func TestConfigureNativeBetaPGSuggestsDedicatedTemplate(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	meta := `all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    region: default
    node_repo_modules: 'node,infra,pgsql'
    pg_version: 18
`
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte(meta), 0644); err != nil {
		t.Fatalf("write template: %v", err)
	}
	if err := os.WriteFile(filepath.Join(confDir, betaPGMode()+".yml"), []byte("all: {}\n"), 0644); err != nil {
		t.Fatalf("write beta pg template: %v", err)
	}

	outPath := filepath.Join(tmp, "out.yml")
	t.Setenv("PATH", t.TempDir())
	locale := false
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		PrimaryIP:        "192.168.0.10",
		Region:           "default",
		PGVersion:        betaPGMajorString(),
		OutputFile:       outPath,
		NonInteractive:   true,
		CPUCount:         8,
		LocaleAvailable:  &locale,
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got: %+v", result)
	}
	data, ok := result.Data.(*ConfigureData)
	if !ok {
		t.Fatalf("unexpected result data type: %T", result.Data)
	}
	suggested := false
	for _, w := range data.Warnings {
		if strings.Contains(w, "pig sty conf -c "+betaPGMode()) {
			suggested = true
		}
	}
	if !suggested {
		t.Fatalf("expected beta pg template suggestion warning, got: %v", data.Warnings)
	}

	out, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	if !strings.Contains(string(out), "node_repo_modules: 'node,infra,pgsql,beta'") {
		t.Fatalf("expected beta repo module in output, got:\n%s", out)
	}
}

func TestConfigureNativePGMajorTemplateSkipsVersionRewrite(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	template := fmt.Sprintf(`all:
  children: {}
  vars:
    admin_ip: 10.10.10.10
    region: default
    node_repo_modules: node,infra,pgsql,beta
    pg_version: %d
    pg_packages: [ %s ]
`, pgver.BetaMajor, betaPGMainPackage())
	if err := os.WriteFile(filepath.Join(confDir, betaPGMode()+".yml"), []byte(template), 0644); err != nil {
		t.Fatalf("write template: %v", err)
	}

	outPath := filepath.Join(tmp, "out.yml")
	t.Setenv("PATH", t.TempDir())
	locale := false
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             betaPGMode(),
		PrimaryIP:        "192.168.0.10",
		PGVersion:        "16",
		Region:           "default",
		OutputFile:       outPath,
		NonInteractive:   true,
		CPUCount:         8,
		LocaleAvailable:  &locale,
		DisablePreflight: true,
	})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got: %+v", result)
	}
	data, ok := result.Data.(*ConfigureData)
	if !ok {
		t.Fatalf("unexpected result data type: %T", result.Data)
	}
	if data.PGVersion != "16" {
		t.Fatalf("expected reported pg_version to preserve requested flag, got %q", data.PGVersion)
	}
	if data.EffectivePGVersion != strconv.Itoa(pgver.BetaMajor) {
		t.Fatalf("effective pg_version = %q", data.EffectivePGVersion)
	}
	warnings := strings.Join(data.Warnings, "\n")
	if !strings.Contains(warnings, "ignored") || !strings.Contains(warnings, "no declared IPv4 hosts") || !strings.Contains(warnings, "PIG_INFRA_GROUP_MISSING") {
		t.Fatalf("expected ignored-version warning: %v", data.Warnings)
	}

	out, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output: %v", err)
	}
	got := string(out)
	if !strings.Contains(got, betaPGVersionLine()) || strings.Contains(got, "pg_version: 16") {
		t.Fatalf("expected beta pg template to keep its pg_version, got:\n%s", got)
	}
}

func TestConfigureNativeInvalidVersion(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte("all:\n  vars:\n    region: default\n"), 0644); err != nil {
		t.Fatalf("write template: %v", err)
	}

	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		PGVersion:        "21",
		DisablePreflight: true,
	})
	if result == nil || result.Success {
		t.Fatalf("expected failure, got: %+v", result)
	}
	if result.Code != output.CodeStyConfigureInvalidArgs {
		t.Fatalf("unexpected code: %d", result.Code)
	}
}

func TestConfigureNativeTemplateNotFound(t *testing.T) {
	tmp := t.TempDir()
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "meta",
		DisablePreflight: true,
	})
	if result == nil || result.Success {
		t.Fatalf("expected failure, got: %+v", result)
	}
	if result.Code != output.CodeStyConfigureTemplateNotFound {
		t.Fatalf("unexpected code: %d", result.Code)
	}
}

func TestConfigureNativeValidationFailureDoesNotOverwriteOutput(t *testing.T) {
	tmp := t.TempDir()
	confDir := filepath.Join(tmp, "conf")
	if err := os.MkdirAll(confDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(confDir, "meta.yml"), []byte("wrong_root: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	outPath := filepath.Join(tmp, "pigsty.yml")
	const original = "do-not-overwrite\n"
	if err := os.WriteFile(outPath, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	result := ConfigureNative(ConfigureOptions{
		PigstyHome: tmp, Mode: "meta", PrimaryIP: defaultPrimaryIP, Region: "default",
		OutputFile: outPath, DisablePreflight: true, Force: true,
	})
	if result == nil || result.Success {
		t.Fatalf("expected validation failure, got %+v", result)
	}
	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != original {
		t.Fatalf("failed configure overwrote output: %q", got)
	}
}

func TestConfigureNativeRejectTraversalMode(t *testing.T) {
	tmp := t.TempDir()
	result := ConfigureNative(ConfigureOptions{
		PigstyHome:       tmp,
		Mode:             "../meta",
		DisablePreflight: true,
	})
	if result == nil || result.Success {
		t.Fatalf("expected failure, got: %+v", result)
	}
	if result.Code != output.CodeStyConfigureInvalidArgs {
		t.Fatalf("unexpected code: %d", result.Code)
	}
}

func TestConfigureDataText(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	data := &ConfigureData{
		Mode:               "meta",
		TemplatePath:       "/tmp/conf/meta.yml",
		OutputPath:         "/tmp/pigsty.yml",
		Region:             "default",
		PrimaryIP:          "10.10.10.10",
		SSHPort:            "2222",
		PGVersion:          "17",
		EffectivePGVersion: "18",
		Warnings:           []string{"warn-a"},
	}
	text := data.Text()
	expected := strings.Join([]string{
		fmt.Sprintf("configure pigsty %s begin", config.PigstyVersion),
		"[ OK ] mode       = meta",
		"[ OK ] template   = /tmp/conf/meta.yml",
		"[ OK ] output     = /tmp/pigsty.yml",
		"[ OK ] region     = default",
		"[ OK ] pg_version = 18",
		"[ OK ] ssh_port   = 2222",
		"[ OK ] primary_ip = 10.10.10.10",
		"[WARN] warn-a",
		"  → pig inv edit",
		"  → pig sty deploy",
	}, "\n")
	if text != expected {
		t.Fatalf("unexpected configure text output:\n%s\nwant:\n%s", text, expected)
	}
	if strings.Contains(text, "effective_pg_version") {
		t.Fatalf("text output leaked structured field name: %s", text)
	}
}

func TestConfigureDataTextCustomOutputCommand(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	data := &ConfigureData{
		Mode:         "meta",
		TemplatePath: "/tmp/conf/meta.yml",
		OutputPath:   "/tmp/custom inventory.yml",
		Region:       "default",
		PrimaryIP:    "10.10.10.10",
		PGVersion:    "17",
	}

	text := data.Text()
	if !strings.Contains(text, "[ OK ] pg_version = 17") {
		t.Fatalf("requested pg_version fallback missing:\n%s", text)
	}
	expected := strings.Join([]string{
		"  → pig inv edit -i '/tmp/custom inventory.yml'",
		"  → pig sty deploy -i '/tmp/custom inventory.yml'",
	}, "\n")
	if !strings.Contains(text, expected) {
		t.Fatalf("custom inventory commands missing or unsafe:\n%s", text)
	}
}

func TestConfigureDataTextSameBasenameCustomOutput(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	data := &ConfigureData{
		Mode:              "meta",
		TemplatePath:      "/srv/pigsty/conf/meta.yml",
		OutputPath:        "/tmp/staging/pigsty.yml",
		Region:            "default",
		PrimaryIP:         defaultPrimaryIP,
		defaultOutputPath: "/srv/pigsty/pigsty.yml",
	}
	text := data.Text()
	for _, expected := range []string{
		"pig inv edit -i /tmp/staging/pigsty.yml",
		"pig sty deploy -i /tmp/staging/pigsty.yml",
	} {
		if !strings.Contains(text, expected) {
			t.Fatalf("same-basename custom output omitted %q:\n%s", expected, text)
		}
	}
}

func TestConfigureDataTextOutputDiffersFromActiveInventory(t *testing.T) {
	t.Setenv("NO_COLOR", "1")
	data := &ConfigureData{
		Mode:                "meta",
		TemplatePath:        "/srv/pigsty/conf/meta.yml",
		OutputPath:          "/srv/pigsty/pigsty.yml",
		Region:              "default",
		PrimaryIP:           defaultPrimaryIP,
		defaultOutputPath:   "/srv/pigsty/pigsty.yml",
		activeInventoryPath: "/srv/pigsty/existing.yml",
	}
	if text := data.Text(); !strings.Contains(text, "pig sty deploy -i /srv/pigsty/pigsty.yml") {
		t.Fatalf("next action did not pin the newly generated inventory:\n%s", text)
	}
}

func TestValidatePGVersion(t *testing.T) {
	tests := []struct {
		input   string
		want    int
		wantErr bool
	}{
		{input: "", want: 0},
		{input: "15", want: 15},
		{input: "18", want: 18},
		{input: "19", want: 19},
		{input: "20", want: 20},
		{input: "14", wantErr: true},
		{input: "12", wantErr: true},
		{input: "21", wantErr: true},
		{input: "abc", wantErr: true},
	}
	for _, tt := range tests {
		got, err := validatePGVersion(tt.input)
		if tt.wantErr {
			if err == nil {
				t.Fatalf("expected error for %q, got version=%d", tt.input, got)
			}
			continue
		}
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", tt.input, err)
		}
		if got != tt.want {
			t.Fatalf("version mismatch for %q: got=%d want=%d", tt.input, got, tt.want)
		}
	}

	withSimulatedBetaPG(t, 20)
	if got, err := validatePGVersion("20"); err != nil || got != 20 {
		t.Fatalf("simulated beta version 20 failed: got=%d err=%v", got, err)
	}
}

func TestResolveTemplatePathGuardsTraversal(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, "conf"), 0755); err != nil {
		t.Fatalf("mkdir conf: %v", err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "conf", "meta.yml"), []byte("all: {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	_, path, err := resolveTemplatePath(tmp, "meta")
	if err != nil {
		t.Fatalf("resolve safe path failed: %v", err)
	}
	if !strings.HasSuffix(path, filepath.Join("conf", "meta.yml")) {
		t.Fatalf("unexpected path: %q", path)
	}
	if _, _, err := resolveTemplatePath(tmp, "../meta"); err == nil {
		t.Fatal("expected traversal path to fail")
	}
}

func TestBuildProxyEnv(t *testing.T) {
	if proxy := buildProxyEnv(false); proxy != nil {
		t.Fatalf("expected nil proxy when disabled, got: %#v", proxy)
	}

	t.Setenv("HTTP_PROXY", "")
	t.Setenv("http_proxy", "http://lowercase-http")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("https_proxy", "")
	t.Setenv("ALL_PROXY", "socks5://all")
	t.Setenv("all_proxy", "")
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	proxy := buildProxyEnv(true)
	if proxy["http_proxy"] != "http://lowercase-http" {
		t.Fatalf("expected lowercase http_proxy fallback, got: %#v", proxy)
	}
	if proxy["https_proxy"] != "socks5://all" {
		t.Fatalf("expected https_proxy fallback from all_proxy, got: %#v", proxy)
	}
	if proxy["all_proxy"] != "socks5://all" {
		t.Fatalf("expected all_proxy value, got: %#v", proxy)
	}
	if proxy["no_proxy"] != defaultNoProxy {
		t.Fatalf("expected default no_proxy fallback, got: %#v", proxy)
	}
}

func TestShouldSetLocale(t *testing.T) {
	if !shouldSetLocale(0, false) {
		t.Fatal("expected locale enabled when effective pg version is not resolved")
	}
	if shouldSetLocale(16, false) {
		t.Fatal("expected locale disabled for pg16 without locale support")
	}
	if !shouldSetLocale(16, true) {
		t.Fatal("expected locale enabled when locale support exists")
	}
	if !shouldSetLocale(17, false) {
		t.Fatal("expected locale enabled for pg>=17")
	}
}

func TestMutatePinnedKernelLocaleUsesEffectiveVersion(t *testing.T) {
	for _, test := range []struct {
		mode    string
		version int
		want    bool
	}{
		{mode: "polar", version: 16, want: false},
		{mode: "mssql", version: 17, want: true},
		{mode: "polar", version: 17, want: true},
	} {
		t.Run(fmt.Sprintf("%s_pg%d", test.mode, test.version), func(t *testing.T) {
			content := fmt.Sprintf("all:\n  vars:\n    pg_version: %d\n", test.version)
			got, _, _, err := mutateTemplate(content, mutationOptions{
				Mode: test.mode, PrimaryIP: defaultPrimaryIP, LocaleAvailable: false,
			})
			if err != nil {
				t.Fatal(err)
			}
			if present := strings.Contains(got, "pg_locale: C.UTF-8"); present != test.want {
				t.Fatalf("locale present=%v, want %v:\n%s", present, test.want, got)
			}
		})
	}
}

func TestMutateTemplateLocaleSettingsIdempotent(t *testing.T) {
	mutate := func(content string, version int) string {
		t.Helper()
		got, _, _, err := mutateTemplate(content, mutationOptions{
			Mode: "meta", PrimaryIP: defaultPrimaryIP, PGVersion: version, CPUCount: 8,
		})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	content := "all:\n  vars:\n    pg_version: 18\n"
	withLocale := mutate(content, 18)
	if !strings.Contains(withLocale, "pg_locale: C.UTF-8") {
		t.Fatalf("expected locale block inserted, got:\n%s", withLocale)
	}
	again := mutate(withLocale, 18)
	if strings.Count(again, "pg_locale: C.UTF-8") != 1 {
		t.Fatalf("expected locale block inserted only once, got:\n%s", again)
	}

	noPgVersion := "all:\n  vars:\n    region: default\n"
	if got := mutate(noPgVersion, 0); got != noPgVersion {
		t.Fatalf("expected content unchanged without pg_version, got:\n%s", got)
	}
}

func TestRandomPassword(t *testing.T) {
	got, err := randomPassword(32)
	if err != nil {
		t.Fatalf("randomPassword error: %v", err)
	}
	if len(got) != 32 {
		t.Fatalf("unexpected password length: %d", len(got))
	}
	matched, err := regexp.MatchString(`^[A-Za-z0-9]{32}$`, got)
	if err != nil {
		t.Fatalf("regexp error: %v", err)
	}
	if !matched {
		t.Fatalf("password contains non-alphanumeric characters: %q", got)
	}
}

func TestMutateTemplateDocumentWarnsWhenSingleIPHasNoPlaceholder(t *testing.T) {
	content := "all:\n  vars:\n    admin_ip: 192.168.5.5\n"
	result, err := mutateTemplateDocument(content, mutationOptions{Mode: "custom", PrimaryIPs: []string{"10.0.0.50"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.DiscardedIPs) != 1 || result.DiscardedIPs[0] != "10.0.0.50" {
		t.Fatalf("discarded ips = %v", result.DiscardedIPs)
	}
	found := false
	for _, warning := range result.Warnings {
		if strings.Contains(warning, "10.0.0.50") {
			found = true
		}
	}
	if !found {
		t.Fatalf("single discarded --ip produced no warning: %v", result.Warnings)
	}
}

func TestConfigureOSPGWarningEL8PG19(t *testing.T) {
	oldGOOS := goosFn
	oldOSCode := config.OSCode
	t.Cleanup(func() {
		goosFn = oldGOOS
		config.OSCode = oldOSCode
	})

	goosFn = func() string { return "linux" }
	config.OSCode = "el8"

	if got := configureOSPGWarning("meta", 19); got == "" || !strings.Contains(got, "el8") || !strings.Contains(got, "15,16,17,18") {
		t.Fatalf("el8 configureOSPGWarning(19) = %q, want EL8 PG19 warning", got)
	}
	if got := configureOSPGWarning("fork/ivory", 19); got != "" {
		t.Errorf("unexpected warning for IvorySQL on EL8: %s", got)
	}
	if got := configureOSPGWarning("fork/mimus", 19); !strings.Contains(got, "el8") {
		t.Errorf("missing Mimus PG19 platform warning on EL8: %q", got)
	}
	if got := configureOSPGWarning("meta", 18); got != "" {
		t.Fatalf("el8 configureOSPGWarning(18) = %q, want empty", got)
	}

	config.OSCode = "el9"
	if got := configureOSPGWarning("meta", 19); got != "" {
		t.Fatalf("el9 configureOSPGWarning(19) = %q, want empty", got)
	}

	goosFn = func() string { return "darwin" }
	config.OSCode = "el8"
	if got := configureOSPGWarning("meta", 19); got != "" {
		t.Fatalf("darwin configureOSPGWarning(19) = %q, want empty", got)
	}
}

func TestMutateTemplateClusterPinnedForkPGVersion(t *testing.T) {
	clusterOnlyIvory := `all:
  vars:
    admin_ip: 10.10.10.10
  children:
    pg-ivory:
      hosts:
        10.10.10.10: { pg_seq: 1, pg_role: primary }
      vars:
        pg_cluster: pg-ivory
        pg_mode: ivory
        pg_version: 18
`
	if _, _, _, err := mutateTemplate(clusterOnlyIvory, mutationOptions{
		Mode: "fork/ivory", PrimaryIP: defaultPrimaryIP, PGVersion: 18, CPUCount: 4, LocaleAvailable: true,
	}); err != nil {
		t.Fatalf("fork/ivory -v 18 with cluster-pinned pg_version failed: %v", err)
	}
	if _, _, _, err := mutateTemplate(clusterOnlyIvory, mutationOptions{
		Mode: "fork/ivory", PrimaryIP: defaultPrimaryIP, PGVersion: 17, CPUCount: 4, LocaleAvailable: true,
	}); err == nil || !strings.Contains(err.Error(), "supported majors: [18]") {
		t.Fatalf("fork/ivory -v 17 err = %v, want supported majors [18]", err)
	}

	mixedPolar := `all:
  vars:
    admin_ip: 10.10.10.10
    pg_version: 18
  children:
    pg-polar:
      hosts:
        10.10.10.10: { pg_seq: 1, pg_role: primary }
      vars:
        pg_cluster: pg-polar
        pg_mode: polar
        pg_version: 17
`
	if _, _, _, err := mutateTemplate(mixedPolar, mutationOptions{
		Mode: "fork/polar", PrimaryIP: defaultPrimaryIP, PGVersion: 17, CPUCount: 4, LocaleAvailable: true,
	}); err != nil {
		t.Fatalf("fork/polar -v 17 failed: %v", err)
	}
	if _, _, _, err := mutateTemplate(mixedPolar, mutationOptions{
		Mode: "fork/polar", PrimaryIP: defaultPrimaryIP, PGVersion: 18, CPUCount: 4, LocaleAvailable: true,
	}); err == nil || !strings.Contains(err.Error(), "supported majors: [17]") {
		t.Fatalf("fork/polar -v 18 err = %v, want supported majors [17]", err)
	}
}

func TestConfigureInheritedKernelPins(t *testing.T) {
	for _, declaration := range []string{
		"  children:\n    db:\n      vars: {pg_version: 17}\n",
		"  hosts:\n    db: {pg_version: 17}\n",
		"  children:\n    db:\n      children:\n        replicas:\n          hosts:\n            db: {pg_version: 17}\n",
	} {
		content := "all:\n  vars: {admin_ip: 10.10.10.10, pg_mode: polar, pg_version: 18}\n" + declaration
		doc, err := inventory.Parse("polar.yml", []byte(content))
		if err != nil {
			t.Fatal(err)
		}
		prepared, err := preparePGTemplate(doc, "fork/polar", 17)
		if err != nil || strings.Count(string(prepared.Document.Bytes()), "pg_version: 17") != 2 {
			t.Fatalf("PG 17: prepared=%v err=%v", prepared, err)
		}
		if _, err := preparePGTemplate(doc, "fork/polar", 18); output.StatusCodeOf(err, 0) != output.CodeStyConfigureInvalidArgs {
			t.Fatalf("PG 18 should not overwrite the inherited kernel pin: %v", err)
		}
	}
}

func TestConfigureFatKeepsOfflineRepoMajors(t *testing.T) {
	content := `all:
  vars:
    pg_version: 18
    repo_extra_packages: [pg18-full, pg17-full, pg16-full, pg15-full]
    pg_packages: 'vendor-pg18-addon,pg18-main  pg18-client'
  children:
    db:
      vars: {pg_extensions: [pg18-time, pg18-gis, my_pg18-addon]}
`
	doc, err := inventory.Parse("fat.yml", []byte(content))
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := preparePGTemplate(doc, "fat", 17)
	if err != nil {
		t.Fatal(err)
	}
	got := string(prepared.Document.Bytes())
	for _, part := range []string{"pg_version: 17", "[pg17-time, pg17-gis, my_pg18-addon]", "vendor-pg18-addon,pg17-main  pg17-client", "[pg18-full, pg17-full, pg16-full, pg15-full]"} {
		if !strings.Contains(got, part) {
			t.Fatalf("missing %s:\n%s", part, got)
		}
	}
}

func TestConfigureCitusPG19(t *testing.T) {
	const template = "all:\n  vars:\n    pg_version: 18\n    pg_mode: citus\n    pg_packages: [pg18-main, citus]\n    pg_libs: citus\n"
	result, err := mutateTemplateDocument(template, mutationOptions{Mode: "ha/citus", PGVersion: 19})
	if err != nil {
		t.Fatal(err)
	}
	got := string(result.Document.Bytes())
	if result.EffectivePGVersion != 19 || !strings.Contains(got, "[pg19-main, citus]") || !strings.Contains(got, "pg_libs: citus") {
		t.Fatalf("Citus on PG19: %s", got)
	}
}

func TestPigstyNamedTemplateVersionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		mode      string
		good, bad int
	}{
		{"rich", 19, 20}, {"fat", 19, 20}, {"docker", 19, 20}, {"supabase", 19, 20}, {"app/supa", 19, 20},
		{"demo/demo", 19, 20}, {"demo/saas", 19, 20}, {"fork/pgsql", 19, 20}, {"vibe", 18, 19},
		{"ha/citus", 19, 20}, {"build/oss", 19, 20}, {"pg19", 19, 18},
		{"app/discourse", 18, 19}, {"app/discourse", 18, 17},
		{"app/keycloak", 18, 19}, {"app/insforge", 18, 19}, {"app/jumpserver", 19, 15}, {"fork/ivory", 18, 17}, {"demo/kernel", 0, 18},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			doc, err := inventory.Parse("template.yml", []byte("all:\n  vars: {pg_version: 19}\n"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := preparePGTemplate(doc, tc.mode, tc.good); err != nil {
				t.Fatal(err)
			}
			if _, err := preparePGTemplate(doc, tc.mode, tc.bad); output.StatusCodeOf(err, 0) != output.CodeStyConfigureInvalidArgs {
				t.Fatalf("accepted %s PG%d: %v", tc.mode, tc.bad, err)
			}
		})
	}
}

func TestConfigurePublishRespectsInventoryLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "inventory.yml")
	if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	target := configureOutput{path: path, before: info}
	lock, err := utils.LockFileForUpdate(path)
	if err != nil {
		t.Fatal(err)
	}
	result := target.publish([]byte("new"))
	lock.Close()
	if result == nil || result.Code != output.CodeStyConfigureConflict {
		t.Fatalf("publish into a locked file = %+v", result)
	}
	if body, _ := os.ReadFile(path); string(body) != "old" {
		t.Fatal("replaced the locked file")
	}
	if result := target.publish([]byte("new")); result != nil {
		t.Fatal(result)
	}
}

func TestConfigurePG19To18ScopedAliases(t *testing.T) {
	const template = `all:
  children:
    legacy:
      vars: {pg_cluster: pg-old, pg_version: 17, pg_packages: [pg17-main]}
    fresh:
      vars:
        pg_cluster: pg-new
        pg_packages: [pg19, pg19-main, pg17-client, vendor-pg19-addon]
        pg_extensions: [pg19-time, pg19-feat, timescaledb, pg_repack]
      hosts:
        db1: {pg_version: 19, pg_packages: [pg19-main]}
  vars:
    node_repo_modules: node,infra,pgsql
    pg_version: 19
    repo_packages: [pg15-core, pg16-core, pg17-core, pg18-core, pg19-core]
    repo_extra_packages: "{{ 'pg19-main' }}"
`
	for _, mode := range []string{"meta", "fat"} {
		got, _, _, err := mutateTemplate(template, mutationOptions{Mode: mode, PGVersion: 18})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			"pg_version: 18", "pg_version: 17, pg_packages: [pg17-main]", "db1: {pg_version: 19, pg_packages: [pg19-main]}",
			"[pg18, pg18-main, pg17-client, vendor-pg19-addon]", "[pg18-time, pg18-feat, timescaledb, pg_repack]",
			"{{ 'pg19-main' }}",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("%s missing %s", mode, want)
			}
		}
		if strings.Contains(got, "pg19-core") != (mode == "fat") || strings.Contains(got, "beta") {
			t.Errorf("%s rewrote an offline cache or enabled beta", mode)
		}
	}
}

func TestPG19ProjectPreservesClusterPins(t *testing.T) {
	for _, tc := range []struct {
		mode, vars    string
		request, want int
	}{
		{"custom", "pg_version: 17, pg_cluster: pg-old", 0, 0},
		{"fork/mssql", "pg_mode: mssql, pg_version: 17", 0, 0},
		{"demo/wool", "pg_cluster: pg-meta, pg_version: 19", 18, 18},
		{"pg18", "pg_cluster: pg-meta", 0, 18},
		{"custom", "pg_version: '{{ local_major }}', pg_cluster: pg-meta", 0, 0},
	} {
		body := "all:\n  vars: {node_repo_modules: pgsql}\n  children:\n    pg-meta:\n      vars: {" + tc.vars + "}\n"
		doc, err := inventory.Parse("template.yml", []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		result, err := preparePGTemplate(doc, tc.mode, tc.request)
		if err != nil || result.EffectivePGVersion != tc.want {
			t.Fatalf("%s expected PG %d, err %v", tc.mode, tc.want, err)
		}
		got := string(result.Document.Bytes())
		if tc.want == 0 && got != body || tc.want == 18 && (strings.Count(got, "pg_version:") != 1 || !strings.Contains(got, "pg_version: 18")) {
			t.Errorf("unexpected %s inventory: %s", tc.mode, got)
		}
	}
}
