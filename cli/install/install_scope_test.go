package install

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
)

func TestInstallPackagesLocalScope(t *testing.T) {
	origRun := runPackageInstall
	origQuery := runPackageQuery
	origType, origCode, origVersion := config.OSType, config.OSCode, config.OSVersion
	t.Cleanup(func() {
		runPackageInstall = origRun
		runPackageQuery = origQuery
		config.OSType, config.OSCode, config.OSVersion = origType, origCode, origVersion
	})

	var calls [][]string
	runPackageInstall = func(args []string) error {
		calls = append(calls, append([]string(nil), args...))
		return nil
	}
	var queryName string
	var queryCalls [][]string
	runPackageQuery = func(name string, args ...string) ([]byte, error) {
		queryName = name
		queryCalls = append(queryCalls, append([]string(nil), args...))
		return []byte("provider\n"), nil
	}
	config.OSType, config.OSCode, config.OSVersion = config.DistroEL, "el10", "10"
	if err := InstallPackagesWithOptions(0, []string{"node-bootstrap"}, PackageOptions{Yes: true, LocalOnly: true}); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 2 {
		t.Fatalf("package calls = %v", calls)
	}
	for _, want := range []string{"dnf", "--disablerepo=*", "--enablerepo=pigsty-local", "makecache"} {
		if !slices.Contains(calls[0], want) {
			t.Fatalf("local refresh argv missing %q: %v", want, calls[0])
		}
	}
	for _, want := range []string{"dnf", "--disablerepo=*", "--enablerepo=pigsty-local", "install", "-y", "ansible"} {
		if !slices.Contains(calls[1], want) {
			t.Fatalf("local install argv missing %q: %v", want, calls[1])
		}
	}
	if queryName != "dnf" {
		t.Fatalf("local query command = %q", queryName)
	}
	if len(queryCalls) == 0 {
		t.Fatal("local package provider query was not called")
	}
	for _, queryArgs := range queryCalls {
		for _, want := range []string{"--disablerepo=*", "--enablerepo=pigsty-local", "repoquery", "--available", "--whatprovides"} {
			if !slices.Contains(queryArgs, want) {
				t.Fatalf("local query argv missing %q: %v", want, queryArgs)
			}
		}
	}
}

func TestVerifyLocalPackagesAvailableAcceptsELProviders(t *testing.T) {
	origQuery := runPackageQuery
	origType := config.OSType
	t.Cleanup(func() {
		runPackageQuery = origQuery
		config.OSType = origType
	})
	config.OSType = config.DistroEL
	providers := map[string]string{"python3": "python36\n", "dnf-utils": "yum-utils\n"}
	runPackageQuery = func(name string, args ...string) ([]byte, error) {
		if name != "dnf" || !slices.Contains(args, "--whatprovides") {
			t.Fatalf("EL provider query = %s %v", name, args)
		}
		idx := slices.Index(args, "--whatprovides")
		if idx < 0 || idx+1 >= len(args) {
			t.Fatalf("EL provider query omitted capability: %v", args)
		}
		return []byte(providers[args[idx+1]]), nil
	}
	if err := verifyLocalPackagesAvailable("dnf", []string{"python3", "dnf-utils"}, PackageOptions{LocalOnly: true}); err != nil {
		t.Fatalf("provider-backed EL packages were rejected: %v", err)
	}
	if err := verifyLocalPackagesAvailable("dnf", []string{"missing"}, PackageOptions{LocalOnly: true}); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("missing EL capability result = %v", err)
	}
}

