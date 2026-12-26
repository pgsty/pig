package build

import (
	"fmt"
	"os"
	"path/filepath"
	"pig/cli/ext"
	"pig/internal/config"
	"strconv"
	"strings"
	"testing"
)

func TestShouldUseMakeForKernelPackageShortcut(t *testing.T) {
	tests := []struct {
		name  string
		input string
		ext   *ext.Extension
		want  bool
	}{
		{
			name:  "kernel name itself",
			input: "orioledb",
			ext: &ext.Extension{
				Name:  "orioledb",
				Pkg:   "orioledb",
				Extra: map[string]interface{}{"kernel": "orioledb"},
			},
			want: true,
		},
		{
			name:  "kernel package alias",
			input: "openhalo",
			ext: &ext.Extension{
				Name:  "aux_mysql",
				Pkg:   "openhalo",
				Extra: map[string]interface{}{"kernel": "openhalodb"},
			},
			want: true,
		},
		{
			name:  "ivorysql kernel package",
			input: "ivorysql",
			ext: &ext.Extension{
				Name:  "ivorysql_ora",
				Pkg:   "ivorysql",
				Extra: map[string]interface{}{"kernel": "ivorysql"},
			},
			want: true,
		},
		{
			name:  "kernel-bound component stays regular extension",
			input: "spock",
			ext: &ext.Extension{
				Name:  "spock",
				Pkg:   "spock",
				Extra: map[string]interface{}{"kernel": "pgedge"},
			},
			want: false,
		},
		{
			name:  "regular extension",
			input: "pg_duckdb",
			ext: &ext.Extension{
				Name: "pg_duckdb",
				Pkg:  "pg_duckdb",
			},
			want: false,
		},
		{
			name:  "plain make fallback is not a shortcut",
			input: "pgedge-17",
			ext:   nil,
			want:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := shouldUseMakeForKernelPackage(tt.input, tt.ext)
			if got != tt.want {
				t.Fatalf("shouldUseMakeForKernelPackage(%q) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestResolveMakeBuildTargetForKernelPackageAlias(t *testing.T) {
	extension := &ext.Extension{
		Name:  "aux_mysql",
		Pkg:   "openhalo",
		Extra: map[string]interface{}{"kernel": "openhalodb"},
	}

	got := resolveMakeBuildTarget("openhalo", extension)
	want := "openhalodb-19"
	if got != want {
		t.Fatalf("resolveMakeBuildTarget(openhalo) = %q, want %q", got, want)
	}
}

func TestResolveMakeBuildTargetForIvorySQL(t *testing.T) {
	extension := &ext.Extension{
		Name:  "ivorysql_ora",
		Pkg:   "ivorysql",
		Extra: map[string]interface{}{"kernel": "ivorysql"},
	}

	got := resolveMakeBuildTarget("ivorysql", extension)
	want := "ivorysql"
	if got != want {
		t.Fatalf("resolveMakeBuildTarget(ivorysql) = %q, want %q", got, want)
	}
}

func TestBuildMakeAndPackageRejectInvalidPGVersions(t *testing.T) {
	oldOSType, oldOSCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldOSType, oldOSCode })
	config.OSType, config.OSCode = config.DistroEL, "el9"

	for _, tc := range []struct {
		fragment string
		run      func() error
	}{
		{"PG version 14 is not supported", func() error { return BuildMake("pgedge", "14", false) }},
		{"invalid PG version", func() error { return BuildMake("pgedge", ",", false) }},
		{"PG version 14 is not supported", func() error { return BuildPackage("pgedge", "14", false, false) }},
		{"PG version 14 is not supported", func() error { return BuildCloudberryPackage("14", false, false) }},
		{"conflicts with --pg", func() error { return BuildPackages([]string{"pgtde", "pgtde-18"}, "19", false, false) }},
		{"no pgtde recipe", func() error { return BuildPackages([]string{"pgtde-17"}, "", false, false) }},
		{"one --pg major", func() error { return BuildExtensions([]string{"pgtde"}, "18,19", false) }},
		{"does not select", func() error { return BuildPackages([]string{"pgtde", "unknown-make-goal"}, "19", false, false) }},
	} {
		if err := tc.run(); err == nil || !strings.Contains(err.Error(), tc.fragment) {
			t.Errorf("got %v, want %q", err, tc.fragment)
		}
	}
}

func TestPGTDEBuildPipelineUsesSelectedRecipe(t *testing.T) {
	oldHome, oldType, oldCode, oldCatalog := config.HomeDir, config.OSType, config.OSCode, ext.Catalog
	t.Cleanup(func() {
		config.HomeDir, config.OSType, config.OSCode, ext.Catalog = oldHome, oldType, oldCode, oldCatalog
	})
	for _, tc := range []struct{ distro, code, dir, manager, pkg, pg, want string }{
		{config.DistroEL, "el9", "rpmbuild", "dnf", "pgtde", "19", "19"},
		{config.DistroDEB, "d12", "debbuild", "apt", "pg_tde", "18", "18"},
		{config.DistroEL, "el8", "rpmbuild", "dnf", "pgtde", "", "18"},
		{config.DistroDEB, "d13", "debbuild", "apt", "pgtde", "", "19"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			config.HomeDir, config.OSType, config.OSCode = home, tc.distro, tc.code
			root, src := filepath.Join(home, tc.dir), filepath.Join(home, "ext", "src")
			for _, dir := range []string{src, filepath.Join(root, "SPECS"), filepath.Join(root, "pgtde", "debian")} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			e := &ext.Extension{Name: "pg_tde", Pkg: "pg_tde", Source: "pgtde-18.7.sources.sha256 pgtde-19.0.sources.sha256 core18 core19"}
			ext.Catalog = &ext.ExtensionCatalog{ExtNameMap: map[string]*ext.Extension{"pg_tde": e}}
			ext.Catalog.ExtNameMap["vector"] = &ext.Extension{Name: "vector", Pkg: "pgvector"}
			if err := BuildMake("vector", "18", false); err == nil || !strings.Contains(err.Error(), "does not select") {
				t.Fatalf("direct Make bypassed the catalog builder: %v", err)
			}
			manifest := map[string]string{"18": "pgtde-18.7.sources.sha256", "19": "pgtde-19.0.sources.sha256"}[tc.want]
			writeBuildFixture(t, filepath.Join(src, manifest), strings.Repeat("a", 64)+"  core"+tc.want+"\n", 0600)
			writeBuildFixture(t, filepath.Join(src, "core"+tc.want), "cached", 0600)
			major, err := strconv.Atoi(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			files, err := pgtdeSourceFiles(major, src, false, nil)
			if err != nil || len(files) != 1 || files[0] != "core"+tc.want {
				t.Fatalf("sources=%v err=%v", files, err)
			}
			writeBuildFixture(t, filepath.Join(root, "SPECS", "pgtde.spec"), "Name: pgtde\n", 0600)
			writeBuildFixture(t, filepath.Join(root, "pgtde", "debian", "control"), "Build-Depends: pgdev-PGVERSION\n", 0600)
			t.Setenv("PIG_NO_SUDO", "1")
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("PIG_TEST_DEP", filepath.Join(home, "deps"))
			writeBuildFixture(t, filepath.Join(bin, tc.manager), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PIG_TEST_DEP\"\n", 0700)
			writeBuildFixture(t, filepath.Join(root, "Makefile"), "pgtde: pgtde-18\npgtde-18 pgtde-19 pgedge-17:\n\t@echo $@ >> built\n", 0600)
			if err := BuildPackages([]string{tc.pkg}, tc.pg, false, false); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(home, "deps"))
			wantDep := "pgdev-" + tc.want
			if tc.distro == config.DistroEL {
				wantDep = "pgmajorversion " + tc.want
			}
			if err != nil || !strings.Contains(string(data), wantDep) {
				t.Fatalf("deps=%q err=%v", data, err)
			}
			if err := BuildExtensions([]string{"pgedge"}, "17", false); err != nil {
				t.Fatal(err)
			}
			built, err := os.ReadFile(filepath.Join(root, "built"))
			if want := fmt.Sprintf("pgtde-%s\npgedge-17\n", tc.want); err != nil || string(built) != want {
				t.Fatalf("built=%q want=%q err=%v", built, want, err)
			}
		})
	}
}

func TestKernelRecipeDefaultAcrossBuildStages(t *testing.T) {
	oldType, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldType, oldCode })
	config.OSType, config.OSCode = config.DistroEL, "el9"
	for _, tc := range []struct{ name, major string }{{"ivorysql", "19"}, {"babelfish", "18"}, {"orioledb", "18"}, {"pgedge", "18"}} {
		t.Run(tc.name, func(t *testing.T) {
			target, err := resolveBuildTarget(tc.name, "")
			want := tc.name + "-" + tc.major
			if err != nil || target != want {
				t.Errorf("Make goal = %s, %v, want %s", target, err, want)
			}
			spec, major, _ := resolveRPMBuildSpecAndPG(target, "")
			if spec != tc.name || major != tc.major {
				t.Errorf("RPM dependency selection = %s PG%s, want %s PG%s", spec, major, tc.name, tc.major)
			}
			if src, err := sourceTarget(tc.name); err != nil || src != want {
				t.Errorf("source bundle = %s, %v, want %s", src, err, want)
			}
			if _, err := sourceTarget(tc.name + "-20"); err == nil {
				t.Error("accepted a source target with no recipe")
			}
		})
	}
}

