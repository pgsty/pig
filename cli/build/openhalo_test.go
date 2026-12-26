package build

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestOpenHaloBuildTargets(t *testing.T) {
	oldType, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldType, oldCode })
	config.OSType, config.OSCode = config.DistroEL, "el9"
	for _, name := range strings.Fields("openhalo openhalodb openhalodb-19 aux_mysql") {
		targets, err := resolveBuildTargets([]string{name}, "")
		if err != nil || !slices.Equal(targets, []string{"openhalodb-19"}) {
			t.Fatalf("%s targets = %v, err = %v", name, targets, err)
		}
		if got := getSourceFiles(name); !slices.Equal(got, []string{"openhalodb-19.0.0.tar.gz"}) {
			t.Errorf("%s sources = %v", name, got)
		}
	}
	archive := "openhalodb-18.6.1.tar.gz"
	if got := getSourceFiles(archive); !slices.Equal(got, []string{archive}) {
		t.Errorf("literal source filename %s resolved to %v", archive, got)
	}
	aliases := strings.Fields("openhalo openhalodb openhalodb-19 aux_mysql")
	targets, err := resolveBuildTargets(aliases, "19")
	if err != nil || !slices.Equal(targets, []string{"openhalodb-19"}) {
		t.Fatalf("PG19 aliases produced %v, err = %v", targets, err)
	}
}

func TestOpenHaloBuildRejectsUnavailableTargetsBeforeDownload(t *testing.T) {
	oldType, oldCode, oldHome := config.OSType, config.OSCode, config.HomeDir
	t.Cleanup(func() { config.OSType, config.OSCode, config.HomeDir = oldType, oldCode, oldHome })
	for _, tc := range []struct{ distro, osCode, pkg, versions, reason string }{
		{config.DistroEL, "el9", "openhalo", "18", "requires --pg 19"},
		{config.DistroEL, "el9", "openhalo-19", "", "unsupported OpenHalo"},
		{config.DistroEL, "el9", "openhalo19", "", "unsupported OpenHalo"},
		{config.DistroEL, "el9", "openhalo-18", "", "unsupported OpenHalo"},
		{config.DistroDEB, "d12", "openhalodb-14", "", "unsupported OpenHalo"},
		{config.DistroEL, "el9", "openhalodb-17", "", "unsupported OpenHalo"},
		{config.DistroEL, "el8", "openhalo", "", "el8"},
		{config.DistroDEB, "d12", "openhalo", "19,18", "requires --pg 19"},
	} {
		config.OSType, config.OSCode, config.HomeDir = tc.distro, tc.osCode, t.TempDir()
		mixed := []string{"citus", tc.pkg}
		for _, check := range []struct {
			name string
			run  func() error
		}{
			{"dep", func() error { return InstallDepsList(mixed, tc.versions) }},
			{"ext", func() error { return BuildExtensions(mixed, tc.versions, false) }},
			{"pkg", func() error { return BuildPackages(mixed, tc.versions, false, false) }},
			{"make", func() error { return BuildMake(tc.pkg, tc.versions, false) }},
		} {
			if err := check.run(); err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("%s %s %s --pg %q: %v, want %q", tc.osCode, check.name, tc.pkg, tc.versions, err, tc.reason)
			}
		}
		if entries, err := os.ReadDir(config.HomeDir); err != nil || len(entries) != 0 {
			t.Fatalf("invalid request touched build home: %v, %v", entries, err)
		}
	}
}

func TestRetiredOpenHaloDownloadNames(t *testing.T) {
	oldHome := config.HomeDir
	config.HomeDir = t.TempDir()
	t.Cleanup(func() { config.HomeDir = oldHome })
	for _, name := range strings.Fields("openhalo14 openhalo-14 openhalodb-14 openhalo18 openhalo-18 openhalodb-18 openhalo-19 openhalo19") {
		if err := DownloadSources([]string{"openhalo", name}, false, false); err == nil {
			t.Errorf("accepted obsolete download name %s", name)
		}
	}
	if entries, err := os.ReadDir(config.HomeDir); err != nil || len(entries) != 0 {
		t.Fatalf("invalid download touched build home: %v, %v", entries, err)
	}
}

