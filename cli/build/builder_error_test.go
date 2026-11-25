package build

import (
	"os"
	"path/filepath"
	"pig/internal/config"
	"reflect"
	"strings"
	"testing"
	"time"

	"pig/cli/ext"
)

func TestBuildFailureLabels(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		pgVers []int
		builds map[int]*BuildTask
		want   []string
	}{
		{
			name:   "rpm: single failure",
			osType: config.DistroEL,
			pgVers: []int{16, 17},
			builds: map[int]*BuildTask{
				16: {Success: true},
				17: {Success: false},
			},
			want: []string{"PG17"},
		},
		{
			name:   "rpm: missing task treated as failure",
			osType: config.DistroEL,
			pgVers: []int{16, 17},
			builds: map[int]*BuildTask{
				16: {Success: true},
			},
			want: []string{"PG17"},
		},
		{
			name:   "deb: failure",
			osType: config.DistroDEB,
			pgVers: []int{16},
			builds: map[int]*BuildTask{
				0: {Success: false},
			},
			want: []string{"ALL"},
		},
		{
			name:   "deb: missing task treated as failure",
			osType: config.DistroDEB,
			pgVers: []int{16},
			builds: map[int]*BuildTask{},
			want:   []string{"ALL"},
		},
		{
			name:   "deb: success",
			osType: config.DistroDEB,
			pgVers: []int{16},
			builds: map[int]*BuildTask{
				0: {Success: true},
			},
			want: nil,
		},
		{
			name:   "rpm: all success",
			osType: config.DistroEL,
			pgVers: []int{16, 17},
			builds: map[int]*BuildTask{
				16: {Success: true},
				17: {Success: true},
			},
			want: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := buildFailureLabels(tt.osType, tt.pgVers, tt.builds)
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("buildFailureLabels() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFindArtifactRejectsStaleAndAcceptsChangedPackage(t *testing.T) {
	home := t.TempDir()
	builder := &ExtensionBuilder{
		OSType:  config.DistroEL,
		OSArch:  "x86_64",
		HomeDir: home,
		Extension: &ext.Extension{
			RpmPkg: "test_$v",
		},
	}
	dir := filepath.Join(home, "rpmbuild", "RPMS", "x86_64")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "test_17-1.x86_64.rpm")
	if err := os.WriteFile(artifact, []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	task := &BuildTask{BeginTime: time.Now(), baseline: builder.snapshotArtifacts([]int{17})}
	if err := builder.findArtifact(17, task); err == nil {
		t.Fatal("stale artifact was accepted")
	}
	if err := os.WriteFile(artifact, []byte("new-package"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := builder.findArtifact(17, task); err != nil {
		t.Fatalf("changed artifact was rejected: %v", err)
	}
	if task.Artifact != artifact || task.Size != int64(len("new-package")) {
		t.Fatalf("artifact result = %q size=%d", task.Artifact, task.Size)
	}
}

func TestFindDebianArtifactsRequiresEveryExpectedVersion(t *testing.T) {
	home := t.TempDir()
	builder := &ExtensionBuilder{
		OSType:     config.DistroDEB,
		HomeDir:    home,
		PGVersions: []int{17, 18},
		Extension: &ext.Extension{
			DebPkg: "postgresql-$v-test",
		},
	}
	task := &BuildTask{baseline: builder.snapshotArtifacts(builder.PGVersions)}
	dir := filepath.Join(home, "ext", "pkg")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "postgresql-17-test_1_amd64.deb")
	if err := os.WriteFile(artifact, []byte("package"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := builder.findDebianArtifacts(task); err == nil || !strings.Contains(err.Error(), "18") {
		t.Fatalf("partial Debian artifact error = %v", err)
	}
	if task.Artifact != artifact {
		t.Fatalf("partial artifact reporting = %q", task.Artifact)
	}
}

func TestCountNonEmptyLines(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"", 0},
		{"\n", 0},
		{"a", 1},
		{"a\nb", 2},
		{"a\nb\n", 2},
		{"a\n\nb\n", 2},
		{"  a \n  \n b \n", 2},
	}
	for _, tt := range tests {
		if got := countNonEmptyLines(tt.in); got != tt.want {
			t.Fatalf("countNonEmptyLines(%q) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

func TestDefaultBuilderPGVersions_DebianFiltersByDebPgAndInstalled(t *testing.T) {
	// Preserve globals that defaultBuilderPGVersions depends on.
	oldOSType := config.OSType
	oldOSCode := config.OSCode
	oldOSArch := config.OSArch
	oldDebLib := debianPgLibDir
	t.Cleanup(func() {
		config.OSType = oldOSType
		config.OSCode = oldOSCode
		config.OSArch = oldOSArch
		debianPgLibDir = oldDebLib
	})

	config.OSType = config.DistroDEB
	config.OSCode = "d12"
	config.OSArch = "amd64"

	tmp := t.TempDir()
	debianPgLibDir = tmp
	for _, dir := range []string{"17", "18"} {
		if err := os.MkdirAll(filepath.Join(tmp, dir), 0755); err != nil {
			t.Fatalf("mkdir fake pg dir: %v", err)
		}
	}

	e := &ext.Extension{
		Name:  "pljava",
		PgVer: []string{"18", "17"},
		DebPg: []string{"17"},
	}

	got := defaultBuilderPGVersions(e)
	want := []int{17}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaultBuilderPGVersions() = %v, want %v", got, want)
	}
}

func TestNewExtensionBuilderPreservesTargetsAcrossPackageMatrices(t *testing.T) {
	oldOS, oldCode, oldArch := config.OSType, config.OSCode, config.OSArch
	oldCatalog, oldDebLib := ext.Catalog, debianPgLibDir
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch = oldOS, oldCode, oldArch
		ext.Catalog, debianPgLibDir = oldCatalog, oldDebLib
	})
	debianPgLibDir = t.TempDir()
	for _, version := range []string{"17", "18"} {
		if err := os.Mkdir(filepath.Join(debianPgLibDir, version), 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, platform := range []struct{ os, code, arch, matrixPrefix string }{
		{config.DistroEL, "el9", "amd64", "el9i"},
		{config.DistroEL, "el9", "arm64", "el9a"},
		{config.DistroDEB, "d12", "amd64", "d12i"},
		{config.DistroDEB, "d12", "arm64", "d12a"},
	} {
		t.Run(platform.matrixPrefix, func(t *testing.T) {
			config.OSType, config.OSCode, config.OSArch = platform.os, platform.code, platform.arch
			for _, tc := range []struct {
				name      string
				matrix    []string
				supported []string
				want      []int
			}{
				{"no-matrix", nil, []string{"17", "18"}, []int{17, 18}},
				{"both-available", []string{":17:A:f:1:P:1.0", ":18:A:f:1:P:1.0"}, []string{"17", "18"}, []int{17, 18}},
				{"missing-package", []string{":17:A:f:1:P:1.0", ":18:M:f:0::"}, []string{"17", "18"}, []int{17, 18}},
				{"missing-cell", []string{":17:A:f:1:P:1.0"}, []string{"17", "18"}, []int{17, 18}},
				{"empty-matrix", []string{}, []string{"17", "18"}, []int{17, 18}},
				{"all-missing", []string{":17:M:f:0::", ":18:M:f:0::"}, []string{"17", "18"}, []int{17, 18}},
				{"metadata-limit", []string{":17:A:f:1:P:1.0", ":18:A:f:1:P:1.0"}, []string{"17"}, []int{17}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					e := &ext.Extension{Name: "build_probe", Pkg: "build_probe", Lead: true,
						PgVer: []string{"17", "18"}, RpmPg: tc.supported, DebPg: tc.supported}
					if tc.matrix != nil {
						matrix := make([]interface{}, 0, len(tc.matrix))
						for _, cell := range tc.matrix {
							matrix = append(matrix, platform.matrixPrefix+cell)
						}
						e.Extra = map[string]interface{}{"matrix": matrix}
					}
					ext.Catalog = &ext.ExtensionCatalog{ExtNameMap: map[string]*ext.Extension{e.Name: e}}
					builder, err := NewExtensionBuilder(e.Name)
					if err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(builder.PGVersions, tc.want) {
						t.Errorf("default build targets = %v, want %v", builder.PGVersions, tc.want)
					}
					if err := builder.UpdateVersion("17,18"); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(builder.PGVersions, []int{17, 18}) {
						t.Errorf("explicit build targets = %v, want [17 18]", builder.PGVersions)
					}
				})
			}
		})
	}
}

func TestBuildVersionForLog(t *testing.T) {
	tests := []struct {
		name   string
		osType string
		ext    *ext.Extension
		want   string
	}{
		{
			name:   "deb prefers DebVer",
			osType: config.DistroDEB,
			ext: &ext.Extension{
				Version: "1.5",
				DebVer:  "1.0",
			},
			want: "1.0",
		},
		{
			name:   "rpm prefers RpmVer",
			osType: config.DistroEL,
			ext: &ext.Extension{
				Version: "1.5",
				RpmVer:  "1.1",
			},
			want: "1.1",
		},
		{
			name:   "fallback to Extension.Version",
			osType: config.DistroDEB,
			ext: &ext.Extension{
				Version: "2.0",
			},
			want: "2.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &ExtensionBuilder{
				OSType:    tt.osType,
				Extension: tt.ext,
			}
			got := b.buildVersionForLog()
			if got != tt.want {
				t.Fatalf("buildVersionForLog() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestBuildSourceForLog(t *testing.T) {
	tests := []struct {
		name string
		ext  *ext.Extension
		want string
	}{
		{
			name: "prefer Source field when available",
			ext: &ext.Extension{
				Name:    "aux_mysql",
				Version: "2.0",
				Source:  "openhalodb-19.0.0.tar.gz",
			},
			want: "openhalodb-19.0.0.tar.gz",
		},
		{
			name: "keep multiple sources as one raw string",
			ext: &ext.Extension{
				Name:    "pgedge",
				Version: "18.3",
				Source:  "postgresql-18.3.tar.gz spock-5.0.6.tar.gz",
			},
			want: "postgresql-18.3.tar.gz spock-5.0.6.tar.gz",
		},
		{
			name: "empty when Source is missing",
			ext: &ext.Extension{
				Name:    "aux_mysql",
				Version: "1.5",
			},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &ExtensionBuilder{Extension: tt.ext}
			got := b.buildSourceForLog()
			if got != tt.want {
				t.Fatalf("buildSourceForLog() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestDefaultBuilderPGVersionsEmptyAndPlatformFiltering(t *testing.T) {
	oldOSType, oldOSCode, oldOSArch := config.OSType, config.OSCode, config.OSArch
	oldDebLib := debianPgLibDir
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch = oldOSType, oldOSCode, oldOSArch
		debianPgLibDir = oldDebLib
	})

	// PG19-only extension on EL8 must yield empty target list instead of falling back to PG19.
	config.OSType, config.OSCode, config.OSArch = config.DistroEL, "el8", "amd64"
	pg19Only := &ext.Extension{Name: "pg19_only", Pkg: "pg19_only", PgVer: []string{"19"}, RpmPg: []string{"19"}, DebPg: []string{"19"}}
	if got := defaultBuilderPGVersions(pg19Only); len(got) != 0 {
		t.Fatalf("el8 defaultBuilderPGVersions(pg19_only) = %v, want empty", got)
	}

	// Build() must fail fast when an extension resolves to zero supported PG versions.
	b := &ExtensionBuilder{
		PackageName: "pg19_only",
		Extension:   pg19Only,
		OSType:      config.DistroEL,
		PGVersions:  nil,
	}
	if err := b.Build(); err == nil || !strings.Contains(err.Error(), "no supported PostgreSQL versions") {
		t.Fatalf("Build() with empty PGVersions = %v, want error", err)
	}

	// DEB installed detection ignores retired PG14 and returns nil on zero overlap.
	config.OSType, config.OSCode, config.OSArch = config.DistroDEB, "d12", "amd64"
	tmp := t.TempDir()
	debianPgLibDir = tmp
	for _, dir := range []string{"14", "17", "18"} {
		if err := os.MkdirAll(filepath.Join(tmp, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if got := detectInstalledPGVersionsInDir(tmp); !reflect.DeepEqual(got, []int{17, 18}) {
		t.Fatalf("detectInstalledPGVersionsInDir = %v, want [17 18]", got)
	}
	if got := defaultBuilderPGVersions(pg19Only); len(got) != 0 {
		t.Fatalf("d12 defaultBuilderPGVersions(pg19_only with 17/18 installed) = %v, want empty", got)
	}
}

func TestDebBuildCommandEnvironmentPropagatesExplicitPG(t *testing.T) {
	base := []string{"PATH=/usr/bin"}

	singleEnv := debBuildCommandEnvironment(base, config.DistroDEB, false, "/usr/bin", true, []int{19})
	if v, _ := environmentValue(singleEnv, "PG_VERSIONS"); v != "19" {
		t.Fatalf("single PG_VERSIONS = %q, want 19", v)
	}
	if v, _ := environmentValue(singleEnv, "PG_SUPPORTED_VERSIONS"); v != "19" {
		t.Fatalf("single PG_SUPPORTED_VERSIONS = %q, want 19", v)
	}
	if v, _ := environmentValue(singleEnv, "PG_MAJOR"); v != "19" {
		t.Fatalf("single PG_MAJOR = %q, want 19", v)
	}
	if v, _ := environmentValue(singleEnv, "PG_CONFIG"); v != "/usr/lib/postgresql/19/bin/pg_config" {
		t.Fatalf("single PG_CONFIG = %q", v)
	}

	multiEnv := debBuildCommandEnvironment(base, config.DistroDEB, false, "/usr/bin", true, []int{18, 19})
	if v, _ := environmentValue(multiEnv, "PG_VERSIONS"); v != "18 19" {
		t.Fatalf("multi PG_VERSIONS = %q, want '18 19'", v)
	}
	if _, ok := environmentValue(multiEnv, "PG_MAJOR"); ok {
		t.Fatalf("multi PG build should not set single PG_MAJOR")
	}

	implicitEnv := debBuildCommandEnvironment(base, config.DistroDEB, false, "/usr/bin", false, []int{18, 19})
	if _, ok := environmentValue(implicitEnv, "PG_VERSIONS"); ok {
		t.Fatalf("implicit DEB build should not force PG_VERSIONS")
	}

	b := &ExtensionBuilder{
		HomeDir:    t.TempDir(),
		OSType:     config.DistroDEB,
		ExplicitPG: true,
		PGVersions: []int{18, 19},
		Extension:  &ext.Extension{Name: "pgvector", Pkg: "pgvector"},
	}
	cmd, _ := b.createDEBBuildCommand(18, &BuildTask{})
	if v, _ := environmentValue(cmd.Env, "PG_VERSIONS"); v != "18" {
		t.Fatalf("createDEBBuildCommand(18) PG_VERSIONS = %q, want 18", v)
	}
	if v, _ := environmentValue(cmd.Env, "PG_MAJOR"); v != "18" {
		t.Fatalf("createDEBBuildCommand(18) PG_MAJOR = %q, want 18", v)
	}
}