func TestInstallPackagesAPTUsesNativeRetries(t *testing.T) {
	origRun := runPackageInstall
	origType, origCode, origVersion := config.OSType, config.OSCode, config.OSVersion
	t.Cleanup(func() {
		runPackageInstall = origRun
		config.OSType, config.OSCode, config.OSVersion = origType, origCode, origVersion
	})

	var call []string
	runPackageInstall = func(args []string) error {
		call = append([]string(nil), args...)
		return nil
	}
	config.OSType, config.OSCode, config.OSVersion = config.DistroDEB, "u24", "24"
	if err := InstallPackagesWithOptions(0, []string{"tar"}, PackageOptions{Yes: true, NoTranslation: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"apt-get", "Acquire::Retries=3", "install", "-y", "tar"} {
		if !slices.Contains(call, want) {
			t.Fatalf("apt install argv missing %q: %v", want, call)
		}
	}
}

func TestInstallPackagesQuietUsesSummaryRunner(t *testing.T) {
	origRun, origSummary := runPackageInstall, runPackageInstallSummary
	origType, origCode, origVersion := config.OSType, config.OSCode, config.OSVersion
	t.Cleanup(func() {
		runPackageInstall, runPackageInstallSummary = origRun, origSummary
		config.OSType, config.OSCode, config.OSVersion = origType, origCode, origVersion
	})
	runPackageInstall = func([]string) error {
		t.Fatal("quiet package install used streaming command runner")
		return nil
	}
	var call []string
	runPackageInstallSummary = func(args []string) error {
		call = append([]string(nil), args...)
		return nil
	}
	config.OSType, config.OSCode, config.OSVersion = config.DistroDEB, "u24", "24"
	if err := InstallPackagesWithOptions(0, []string{"tar"}, PackageOptions{Yes: true, NoTranslation: true, Quiet: true}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"apt-get", "install", "-y", "tar"} {
		if !slices.Contains(call, want) {
			t.Fatalf("quiet install argv missing %q: %v", want, call)
		}
	}
}

func TestVerifyLocalPackagesAvailableRejectsMissingAPTArchive(t *testing.T) {
	origQuery := runPackageQuery
	origType := config.OSType
	t.Cleanup(func() {
		runPackageQuery = origQuery
		config.OSType = origType
	})
	config.OSType = config.DistroDEB
	runPackageQuery = func(name string, args ...string) ([]byte, error) {
		if name != "apt-cache" || !slices.Contains(args, "madison") {
			t.Fatalf("APT package query = %s %v", name, args)
		}
		return []byte("ansible | 13.1.0 | file:/www/pigsty ./ Packages\n"), nil
	}
	err := verifyLocalPackagesAvailable("apt-get", []string{"ansible", "sow"}, PackageOptions{LocalOnly: true})
	if err == nil || !strings.Contains(err.Error(), "sow") {
		t.Fatalf("missing local package result = %v", err)
	}
}

func TestLocalInstallWithoutPackagesSkipsRefresh(t *testing.T) {
	t.Cleanup(withInstallPlanTestEnv(t, config.DistroDEB, "12", newInstallPlanCatalog(&ext.Extension{Name: "no_pkg", Pkg: "no_pkg", Lead: true})))
	oldRun, oldQuery := runPackageInstall, runPackageQuery
	t.Cleanup(func() { runPackageInstall, runPackageQuery = oldRun, oldQuery })
	runPackageInstall = func(argv []string) error {
		t.Fatalf("empty transaction invoked %q", argv)
		return nil
	}
	runPackageQuery = func(name string, args ...string) ([]byte, error) {
		t.Fatalf("empty transaction queried %s %q", name, args)
		return nil, nil
	}
	err := InstallPackagesWithOptions(17, []string{"no_pkg"}, PackageOptions{LocalOnly: true})
	if err == nil || err.Error() != "no package available for: no_pkg" {
		t.Fatalf("empty transaction error = %v", err)
	}
}

func TestInstallRejectsOptionLikePackageNames(t *testing.T) {
	for _, tc := range []struct{ distro, version string }{
		{config.DistroDEB, "12"}, {config.DistroEL, "9"},
	} {
		t.Run(tc.distro+tc.version, func(t *testing.T) {
			t.Cleanup(withInstallPlanTestEnv(t, tc.distro, tc.version, nil))
			oldRun, oldQuery := runPackageInstall, runPackageQuery
			t.Cleanup(func() { runPackageInstall, runPackageQuery = oldRun, oldQuery })
			runPackageInstall = func(argv []string) error {
				t.Fatalf("option-like operand invoked %q", argv)
				return nil
			}
			runPackageQuery = func(name string, args ...string) ([]byte, error) {
				t.Fatalf("option-like operand queried %s %q", name, args)
				return nil, nil
			}
			for _, names := range [][]string{{"--version"}, {"nginx", "-o=Acquire::http::Proxy=bad"}, {" --help"}} {
				err := InstallPackagesWithOptions(18, names, PackageOptions{NoTranslation: true, LocalOnly: true})
				if !errors.Is(err, ErrInvalidPackageName) {
					t.Fatalf("InstallPackagesWithOptions(%v) = %v, want ErrInvalidPackageName", names, err)
				}
			}
			if tc.distro == config.DistroDEB {
				for _, noTrans := range []bool{false, true} {
					err := InstallPackagesWithOptions(18, []string{"postgresql-18-"}, PackageOptions{NoTranslation: noTrans, LocalOnly: true})
					if !errors.Is(err, ErrInvalidPackageName) {
						t.Fatalf("DEB InstallPackagesWithOptions(postgresql-18-, raw=%v) = %v, want ErrInvalidPackageName", noTrans, err)
					}
				}
			}
		})
	}
}

func TestInstallRejectsRawOptionMappedByCustomCatalog(t *testing.T) {
	cat := &ext.ExtensionCatalog{
		Extensions: []*ext.Extension{
			{Name: "-alias", Pkg: "-alias", Lead: true, DebPkg: "safe-pkg"},
			{Name: "evil_alias", Pkg: "evil_alias", Lead: true, DebPkg: "--evil"},
			&ext.Extension{Name: "remove_alias", Pkg: "remove_alias", Lead: true, DebPkg: "postgresql-18-"},
		&ext.Extension{Name: "empty_sep", Pkg: "empty_sep", Lead: true, DebPkg: " , , "},
	},
		ExtNameMap: map[string]*ext.Extension{},
		ExtPkgMap:  map[string]*ext.Extension{},
	}
	for _, e := range cat.Extensions {
		cat.ExtNameMap[e.Name] = e
		cat.ExtPkgMap[e.Pkg] = e
	}
	t.Cleanup(withInstallPlanTestEnv(t, config.DistroDEB, "12", cat))
	for _, name := range []string{"-alias", "evil_alias", "remove_alias", "empty_sep", "   "} {
		if _, err := prepareInstall(18, []string{name}, PackageOptions{}); !errors.Is(err, ErrInvalidPackageName) {
			t.Fatalf("prepareInstall(%q) = %v, want ErrInvalidPackageName", name, err)
		}
		if _, err := BuildInstallPlan(18, []string{name}, ext.PackagePlanOptions{}); !errors.Is(err, ErrInvalidPackageName) {
			t.Fatalf("BuildInstallPlan(%q) = %v, want ErrInvalidPackageName", name, err)
		}
	}
}