func TestKernelPackageBuildUsesMatchingRecipe(t *testing.T) {
	oldType, oldCode, oldHome := config.OSType, config.OSCode, config.HomeDir
	t.Cleanup(func() { config.OSType, config.OSCode, config.HomeDir = oldType, oldCode, oldHome })
	for _, tc := range []struct{ distro, osCode, dir, manager, pkg, versions, recipe, major, target, archive string }{
		{config.DistroEL, "el9", "rpmbuild", "dnf", "openhalo", "", "openhalodb-19", "19", "openhalodb-19", "openhalodb-19.0.0.tar.gz"},
		{config.DistroDEB, "d12", "debbuild", "apt", "aux_mysql", "", "openhalodb-19", "19", "openhalodb-19", "openhalodb-19.0.0.tar.gz"},
		{config.DistroEL, "el9", "rpmbuild", "dnf", "ivorysql-contrib", "", "ivorysql-contrib", "19", "ivorysql-19-contrib", "ivorysql-19-contrib-6.0-sources.tar.gz"},
		{config.DistroDEB, "d13", "debbuild", "apt", "ivorysql-contrib", "18", "ivorysql-contrib", "18", "ivorysql-18-contrib", "ivorysql-18-contrib-5.7-sources.tar.gz"},
		{config.DistroDEB, "d13", "debbuild", "apt", "ivorysql-19-contrib", "", "ivorysql-contrib", "19", "ivorysql-19-contrib", "ivorysql-19-contrib-6.0-sources.tar.gz"},
	} {
		t.Run(tc.osCode+"/"+tc.pkg, func(t *testing.T) {
			home, bin := t.TempDir(), t.TempDir()
			config.OSType, config.OSCode, config.HomeDir = tc.distro, tc.osCode, home
			// Assert the exact cache key before exercising the offline build.
			key, err := sourceTarget(tc.target)
			if err != nil || key != tc.target || !slices.Equal(getSourceFiles(key), []string{tc.archive}) {
				t.Fatalf("source for %s = %q, %v, want %s", tc.target, key, err, tc.archive)
			}
			root := filepath.Join(home, tc.dir)
			src := filepath.Join(home, "ext", "src")
			for _, path := range []string{src, filepath.Join(root, "SPECS"), filepath.Join(root, tc.recipe, "debian")} {
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			writeBuildFixture(t, filepath.Join(src, tc.archive), "cached source", 0600)
			spec := filepath.Join(root, "SPECS", tc.recipe+".spec")
			writeBuildFixture(t, spec, "Name: "+tc.recipe+"\n", 0600)
			control, dep := "Build-Depends: halo-build-dep\n", "halo-build-dep"
			if tc.recipe == "ivorysql-contrib" {
				control = "Build-Depends:\n ivorysql-@PG_MAJOR@ (>= @IVORY_VERSION@),\n ivorysql-@PG_MAJOR@ (<< @IVORY_NEXT@.0)\n"
				dep = "ivorysql-" + tc.major
			}
			writeBuildFixture(t, filepath.Join(root, tc.recipe, "debian", "control"), control, 0600)
			t.Setenv("PIG_NO_SUDO", "1")
			t.Setenv("PIG_HALO_DEP_LOG", filepath.Join(home, "dep.log"))
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			writeBuildFixture(t, filepath.Join(bin, tc.manager), "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PIG_HALO_DEP_LOG\"\n", 0700)
			target := tc.target
			writeBuildFixture(t, filepath.Join(root, "Makefile"), ".PHONY: "+target+"\n"+target+":\n\t@test -s \"$$PIG_HALO_DEP_LOG\"\n", 0600)
			if err := DownloadSources([]string{tc.target}, false, false); err != nil {
				t.Fatal(err)
			}
			if err := BuildPackage(tc.pkg, tc.versions, false, false); err != nil {
				t.Fatal(err)
			}
			want := "install\n-y\n" + dep + "\n"
			if tc.distro == config.DistroEL {
				want = "builddep\n-y\n--define\npgmajorversion " + tc.major + "\n" + spec + "\n"
			}
			got, err := os.ReadFile(filepath.Join(home, "dep.log"))
			if err != nil || string(got) != want {
				t.Fatalf("dependency arguments = %q, err = %v, want %q", got, err, want)
			}
		})
	}
}

func TestIvorySQLContribBuildTargets(t *testing.T) {
	oldType, oldCode := config.OSType, config.OSCode
	t.Cleanup(func() { config.OSType, config.OSCode = oldType, oldCode })
	config.OSType, config.OSCode = config.DistroEL, "el9"

	for _, tc := range []struct {
		pkg, pg, wantTarget, wantSrc, wantSpec, wantDepPG string
	}{
		{"ivorysql-contrib", "", "ivorysql-19-contrib", "ivorysql-19-contrib-6.0-sources.tar.gz", "ivorysql-contrib", "19"},
		{"ivorysql-contrib", "19", "ivorysql-19-contrib", "ivorysql-19-contrib-6.0-sources.tar.gz", "ivorysql-contrib", "19"},
		{"ivorysql-contrib", "18", "ivorysql-18-contrib", "ivorysql-18-contrib-5.7-sources.tar.gz", "ivorysql-contrib", "18"},
		{"ivorysql-19-contrib", "", "ivorysql-19-contrib", "ivorysql-19-contrib-6.0-sources.tar.gz", "ivorysql-contrib", "19"},
		{"ivorysql-18-contrib", "", "ivorysql-18-contrib", "ivorysql-18-contrib-5.7-sources.tar.gz", "ivorysql-contrib", "18"},
	} {
		targets, err := resolveBuildTargets([]string{tc.pkg}, tc.pg)
		if err != nil || !slices.Equal(targets, []string{tc.wantTarget}) {
			t.Fatalf("%s --pg %q => %v, err=%v (want %s)", tc.pkg, tc.pg, targets, err, tc.wantTarget)
		}
		if tc.pg == "" {
			if key, err := sourceTarget(tc.pkg); err != nil || key != tc.wantTarget {
				t.Errorf("sourceTarget(%s) = %s, %v, want %s", tc.pkg, key, err, tc.wantTarget)
			}
		}
		if got := getSourceFiles(tc.wantTarget); !slices.Equal(got, []string{tc.wantSrc}) {
			t.Errorf("sources(%s) = %v, want %s", tc.wantTarget, got, tc.wantSrc)
		}
		if spec, depPG, _ := resolveRPMBuildSpecAndPG(tc.pkg, tc.pg); spec != tc.wantSpec || depPG != tc.wantDepPG {
			t.Errorf("resolveRPMBuildSpecAndPG(%s, %q) = (%s, %s), want (%s, %s)", tc.pkg, tc.pg, spec, depPG, tc.wantSpec, tc.wantDepPG)
		}
		if recipe := resolveDebBuildRecipe(tc.pkg); recipe != "ivorysql-contrib" {
			t.Errorf("resolveDebBuildRecipe(%s) = %s, want ivorysql-contrib", tc.pkg, recipe)
		}
	}
	if _, err := resolveBuildTargets([]string{"ivorysql-contrib"}, "17"); err == nil {
		t.Fatal("accepted unsupported ivorysql-contrib PG 17")
	}
	if _, err := resolveBuildTarget("ivorysql-contrib", "18,19"); err == nil || !strings.Contains(err.Error(), "ivorysql-18-contrib ivorysql-19-contrib") {
		t.Errorf("wrong multi-major example: %v", err)
	}
	if _, err := resolveBuildTarget("ivorysql-19-contrib", "18"); err == nil || !strings.Contains(err.Error(), "ivorysql-19-contrib conflicts") {
		t.Errorf("wrong conflicting target: %v", err)
	}
}
