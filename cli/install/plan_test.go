package install

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

func withInstallPlanTestEnv(t *testing.T, osType, osVersion string, catalog *ext.ExtensionCatalog) func() {
	t.Helper()

	oldOSType := config.OSType
	oldOSVersion := config.OSVersion
	oldCatalog := ext.Catalog

	config.OSType = osType
	config.OSVersion = osVersion
	ext.Catalog = catalog

	return func() {
		config.OSType = oldOSType
		config.OSVersion = oldOSVersion
		ext.Catalog = oldCatalog
	}
}

func newInstallPlanCatalog(e *ext.Extension) *ext.ExtensionCatalog {
	return &ext.ExtensionCatalog{
		Extensions: []*ext.Extension{e},
		ExtNameMap: map[string]*ext.Extension{
			e.Name: e,
		},
		ExtPkgMap: map[string]*ext.Extension{
			e.Pkg: e,
		},
		Dependency: map[string][]string{},
	}
}

func containsInstallAction(actions []output.Action, expected string) bool {
	for _, action := range actions {
		if strings.Contains(action.Description, expected) {
			return true
		}
	}
	return false
}

func containsInstallResource(affects []output.Resource, name string) bool {
	for _, a := range affects {
		if a.Name == name {
			return true
		}
	}
	return false
}

func containsInstallRisk(risks []string, expected string) bool {
	for _, risk := range risks {
		if strings.Contains(strings.ToLower(risk), strings.ToLower(expected)) {
			return true
		}
	}
	return false
}

func TestBuildInstallPlanEmptyNames(t *testing.T) {
	plan, _ := BuildInstallPlan(17, nil, ext.PackagePlanOptions{})
	if plan == nil {
		t.Fatal("BuildInstallPlan returned nil")
	}
	if !strings.Contains(plan.Expected, "no package names provided") {
		t.Fatalf("unexpected Expected: %q", plan.Expected)
	}
	if len(plan.Actions) != 0 {
		t.Fatalf("expected no actions, got %d", len(plan.Actions))
	}
}

func TestBuildInstallPlanResolveAndExecute(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroDEB, "12", newInstallPlanCatalog(&ext.Extension{
		Name:   "postgis",
		Pkg:    "postgis",
		Lead:   true,
		DebPkg: "postgresql-$v-postgis-3",
	}))
	defer cleanup()

	plan, err := BuildInstallPlan(17, []string{"postgis", "nginx"}, ext.PackagePlanOptions{Yes: true})
	if err != nil || plan == nil {
		t.Fatalf("BuildInstallPlan returned plan=%v err=%v", plan, err)
	}
	if !strings.Contains(plan.Command, "pig install -y postgis nginx") {
		t.Fatalf("unexpected command: %q", plan.Command)
	}
	if len(plan.Actions) < 2 {
		t.Fatalf("expected at least 2 actions, got %d", len(plan.Actions))
	}
	if !containsInstallAction(plan.Actions, "Resolve package names") {
		t.Fatalf("missing resolve action: %#v", plan.Actions)
	}
	if !containsInstallAction(plan.Actions, "sudo apt-get -o Acquire::Retries=3 install -y") {
		t.Fatalf("missing execute action: %#v", plan.Actions)
	}
	if !containsInstallResource(plan.Affects, "postgresql-17-postgis-3") {
		t.Fatalf("missing translated package in affects: %#v", plan.Affects)
	}
	if !containsInstallResource(plan.Affects, "nginx") {
		t.Fatalf("missing raw package in affects: %#v", plan.Affects)
	}
	if !strings.Contains(plan.Expected, "Packages installed:") {
		t.Fatalf("unexpected Expected: %q", plan.Expected)
	}
}

func TestBuildInstallPlanUsesDNFForEL(t *testing.T) {
	for _, version := range []string{"8", "9", "10"} {
		t.Run("el"+version, func(t *testing.T) {
			cleanup := withInstallPlanTestEnv(t, config.DistroEL, version, newInstallPlanCatalog(&ext.Extension{
				Name:   "postgis",
				Pkg:    "postgis",
				Lead:   true,
				RpmPkg: "postgis_$v",
			}))
			defer cleanup()

			plan, err := BuildInstallPlan(17, []string{"postgis"}, ext.PackagePlanOptions{Yes: true})
			if err != nil || !containsInstallAction(plan.Actions, "sudo dnf install -y postgis_17") {
				t.Fatalf("EL%s plan does not use dnf: %#v err=%v", version, plan.Actions, err)
			}
		})
	}
}

func TestBuildInstallPlanNoTranslationRisk(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroDEB, "12", newInstallPlanCatalog(&ext.Extension{
		Name:   "postgis",
		Pkg:    "postgis",
		Lead:   true,
		DebPkg: "postgresql-$v-postgis-3",
	}))
	defer cleanup()

	plan, err := BuildInstallPlan(17, []string{"nginx"}, ext.PackagePlanOptions{NoTranslation: true})
	if err != nil || plan == nil {
		t.Fatalf("BuildInstallPlan returned plan=%v err=%v", plan, err)
	}
	if !strings.Contains(plan.Command, "pig install -n nginx") {
		t.Fatalf("unexpected command: %q", plan.Command)
	}
	if !containsInstallRisk(plan.Risks, "translation is disabled") {
		t.Fatalf("expected no-translation risk, got: %v", plan.Risks)
	}
}