func TestEL8KernelDefaults(t *testing.T) {
	oldType, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldType, oldCode })
	config.OSType, config.OSCode = config.DistroEL, "el8"
	for _, name := range []string{"ivorysql", "ivorysql-contrib", "babelfish", "pgtde"} {
		want := kernelTargetName(name, 18)
		if target, err := resolveBuildTarget(name, ""); err != nil || target != want {
			t.Errorf("%s target = %s, %v, want %s", name, target, err, want)
		}
		if src, err := sourceTarget(name); err != nil || src != want {
			t.Errorf("%s source = %s, %v, want %s", name, src, err, want)
		}
	}
}

func TestKernelPG19BuildInputs(t *testing.T) {
	oldType, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldType, oldCode })
	for _, tc := range []struct{ base, code, archive string }{
		{"ivorysql", "el8", "ivorysql-6.0.tar.gz"}, {"pgedge", "el9", "postgresql-19.0.tar.gz"},
		{"babelfish", "el9", "babelfish-19-19.0-7.0.0~alpha1.tar.gz"},
	} {
		config.OSType, config.OSCode = config.DistroEL, tc.code
		target, err := resolveBuildTarget(tc.base, "19")
		if err != nil || target != tc.base+"-19" {
			t.Fatalf("%s on %s = %s, %v", tc.base, tc.code, target, err)
		}
		files := getSourceFiles(target)
		if len(files) == 0 || files[0] != tc.archive {
			t.Errorf("%s files = %v", target, files)
		}
	}
}
