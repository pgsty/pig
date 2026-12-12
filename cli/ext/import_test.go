package ext

import (
	"os"
	"path/filepath"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"reflect"
	"strings"
	"testing"
)

func TestImportPGTDEPreflightCodes(t *testing.T) {
	t.Cleanup(withResolveAliasTestEnv(t, config.DistroDEB, "", "d11", "arm64", loadEmbeddedCatalogForTest(t)))
	dir := filepath.Join(t.TempDir(), "import")
	for _, tc := range []struct{ major, code int }{{17, output.CodeExtensionInvalidArgs}, {18, output.CodeExtensionNoPackage}, {19, output.CodeExtensionNoPackage}} {
		res := ImportExtensionsResult(tc.major, []string{" pg_tde "}, dir)
		if res.Success || res.Code != tc.code {
			t.Errorf("PG %d: %+v, want code %d", tc.major, res, tc.code)
		}
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("preflight created an import directory: %v", err)
	}
}

func TestParseAptDependsOutput(t *testing.T) {
	input := `
Depends: libc6
Depends: libssl3
 |Depends: libfoo1
PreDepends: dpkg
Depends: <debconf-2.0>
 |Depends: <virtual-package>
Suggests: foo-doc
<none>
`
	got := parseAptDependsOutput(input)
	want := []string{"libc6", "libssl3", "libfoo1", "dpkg", "foo-doc"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseAptDependsOutput() = %#v, want %#v", got, want)
	}
}