func TestBuildInstallPlanQuotesReplayCommand(t *testing.T) {
	got := (ext.PackagePlanOptions{Yes: true, NoTranslation: true}).Command("pig install", []string{"ordinary", "name with spaces", "quote'value"})
	want := "pig install -y -n ordinary 'name with spaces' 'quote'\\''value'"
	if got != want {
		t.Fatalf("quoted install command = %q, want %q", got, want)
	}
}

func TestBuildInstallPlanNoPackageAvailable(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroDEB, "12", newInstallPlanCatalog(&ext.Extension{
		Name: "no_pkg",
		Pkg:  "no_pkg",
		Lead: true,
	}))
	defer cleanup()

	plan, err := BuildInstallPlan(17, []string{"no_pkg"}, ext.PackagePlanOptions{})
	if output.StatusCodeOf(err, 0) != output.CodeExtensionNoPackage || len(plan.Actions)+len(plan.Affects) != 0 || !containsInstallRisk(plan.Risks, "no_pkg") {
		t.Fatalf("unavailable package: plan=%+v err=%v", plan, err)
	}
}

func TestInstallRejectsUnavailableTargetsBeforeNativeCommands(t *testing.T) {
	for _, tc := range []struct{ distro, version, code string }{{config.DistroEL, "8", "el8"}, {config.DistroDEB, "11", "d11"}} {
		t.Run(tc.code, func(t *testing.T) {
			t.Cleanup(withInstallPlanTestEnv(t, tc.distro, tc.version, &ext.ExtensionCatalog{}))
			oldCode, oldRun := config.OSCode, runPackageInstall
			t.Cleanup(func() { config.OSCode, runPackageInstall = oldCode, oldRun })
			config.OSCode = tc.code
			var calls [][]string
			runPackageInstall = func(args []string) error { calls = append(calls, args); return nil }
			for _, names := range [][]string{{"pg19-server"}, {"htop", "pg19-server", "pg19-gis"}} {
				plan, err := BuildInstallPlan(19, names, ext.PackagePlanOptions{})
				runErr := InstallPackagesWithOptions(19, names, PackageOptions{LocalOnly: true})
				if output.StatusCodeOf(err, 0) != output.CodeExtensionNoPackage || runErr == nil || err.Error() != runErr.Error() || !strings.Contains(err.Error(), "pg19-server") || len(plan.Actions)+len(calls) != 0 {
					t.Fatalf("names=%v plan=%+v err=%v runErr=%v calls=%v", names, plan, err, runErr, calls)
				}
			}
			if err := InstallPackages(19, []string{"pg18-server", "htop"}, true, false); err != nil || len(calls) != 1 || !slices.Contains(calls[0], "htop") {
				t.Fatalf("supported PG 18 alias: %v, calls=%v", err, calls)
			}
		})
	}
}

func TestBuildInstallPlanUnsupportedOS(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroMAC, "14", nil)
	defer cleanup()

	plan, _ := BuildInstallPlan(17, []string{"nginx"}, ext.PackagePlanOptions{})
	if plan == nil {
		t.Fatal("BuildInstallPlan returned nil")
	}
	if !strings.Contains(plan.Expected, "macOS brew installation is not supported yet") {
		t.Fatalf("unexpected Expected: %q", plan.Expected)
	}
	if len(plan.Actions) != 0 {
		t.Fatalf("expected no actions on unsupported platform, got %d", len(plan.Actions))
	}
}

func TestInstallPlanUsesExecutedArguments(t *testing.T) {
	for _, tc := range []struct{ distro, version string }{
		{config.DistroDEB, "12"}, {config.DistroEL, "7"}, {config.DistroEL, "9"},
	} {
		t.Run(tc.distro+tc.version, func(t *testing.T) {
			t.Cleanup(withInstallPlanTestEnv(t, tc.distro, tc.version, nil))
			previous := runPackageInstall
			t.Cleanup(func() { runPackageInstall = previous })
			var executed []string
			runPackageInstall = func(args []string) error {
				executed = append([]string(nil), args...)
				return nil
			}
			names := []string{"widget=2.1"}
			plan, err := BuildInstallPlan(17, names, ext.PackagePlanOptions{Yes: true, NoTranslation: true})
			if err != nil {
				t.Fatal(err)
			}
			if executed != nil {
				t.Fatal("plan ran package manager")
			}
			if err := InstallPackages(17, names, true, true); err != nil {
				t.Fatal(err)
			}
			want := "Execute: sudo " + utils.ShellQuoteArgs(executed)
			if len(plan.Actions) < 2 || plan.Actions[1].Description != want {
				t.Fatalf("plan actions = %#v, want %q", plan.Actions, want)
			}
		})
	}
}