func TestDownloadDEBSkipsVirtualDependencies(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	oldUser := config.CurrentUser
	t.Cleanup(func() { config.CurrentUser = oldUser })
	config.CurrentUser = "root"
	for name, script := range map[string]string{
		"apt-cache": "printf 'Depends: libc6\\nDepends: <debconf-2.0>\\n |Depends: <virtual>\\n'\n",
		"apt-get":   "printf '%s\\n' \"$@\" > args\nfor arg do case \"$arg\" in \\<*) exit 42;; esac; done\ntouch downloaded.deb\n",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	got, err := DownloadDEB([]string{"fixture"}, dir)
	if err != nil || !reflect.DeepEqual(got, []string{"fixture", "libc6"}) {
		t.Fatalf("download result=%v err=%v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "downloaded.deb")); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadAndExtOpsRejectInvalidResolvedPackageNames(t *testing.T) {
	if _, err := DownloadRPM([]string{"--version"}, t.TempDir()); err == nil {
		t.Fatal("DownloadRPM should reject leading '-' package names")
	}
	if _, err := DownloadDEB([]string{"--version"}, t.TempDir()); err == nil {
		t.Fatal("DownloadDEB should reject leading '-' package names")
	}

	oldCatalog, oldOS, oldCode := Catalog, config.OSType, config.OSCode
	t.Cleanup(func() { Catalog, config.OSType, config.OSCode = oldCatalog, oldOS, oldCode })
	config.OSType, config.OSCode = config.DistroDEB, "d12"
	Catalog = makeTestCatalog(
		&Extension{Name: "bad_flag", Pkg: "bad_flag", Lead: true, DebPkg: "--evil"},
		&Extension{Name: "bad_remove", Pkg: "bad_remove", Lead: true, DebPkg: "postgresql-18-"},
		&Extension{Name: "bad_install_mod", Pkg: "bad_install_mod", Lead: true, DebPkg: "postgresql-18+"},
		&Extension{Name: "empty_sep", Pkg: "empty_sep", Lead: true, DebPkg: " , , "},
	)

	if res := AddExtensions(18, []string{"bad_flag"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("AddExtensions(bad_flag) = %+v, want invalid args failure", res)
	}
	if res := AddExtensions(18, []string{"bad_remove"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("AddExtensions(bad_remove) = %+v, want invalid args failure", res)
	}
	if res := AddExtensions(18, []string{"empty_sep"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("AddExtensions(empty_sep) = %+v, want invalid args failure", res)
	}
	if res := UpgradeExtensions(18, []string{"bad_remove"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("UpgradeExtensions(bad_remove) = %+v, want invalid args failure", res)
	}
	if res := RmExtensions(18, []string{"bad_flag"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("RmExtensions(bad_flag) = %+v, want invalid args failure", res)
	}
	if res := RmExtensions(18, []string{"bad_install_mod"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("RmExtensions(bad_install_mod) = %+v, want invalid args failure", res)
	}
	if res := RmExtensions(18, []string{"bad_remove"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("RmExtensions(bad_remove) = %+v, want invalid args failure", res)
	}
	if res := RmExtensions(18, []string{"empty_sep"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("RmExtensions(empty_sep) = %+v, want invalid args failure", res)
	}
	if _, err := BuildAddPlan(18, []string{"bad_remove"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildAddPlan should fail on APT trailing '-' package")
	}
	if _, err := BuildAddPlan(18, []string{"empty_sep"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildAddPlan should fail on separator-only empty expansion")
	}
	if _, err := BuildRmPlan(18, []string{"bad_flag"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should fail on leading '-' package")
	}
	if _, err := BuildRmPlan(18, []string{"bad_install_mod"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should fail on APT trailing '+' package")
	}
	if _, err := BuildRmPlan(18, []string{"bad_remove"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should fail on APT trailing '-' package")
	}
	if _, err := BuildRmPlan(18, []string{"empty_sep"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should fail on separator-only empty expansion")
	}

	// ext import must also fail closed on separator-only empty expansion even when mixed with a valid extension.
	Catalog = makeTestCatalog(
		&Extension{Name: "good_ext", Pkg: "good_ext", Lead: true, DebPkg: "good-pkg"},
		&Extension{Name: "empty_sep", Pkg: "empty_sep", Lead: true, DebPkg: " , , "},
	)
	fakeBin := t.TempDir()
	for _, tool := range []string{"apt-get", "apt-cache"} {
		if err := os.WriteFile(filepath.Join(fakeBin, tool), []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if res := ImportExtensionsResult(18, []string{"good_ext", "empty_sep"}, t.TempDir()); res.Success || res.Code != 100101 {
		t.Fatalf("ImportExtensionsResult(mixed empty_sep) = %+v, want invalid args failure", res)
	}
}

func TestMergePackageCandidates(t *testing.T) {
	pkgs := []string{"pkgA", "pkgB", "pkgA"}
	deps := map[string][]string{
		"pkgA": {"dep1", "dep2", "dep1"},
		"pkgB": {"dep2", "dep3"},
	}

	got := mergePackageCandidates(pkgs, deps)
	want := []string{"pkgA", "pkgB", "dep1", "dep2", "dep3"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("mergePackageCandidates() = %#v, want %#v", got, want)
	}
}

func TestRunCommandInDirDoesNotChangeProcessWorkingDir(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd failed: %v", err)
	}

	workDir := t.TempDir()
	if err := utils.CommandInDir([]string{"sh", "-c", "touch marker.file"}, workDir); err != nil {
		t.Fatalf("CommandInDir failed: %v", err)
	}

	if _, err := os.Stat(filepath.Join(workDir, "marker.file")); err != nil {
		t.Fatalf("expected marker file in workDir, got error: %v", err)
	}

	cwdAfter, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd after run failed: %v", err)
	}
	if cwdAfter != cwd {
		t.Fatalf("process working directory changed: before=%s after=%s", cwd, cwdAfter)
	}
}

func TestSudoCommandInDirNonInteractive(t *testing.T) {
	oldUser, oldFormat, oldInput := config.CurrentUser, config.OutputFormat, os.Stdin
	t.Cleanup(func() { config.CurrentUser, config.OutputFormat, os.Stdin = oldUser, oldFormat, oldInput })
	config.CurrentUser = "caller"
	bin := t.TempDir()
	dir := t.TempDir()
	capture := filepath.Join(dir, "capture")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$PIG_TEST_EXT_ARGS\"\n[ \"$1\" != -n ] || shift\nexec \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "sudo"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("PIG_NO_SUDO", "")
	t.Setenv("PIG_TEST_EXT_ARGS", capture)
	for _, mode := range []string{"text", "env", "json", "yaml"} {
		t.Run(mode, func(t *testing.T) {
			config.OutputFormat = config.OUTPUT_TEXT
			t.Setenv("PIG_NON_INTERACTIVE", "")
			if mode == "env" {
				t.Setenv("PIG_NON_INTERACTIVE", "1")
			}
			if mode == "json" || mode == "yaml" {
				config.OutputFormat = mode
			}
			in, err := os.CreateTemp(t.TempDir(), "stdin")
			if err != nil {
				t.Fatal(err)
			}
			defer in.Close()
			_, _ = in.WriteString("sentinel\n")
			_, _ = in.Seek(0, 0)
			os.Stdin = in
			if err := utils.SudoCommandInDir([]string{"sh", "-c", `pwd -P > cwd; if read -r line; then printf '%s' "$line" > input; else : > input; fi`}, dir); err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(filepath.Join(dir, "input"))
			if (string(got) == "sentinel") != (mode == "text") {
				t.Errorf("input=%q mode=%s", got, mode)
			}
			cwd, _ := os.ReadFile(filepath.Join(dir, "cwd"))
			resolved, _ := filepath.EvalSymlinks(dir)
			if strings.TrimSpace(string(cwd)) != resolved {
				t.Errorf("cwd=%q", cwd)
			}
			if os.Geteuid() != 0 {
				args, _ := os.ReadFile(capture)
				if strings.HasPrefix(string(args), "-n\n") != (mode != "text") {
					t.Errorf("sudo argv=%q", args)
				}
			}
		})
	}
}

func TestResolveImportPackagesPrefersExplicitAliasOverExtPkgMap(t *testing.T) {
	oldOS, oldCode, oldArch, oldCatalog := config.OSType, config.OSCode, config.OSArch, Catalog
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch, Catalog = oldOS, oldCode, oldArch, oldCatalog
	})
	config.OSType, config.OSCode, config.OSArch = config.DistroEL, "el9", "amd64"
	cat := &ExtensionCatalog{
		ExtNameMap: map[string]*Extension{},
		ExtPkgMap:  map[string]*Extension{},
	}
	ivory := &Extension{Name: "ivorysql_ora", Pkg: "ivorysql", RpmPkg: "ivorysql-$v", DebPkg: "ivorysql-$v"}
	cat.ExtNameMap[ivory.Name] = ivory
	cat.ExtPkgMap[ivory.Pkg] = ivory
	Catalog = cat

	aliases := newPackageAliases(cat)
	pkgs, failed, emptyBad := resolveImportPackages(aliases, 18, []string{"ivorysql"})
	if emptyBad != "" || len(failed) != 0 || len(pkgs) != 2 || pkgs[0] != "ivorysql-18" || pkgs[1] != "ivorysql-18-contrib" {
		t.Fatalf("resolveImportPackages(ivorysql) = (%v, %v, %q), want [ivorysql-18 ivorysql-18-contrib]", pkgs, failed, emptyBad)
	}
}