func TestBuildInstallPlanRejectsOptionLikePackageNames(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroDEB, "12", nil)
	defer cleanup()

	plan, err := BuildInstallPlan(18, []string{"--version"}, ext.PackagePlanOptions{NoTranslation: true})
	if err == nil {
		t.Fatal("expected error for option-like package name")
	}
	if len(plan.Actions) != 0 {
		t.Fatalf("option-like package should have no execute actions: %#v", plan.Actions)
	}
	if !strings.Contains(plan.Expected, "invalid package name") || !containsInstallRisk(plan.Risks, "must not start with '-'") {
		t.Fatalf("unexpected error plan: expected=%q risks=%v", plan.Expected, plan.Risks)
	}
}

func TestBuildInstallPlanKeepsRawOperandBoundaries(t *testing.T) {
	cleanup := withInstallPlanTestEnv(t, config.DistroDEB, "12", nil)
	defer cleanup()

	plan, err := BuildInstallPlan(18, []string{"two words", "foo$v"}, ext.PackagePlanOptions{NoTranslation: true})
	if err != nil {
		t.Fatal(err)
	}
	want := "Execute: sudo apt-get -o Acquire::Retries=3 install 'two words' 'foo$v'"
	if len(plan.Actions) < 2 || plan.Actions[1].Description != want {
		t.Fatalf("plan actions = %#v, want %q", plan.Actions, want)
	}
}

func TestInstallDebianVersionPrefixAndRemovalModifier(t *testing.T) {
	catalog := newInstallPlanCatalog(&ext.Extension{Name: "translated", Pkg: "translated", Lead: true, DebPkg: "native-$v"})
	catalog.ExtNameMap["raw-"] = catalog.ExtNameMap["translated"]
	catalog.ExtNameMap["bad"] = &ext.Extension{Name: "bad", DebPkg: "postgresql-18-"}
	t.Cleanup(withInstallPlanTestEnv(t, config.DistroDEB, "12", catalog))
	previous := runPackageInstall
	t.Cleanup(func() { runPackageInstall = previous })
	var executed []string
	runPackageInstall = func(args []string) error {
		executed = slices.Clone(args)
		return nil
	}
	for _, tc := range []struct {
		input, native string
		raw           bool
	}{
		{"bash=5.2.15-", "bash=5.2.15-*", true},
		{"translated=3.5-", "native-18=3.5-*", false},
		{"postgresql-18-", "", true},
		{"raw-", "", false},
		{"bad", "", false},
		{"pkg=foo=bar-", "", true},
	} {
		t.Run(tc.input, func(t *testing.T) {
			executed = nil
			names := []string{tc.input}
			plan, planErr := BuildInstallPlan(18, names, ext.PackagePlanOptions{NoTranslation: tc.raw})
			if executed != nil {
				t.Fatal("plan invoked the package manager")
			}
			execErr := InstallPackages(18, names, false, tc.raw)
			if tc.native == "" {
				if !errors.Is(planErr, ErrInvalidPackageName) || !errors.Is(execErr, ErrInvalidPackageName) || len(plan.Actions) != 0 || executed != nil {
					t.Fatalf("invalid package: plan=%+v, errors=(%v, %v), argv=%q", plan, planErr, execErr, executed)
				}
				return
			}
			want := []string{"apt-get", "-o", "Acquire::Retries=3", "install", tc.native}
			if planErr != nil || execErr != nil || !slices.Equal(executed, want) || !containsInstallAction(plan.Actions, "sudo "+utils.ShellQuoteArgs(want)) {
				t.Fatalf("version pin: plan=%+v, errors=(%v, %v), argv=%q", plan, planErr, execErr, executed)
			}
		})
	}
}

func TestInstallPlanUsesPlatformMajorAndRejectsUnavailableExtension(t *testing.T) {
	oldCode := config.OSCode
	t.Cleanup(func() { config.OSCode = oldCode })
	t.Cleanup(withInstallPlanTestEnv(t, config.DistroDEB, "13", newInstallPlanCatalog(&ext.Extension{
		Name: "age", Pkg: "age", Lead: true, DebPkg: "postgresql-$v-age", DebPg: []string{"18"},
	})))
	config.OSCode = "d13"
	for _, tc := range []struct {
		major int
		names []string
		want  string
	}{
		{0, []string{"pgsql-main"}, "postgresql-19-repack"},
		{19, []string{"pg18-main"}, "postgresql-18-repack"},
		{18, []string{"pgsql-main", "age"}, "postgresql-18-age"},
	} {
		plan, err := BuildInstallPlan(tc.major, tc.names, ext.PackagePlanOptions{})
		if err != nil || !containsInstallResource(plan.Affects, tc.want) || !containsInstallAction(plan.Actions, tc.want) {
			t.Fatalf("missing %s in plan: %v", tc.want, err)
		}
	}
	plan, err := BuildInstallPlan(0, []string{"pgsql-main", "age"}, ext.PackagePlanOptions{})
	if output.StatusCodeOf(err, 0) != output.CodeExtensionNoPackage || len(plan.Actions) != 0 || len(plan.Affects) != 0 {
		t.Fatalf("PG 19 AGE must fail before package-manager execution: %v", err)
	}
}
