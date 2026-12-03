package ext

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"
)

// ============================================================================
// Test Helpers
// ============================================================================

// setupTestCatalog creates a minimal catalog for plan testing
func setupTestCatalog() func() {
	oldCatalog := Catalog
	oldPostgres := Postgres
	oldOSType := config.OSType

	config.OSType = config.DistroEL

	Catalog = &ExtensionCatalog{
		Extensions: []*Extension{
			{
				Name:     "postgis",
				Pkg:      "postgis",
				Lead:     true,
				EnDesc:   "PostGIS geometry and geography spatial types",
				NeedLoad: false,
				RpmPkg:   "postgis35_$v*",
				DebPkg:   "postgresql-$v-postgis-3",
				RpmPg:    []string{"17", "16", "15", "14"},
				DebPg:    []string{"17", "16", "15", "14"},
				Requires: []string{},
			},
			{
				Name:      "timescaledb",
				Pkg:       "timescaledb",
				Lead:      true,
				EnDesc:    "Enables scalable inserts and complex queries for time-series data",
				NeedLoad:  true,
				RpmPkg:    "timescaledb-2-postgresql-$v*",
				DebPkg:    "timescaledb-2-postgresql-$v",
				RpmPg:     []string{"17", "16", "15", "14"},
				DebPg:     []string{"17", "16", "15", "14"},
				Requires:  []string{},
				RequireBy: []string{},
			},
			{
				Name:      "postgis_topology",
				Pkg:       "postgis",
				Lead:      false,
				EnDesc:    "PostGIS topology spatial types and functions",
				NeedLoad:  false,
				RpmPkg:    "postgis35_$v*",
				DebPkg:    "postgresql-$v-postgis-3",
				RpmPg:     []string{"17", "16", "15", "14"},
				DebPg:     []string{"17", "16", "15", "14"},
				Requires:  []string{"postgis"},
				RequireBy: []string{},
			},
		},
		ExtNameMap: make(map[string]*Extension),
		ExtPkgMap:  make(map[string]*Extension),
		Dependency: make(map[string][]string),
	}

	for i, ext := range Catalog.Extensions {
		Catalog.ExtNameMap[ext.Name] = Catalog.Extensions[i]
		if ext.Pkg != "" && ext.Lead {
			Catalog.ExtPkgMap[ext.Pkg] = Catalog.Extensions[i]
		}
		for _, req := range ext.Requires {
			Catalog.Dependency[req] = append(Catalog.Dependency[req], ext.Name)
		}
	}

	return func() {
		Catalog = oldCatalog
		Postgres = oldPostgres
		config.OSType = oldOSType
	}
}

// ============================================================================
// BuildAddPlan Tests
// ============================================================================

func TestBuildAddPlan_Normal(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}

	// Check command
	if !strings.Contains(plan.Command, "pig ext add postgis") {
		t.Errorf("Plan.Command should contain 'pig ext add postgis', got %q", plan.Command)
	}

	// Check actions
	if len(plan.Actions) < 2 {
		t.Errorf("Expected at least 2 actions (resolve + execute), got %d", len(plan.Actions))
	}
	if len(plan.Actions) > 0 && !strings.Contains(plan.Actions[0].Description, "Resolve") {
		t.Errorf("First action should be resolve, got %q", plan.Actions[0].Description)
	}

	// Check affects
	if len(plan.Affects) == 0 {
		t.Error("Affects should not be empty for normal add")
	}
	foundPkg := false
	for _, a := range plan.Affects {
		if a.Type == "package" {
			foundPkg = true
			break
		}
	}
	if !foundPkg {
		t.Error("Affects should include package resource")
	}

	// Check expected
	if plan.Expected == "" {
		t.Error("Expected should not be empty")
	}
	if !strings.Contains(plan.Expected, "postgis") {
		t.Errorf("Expected should mention postgis, got %q", plan.Expected)
	}
}

func TestBuildAddPlan_VersionPinAndYesFlag(t *testing.T) {
	// Save and restore
	oldCatalog := Catalog
	oldPostgres := Postgres
	oldOSType := config.OSType
	defer func() {
		Catalog = oldCatalog
		Postgres = oldPostgres
		config.OSType = oldOSType
	}()

	config.OSType = config.DistroEL
	Postgres = nil

	ext := &Extension{
		Name:   "test_ext",
		Pkg:    "test_ext",
		Lead:   true,
		RpmPkg: "test_ext_$v",
		PgVer:  []string{"17"},
	}
	Catalog = &ExtensionCatalog{
		Extensions: []*Extension{ext},
		ExtNameMap: map[string]*Extension{"test_ext": ext},
		ExtPkgMap:  map[string]*Extension{"test_ext": ext},
		Dependency: map[string][]string{},
	}

	plan, err := BuildAddPlan(17, []string{"test_ext=1.2.3"}, PackagePlanOptions{Yes: true})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}
	if len(plan.Actions) < 2 {
		t.Fatalf("expected at least 2 actions, got %d", len(plan.Actions))
	}
	exec := plan.Actions[1].Description
	if !strings.Contains(exec, "test_ext_17-1.2.3") {
		t.Fatalf("expected version pin in execute action, got %q", exec)
	}
	if !strings.Contains(exec, "install -y") {
		t.Fatalf("expected -y in execute action when yes=true, got %q", exec)
	}

	plan2, err := BuildAddPlan(17, []string{"test_ext=1.2.3"}, PackagePlanOptions{})
	if err != nil || plan2 == nil || len(plan2.Actions) < 2 {
		t.Fatalf("expected non-nil plan with actions, err=%v", err)
	}
	exec2 := plan2.Actions[1].Description
	if strings.Contains(exec2, "install -y") {
		t.Fatalf("did not expect -y in execute action when yes=false, got %q", exec2)
	}
}

func TestBuildAddPlan_NeedLoad(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{"timescaledb"}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}

	// Check risks mention shared_preload_libraries
	foundLoadRisk := false
	for _, risk := range plan.Risks {
		if strings.Contains(risk, "shared_preload_libraries") {
			foundLoadRisk = true
			break
		}
	}
	if !foundLoadRisk {
		t.Error("Risks should mention shared_preload_libraries for NeedLoad extension")
	}

	// Check affects include service
	foundService := false
	for _, a := range plan.Affects {
		if a.Type == "service" {
			foundService = true
			break
		}
	}
	if !foundService {
		t.Error("Affects should include service resource for NeedLoad extension")
	}
}

func TestBuildAddPlan_MultipleExtensions(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{"postgis", "timescaledb"}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}

	// Check command
	if !strings.Contains(plan.Command, "postgis") || !strings.Contains(plan.Command, "timescaledb") {
		t.Errorf("Plan.Command should contain both extension names, got %q", plan.Command)
	}

	// Check affects has multiple packages
	pkgCount := 0
	for _, a := range plan.Affects {
		if a.Type == "package" {
			pkgCount++
		}
	}
	if pkgCount < 2 {
		t.Errorf("Expected at least 2 package resources, got %d", pkgCount)
	}
}

func TestPlanPackagesMatchPreparedOperation(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()

	tests := []struct {
		name           string
		names          []string
		op             pkgOp
		parseVersion   bool
		installed      bool
		wantPackages   []string
		wantOwner      string
		wantFailedCode int
		wantFailedErr  string
	}{
		{name: "add duplicate request", names: []string{"alpha", "alpha"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{"alpha_17"}},
		{name: "add aliases share package", names: []string{"agensgraph", "agens"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{"agensgraph-17"}, wantOwner: "agensgraph"},
		{name: "add version pin", names: []string{"alpha=1.2.3"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{"alpha_17-1.2.3"}},
		{name: "add not found", names: []string{"missing"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{}, wantFailedCode: output.CodeExtensionNotFound, wantFailedErr: "extension not found in catalog"},
		{name: "add no package", names: []string{"no_pkg"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{}, wantFailedCode: output.CodeExtensionNoPackage, wantFailedErr: "no package available for extension on PG 17"},
		{name: "add multiple", names: []string{"beta", "alpha"}, op: pkgOpInstall, parseVersion: true, wantPackages: []string{"beta_17", "beta_tools_17", "alpha_17"}},
		{name: "add already installed", names: []string{"alpha"}, op: pkgOpInstall, parseVersion: true, installed: true, wantPackages: []string{"alpha_17"}},
		{name: "rm duplicate request", names: []string{"alpha", "alpha"}, op: pkgOpRemove, wantPackages: []string{"alpha_17"}},
		{name: "rm aliases share package", names: []string{"agensgraph", "agens"}, op: pkgOpRemove, wantPackages: []string{"agensgraph-17"}, wantOwner: "agensgraph"},
		{name: "rm multiple", names: []string{"beta", "alpha"}, op: pkgOpRemove, wantPackages: []string{"beta_17", "beta_tools_17", "alpha_17"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			Postgres = nil
			defer func() { Postgres = nil }()
			if tt.installed {
				Postgres = &PostgresInstall{
					MajorVersion: 17,
					ExtensionMap: map[string]*ExtensionInstall{
						"alpha": {Extension: &Extension{Name: "alpha"}},
					},
				}
			}

			var plan *output.Plan
			var err error
			if tt.op == pkgOpInstall {
				plan, err = BuildAddPlan(17, tt.names, PackagePlanOptions{})
				if err != nil {
					t.Fatalf("BuildAddPlan failed: %v", err)
				}
			} else {
				plan, err = BuildRmPlan(17, tt.names, PackagePlanOptions{})
				if err != nil {
					t.Fatalf("BuildRmPlan failed: %v", err)
				}
			}
			prep, result := prepareExtensionPkgOp(preparePkgOpOptions{
				PgVersion:             17,
				Requested:             tt.names,
				ParseVersionSpec:      tt.parseVersion,
				MacUnsupportedMessage: "macOS unsupported",
			})
			if result != nil {
				t.Fatalf("prepareExtensionPkgOp() failed: %#v", result)
			}
			if !reflect.DeepEqual(prep.Packages, tt.wantPackages) {
				t.Fatalf("runtime packages = %v, want %v", prep.Packages, tt.wantPackages)
			}

			planPackages := packageResources(plan)
			if !reflect.DeepEqual(planPackages, tt.wantPackages) {
				t.Fatalf("plan packages = %v, want %v", planPackages, tt.wantPackages)
			}

			execute := executeAction(plan)
			if len(tt.wantPackages) == 0 {
				if execute != "" {
					t.Fatalf("plan has unexpected execute action %q", execute)
				}
			} else {
				verb := "install"
				if tt.op == pkgOpRemove {
					verb = "remove"
				}
				want := fmt.Sprintf("Execute: sudo %s %s %s", config.PackageManagerCmd(), verb, strings.Join(tt.wantPackages, " "))
				if execute != want {
					t.Fatalf("execute action = %q, want %q", execute, want)
				}
			}

			if tt.wantFailedCode != 0 {
				if len(prep.Failed) != 1 || prep.Failed[0].Name != tt.names[0] || prep.Failed[0].Code != tt.wantFailedCode || prep.Failed[0].Error != tt.wantFailedErr {
					t.Fatalf("prepared failures = %#v, want one code %d", prep.Failed, tt.wantFailedCode)
				}
			}
			if tt.wantOwner != "" && prep.PkgToExt[tt.wantPackages[0]] != tt.wantOwner {
				t.Fatalf("package owner = %q, want %q", prep.PkgToExt[tt.wantPackages[0]], tt.wantOwner)
			}
		})
	}
}

func TestBuildAddPlan_ExtensionNotFound(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{"nonexistent_ext"}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}

	// Should have risk about not found
	foundNotFoundRisk := false
	for _, risk := range plan.Risks {
		if strings.Contains(risk, "not found") {
			foundNotFoundRisk = true
			break
		}
	}
	if !foundNotFoundRisk {
		t.Error("Risks should mention 'not found' for missing extension")
	}
}

func TestBuildAddPlan_CatalogNil(t *testing.T) {
	oldCatalog := Catalog
	Catalog = nil
	defer func() { Catalog = oldCatalog }()

	plan, err := BuildAddPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed with nil Catalog: plan=%v err=%v", plan, err)
	}

	// Should indicate error
	if !strings.Contains(plan.Expected, "catalog not initialized") {
		t.Errorf("Expected should mention catalog error, got %q", plan.Expected)
	}
}

func TestBuildAddPlan_EmptyNames(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{}, PackagePlanOptions{})
	if err != nil || plan == nil {
		t.Fatalf("BuildAddPlan failed: plan=%v err=%v", plan, err)
	}
	if !strings.Contains(plan.Expected, "no extensions specified") {
		t.Fatalf("expected empty-name error in Expected, got %q", plan.Expected)
	}
	if len(plan.Actions) != 0 {
		t.Fatalf("expected no actions for empty names, got %d", len(plan.Actions))
	}
}

func TestExtensionOperationsRejectOptionLikeNamesBeforeCatalogLookup(t *testing.T) {
	original := Catalog
	Catalog = nil
	t.Cleanup(func() { Catalog = original })
	names := []string{"postgis", "--dry-run"}
	for _, run := range []func(int, []string, bool) *output.Result{AddExtensions, RmExtensions, UpgradeExtensions} {
		if result := run(18, names, true); result.Code != output.CodeExtensionInvalidArgs {
			t.Errorf("expected an operand error before catalog lookup, got %+v", result)
		}
	}
	for _, build := range []func(int, []string, PackagePlanOptions) (*output.Plan, error){BuildAddPlan, BuildRmPlan} {
		plan, err := build(18, names, PackagePlanOptions{})
		if !errors.Is(err, ErrInvalidPackageName) || plan == nil || len(plan.Actions) != 0 {
			t.Fatalf("expected a rejected plan with zero actions, got %+v, %v", plan, err)
		}
		if !strings.HasSuffix(plan.Command, " -- postgis --dry-run") {
			t.Errorf("rejected plan lost the operand boundary: %q", plan.Command)
		}
	}
}

// ============================================================================
// BuildRmPlan Tests
// ============================================================================

func TestBuildRmPlan_Normal(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if plan == nil {
		t.Fatal("BuildRmPlan returned nil")
	}

	// Check command
	if plan.Command != "pig ext rm -v 17 postgis" {
		t.Errorf("Plan.Command should preserve the resolved removal major, got %q", plan.Command)
	}

	// Check actions
	if len(plan.Actions) < 2 {
		t.Errorf("Expected at least 2 actions (resolve + execute), got %d", len(plan.Actions))
	}

	// Check affects
	if len(plan.Affects) == 0 {
		t.Error("Affects should not be empty for normal rm")
	}

	// Check expected
	if plan.Expected == "" {
		t.Error("Expected should not be empty")
	}

	// Check risks include general removal risks
	if len(plan.Risks) == 0 {
		t.Error("Risks should not be empty for removal")
	}
}

func TestBuildRmPlan_WithDependents(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if plan == nil {
		t.Fatal("BuildRmPlan returned nil")
	}

	// postgis_topology depends on postgis, so risks should warn
	foundDependentRisk := false
	for _, risk := range plan.Risks {
		if strings.Contains(risk, "Dependent") || strings.Contains(risk, "postgis_topology") {
			foundDependentRisk = true
			break
		}
	}
	if !foundDependentRisk {
		t.Error("Risks should mention dependent extensions (postgis_topology depends on postgis)")
	}
}

func TestBuildRmPlan_SharedPackagePreservesDependencyRisk(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{"postgis_topology", "postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if got := packageResources(plan); !reflect.DeepEqual(got, []string{"postgis35_17*"}) {
		t.Fatalf("plan packages = %v, want one shared package", got)
	}
	if !strings.Contains(plan.Expected, "postgis_topology, postgis") {
		t.Fatalf("plan expected text lost a resolved extension: %q", plan.Expected)
	}
	for _, risk := range plan.Risks {
		if strings.Contains(risk, "postgis_topology") && strings.Contains(risk, "postgis") {
			return
		}
	}
	t.Fatalf("shared-package plan lost dependency risk: %v", plan.Risks)
}

func TestBuildRmPlan_NotInstalled(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{"nonexistent_ext"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if plan == nil {
		t.Fatal("BuildRmPlan returned nil")
	}

	// Actions should be empty since nothing to remove
	if len(plan.Actions) != 0 {
		t.Errorf("Expected 0 actions for not-found extension, got %d", len(plan.Actions))
	}
}

func TestBuildRmPlan_CatalogNil(t *testing.T) {
	oldCatalog := Catalog
	Catalog = nil
	defer func() { Catalog = oldCatalog }()

	plan, err := BuildRmPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if plan == nil {
		t.Fatal("BuildRmPlan returned nil even with nil Catalog")
	}

	if !strings.Contains(plan.Expected, "catalog not initialized") {
		t.Errorf("Expected should mention catalog error, got %q", plan.Expected)
	}
}

func TestBuildRmPlan_EmptyNames(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	if plan == nil {
		t.Fatal("BuildRmPlan returned nil")
	}
	if !strings.Contains(plan.Expected, "no extensions specified") {
		t.Fatalf("expected empty-name error in Expected, got %q", plan.Expected)
	}
	if len(plan.Actions) != 0 {
		t.Fatalf("expected no actions for empty names, got %d", len(plan.Actions))
	}
}

// ============================================================================
// Plan Structure Completeness Tests
// ============================================================================

func TestPlanFieldsCompleteness_Add(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildAddPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildAddPlan failed: %v", err)
	}
	validateExtPlanFields(t, plan, "add")
}

func TestPlanFieldsCompleteness_Rm(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	plan, err := BuildRmPlan(17, []string{"postgis"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan failed: %v", err)
	}
	validateExtPlanFields(t, plan, "rm")
}

func validateExtPlanFields(t *testing.T, plan *output.Plan, planType string) {
	t.Helper()
	if plan == nil {
		t.Fatalf("%s plan: plan is nil", planType)
	}
	if plan.Command == "" {
		t.Errorf("%s plan: Command should not be empty", planType)
	}
	if len(plan.Actions) == 0 {
		t.Errorf("%s plan: Actions should not be empty for normal %s", planType, planType)
	}
	if len(plan.Affects) == 0 {
		t.Errorf("%s plan: Affects should not be empty for normal %s", planType, planType)
	}
	if plan.Expected == "" {
		t.Errorf("%s plan: Expected should not be empty", planType)
	}
	// Risks can be empty for some states
}

// ============================================================================
// buildPackageActions Tests
// ============================================================================

func TestBuildAddActions_WithResolved(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", packages: []string{"postgis35_17*"}},
	}
	actions := buildPackageActions(&PackageResolveResult{resolved: resolved, Packages: resolved[0].packages}, pkgOpInstall, false)
	if len(actions) != 2 {
		t.Errorf("Expected 2 actions, got %d", len(actions))
	}
	if len(actions) > 0 && !strings.Contains(actions[0].Description, "Resolve") {
		t.Errorf("First action should be resolve, got %q", actions[0].Description)
	}
}

func TestBuildAddActions_WithNotFound(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", packages: []string{"postgis35_17*"}},
	}
	notFound := []string{"nonexistent"}
	actions := buildPackageActions(&PackageResolveResult{resolved: resolved, Packages: resolved[0].packages, NotFound: notFound}, pkgOpInstall, false)
	// Should have resolve, execute, skip
	if len(actions) != 3 {
		t.Errorf("Expected 3 actions, got %d", len(actions))
	}
}

func TestBuildRmActions_WithResolved(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", packages: []string{"postgis35_17*"}},
	}
	actions := buildPackageActions(&PackageResolveResult{resolved: resolved, Packages: resolved[0].packages}, pkgOpRemove, false)
	if len(actions) != 2 {
		t.Errorf("Expected 2 actions, got %d", len(actions))
	}
}

// ============================================================================
// buildAddAffects / buildRmAffects Tests
// ============================================================================

func TestBuildAddAffects_Package(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", ext: &Extension{Name: "postgis", EnDesc: "PostGIS"}, packages: []string{"postgis35_17*"}},
	}
	affects := buildAddAffects(resolved, 17)
	if len(affects) == 0 {
		t.Error("Affects should not be empty")
	}
	if affects[0].Type != "package" {
		t.Errorf("First affect type should be 'package', got %q", affects[0].Type)
	}
}

func TestBuildAddAffects_NeedLoadService(t *testing.T) {
	resolved := []resolvedExt{
		{name: "timescaledb", ext: &Extension{Name: "timescaledb", NeedLoad: true}, packages: []string{"timescaledb-2-postgresql-17*"}},
	}
	affects := buildAddAffects(resolved, 17)
	foundService := false
	for _, a := range affects {
		if a.Type == "service" {
			foundService = true
			if !strings.Contains(a.Impact, "restart") {
				t.Errorf("Service impact should mention restart, got %q", a.Impact)
			}
			break
		}
	}
	if !foundService {
		t.Error("Affects should include service for NeedLoad extension")
	}
}

func TestBuildRmAffects(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", ext: &Extension{Name: "postgis", EnDesc: "PostGIS"}, packages: []string{"postgis35_17*"}},
	}
	affects := buildRmAffects(resolved)
	if len(affects) == 0 {
		t.Error("Affects should not be empty")
	}
	if affects[0].Impact != "remove" {
		t.Errorf("Impact should be 'remove', got %q", affects[0].Impact)
	}
}

// ============================================================================
// buildAddRisks / buildRmRisks Tests
// ============================================================================

func TestBuildAddRisks_NeedLoad(t *testing.T) {
	resolved := []resolvedExt{
		{name: "timescaledb", ext: &Extension{Name: "timescaledb", NeedLoad: true}},
	}
	risks := buildAddRisks(resolved, nil, nil)
	foundLoadRisk := false
	for _, risk := range risks {
		if strings.Contains(risk, "shared_preload_libraries") {
			foundLoadRisk = true
			break
		}
	}
	if !foundLoadRisk {
		t.Error("Risks should mention shared_preload_libraries for NeedLoad extension")
	}
}

func TestBuildRmRisks_WithDependents(t *testing.T) {
	cleanup := setupTestCatalog()
	defer cleanup()

	// postgis has postgis_topology depending on it (set up in catalog.Dependency)
	postgisExt := Catalog.ExtNameMap["postgis"]
	resolved := []resolvedExt{
		{name: "postgis", ext: postgisExt, packages: []string{"postgis35_17*"}},
	}
	risks := buildRmRisks(resolved, nil, nil)
	foundDependentRisk := false
	for _, risk := range risks {
		if strings.Contains(risk, "Dependent") || strings.Contains(risk, "postgis_topology") {
			foundDependentRisk = true
			break
		}
	}
	if !foundDependentRisk {
		t.Error("Risks should mention dependent extensions")
	}
}

func TestBuildRmRisks_GeneralRisks(t *testing.T) {
	resolved := []resolvedExt{
		{name: "postgis", ext: &Extension{Name: "postgis"}, packages: []string{"postgis35_17*"}},
	}
	risks := buildRmRisks(resolved, nil, nil)
	foundDBObjectRisk := false
	foundAppRisk := false
	for _, risk := range risks {
		if strings.Contains(risk, "Database objects") {
			foundDBObjectRisk = true
		}
		if strings.Contains(risk, "Applications") {
			foundAppRisk = true
		}
	}
	if !foundDBObjectRisk {
		t.Error("Risks should warn about database objects")
	}
	if !foundAppRisk {
		t.Error("Risks should warn about applications")
	}
}

// ============================================================================
// Command String Tests
// ============================================================================

func TestBuildAddCommand(t *testing.T) {
	cmd := (PackagePlanOptions{}).Command("pig ext add", []string{"postgis", "timescaledb"})
	if cmd != "pig ext add postgis timescaledb" {
		t.Errorf("Expected 'pig ext add postgis timescaledb', got %q", cmd)
	}
}

func TestBuildRmCommand(t *testing.T) {
	cmd := (PackagePlanOptions{}).Command("pig ext rm", []string{"postgis"})
	if cmd != "pig ext rm postgis" {
		t.Errorf("Expected 'pig ext rm postgis', got %q", cmd)
	}
}

func setupPlanParityCatalog() func() {
	oldCatalog := Catalog
	oldPostgres := Postgres
	oldOSType := config.OSType
	oldOSVersion := config.OSVersion
	oldOSCode := config.OSCode
	oldOSArch := config.OSArch

	config.OSType = config.DistroEL
	config.OSVersion = "9"
	config.OSCode = "el9"
	config.OSArch = "amd64"
	Postgres = nil

	alpha := &Extension{Name: "alpha", Pkg: "alpha_pkg", Lead: true, RpmPkg: "alpha_$v"}
	beta := &Extension{Name: "beta", Pkg: "beta_pkg", Lead: true, RpmPkg: "beta_$v beta_tools_$v"}
	noPkg := &Extension{Name: "no_pkg", Pkg: "no_pkg", Lead: true}
	Catalog = &ExtensionCatalog{
		Extensions: []*Extension{alpha, beta, noPkg},
		ExtNameMap: map[string]*Extension{
			alpha.Name: alpha,
			beta.Name:  beta,
			noPkg.Name: noPkg,
		},
		ExtPkgMap: map[string]*Extension{
			alpha.Pkg: alpha,
			beta.Pkg:  beta,
			noPkg.Pkg: noPkg,
		},
		Dependency: map[string][]string{},
	}

	return func() {
		Catalog = oldCatalog
		Postgres = oldPostgres
		config.OSType = oldOSType
		config.OSVersion = oldOSVersion
		config.OSCode = oldOSCode
		config.OSArch = oldOSArch
	}
}

func packageResources(plan *output.Plan) []string {
	packages := make([]string, 0)
	for _, resource := range plan.Affects {
		if resource.Type == "package" {
			packages = append(packages, resource.Name)
		}
	}
	return packages
}

func executeAction(plan *output.Plan) string {
	for _, action := range plan.Actions {
		if strings.HasPrefix(action.Description, "Execute: ") {
			return action.Description
		}
	}
	return ""
}

func TestPackagePlansPreserveTargetAndOperands(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()
	opts := PackagePlanOptions{Target: MajorProbeOptions{PGConfig: "dir with space/pg_config"}, Yes: true}
	names := []string{"alpha", "fixture-ext", "two words"}
	add, err := BuildAddPlan(17, names, opts)
	if want := "pig ext add -p 'dir with space/pg_config' -y alpha fixture-ext 'two words'"; err != nil || add.Command != want {
		t.Errorf("add command = %q, %v, want %q", add.Command, err, want)
	}
	rm, err := BuildRmPlan(17, names, opts)
	if want := "pig ext rm -v 17 -y alpha fixture-ext 'two words'"; err != nil || rm.Command != want {
		t.Errorf("remove command = %q, %v, want %q", rm.Command, err, want)
	}
	rm, err = BuildRmPlan(18, []string{"openhalo"}, PackagePlanOptions{})
	if err != nil || rm.Command != "pig ext rm -v 19 openhalo" {
		t.Fatalf("fixed kernel replay = %+v, %v", rm, err)
	}
	rm, err = BuildRmPlan(18, []string{"openhalo", "alpha"}, PackagePlanOptions{})
	if err != nil || rm.Command != "pig ext rm -v 18 openhalo alpha" || !strings.Contains(strings.Join(rm.Risks, " "), "separately") {
		t.Fatalf("mixed kernel replay = %+v, %v", rm, err)
	}
}

func TestAddPlanPreloadServicesFollowPackageMajors(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()
	Catalog.ExtNameMap["alpha"].NeedLoad = true
	Catalog.ExtNameMap["aux_mysql"] = &Extension{Name: "aux_mysql", NeedLoad: true}
	plan, err := BuildAddPlan(18, []string{"alpha", "aux_mysql"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildAddPlan failed: %v", err)
	}
	var services []string
	for _, resource := range plan.Affects {
		if resource.Type == "service" {
			services = append(services, resource.Name)
		}
	}
	if !reflect.DeepEqual(services, []string{"postgresql-18", "postgresql-19"}) {
		t.Fatalf("preload services = %v", services)
	}
}

func TestBuildRmPlanOpenHaloReplayPinning(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()
	only19 := &Extension{
		Name:   "only19",
		Pkg:    "only19",
		Lead:   true,
		RpmPkg: "only19_$v",
		RpmPg:  []string{"19"},
		DebPkg: "postgresql-$v-only19",
		DebPg:  []string{"19"},
	}
	Catalog.Extensions = append(Catalog.Extensions, only19)
	Catalog.ExtNameMap[only19.Name] = only19
	Catalog.ExtPkgMap[only19.Pkg] = only19

	for _, tc := range []struct {
		name         string
		args         []string
		wantCommand  string
		wantSeparate bool
	}{
		{"openhalo_and_pg19_server", []string{"openhalo-19", "pg19-server"}, "pig ext rm -v 19 openhalo-19 pg19-server", false},
		{"openhalo_and_pg18_server", []string{"openhalo-19", "pg18-server"}, "pig ext rm -v 19 openhalo-19 pg18-server", false},
		{"openhalo_and_missing", []string{"openhalo-19", "missing_ext"}, "pig ext rm -v 19 openhalo-19 missing_ext", false},
		{"openhalo_and_pg18_ext", []string{"openhalo-19", "alpha"}, "pig ext rm -v 18 openhalo-19 alpha", true},
		{"openhalo_and_pg19_only_ext", []string{"openhalo-19", "only19"}, "pig ext rm -v 18 openhalo-19 only19", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rm, err := BuildRmPlan(18, tc.args, PackagePlanOptions{})
			if err != nil {
				t.Fatalf("BuildRmPlan(%v) error = %v", tc.args, err)
			}
			if rm.Command != tc.wantCommand {
				t.Fatalf("Command = %q, want %q", rm.Command, tc.wantCommand)
			}
			gotSeparate := strings.Contains(strings.Join(rm.Risks, " "), "separately")
			if gotSeparate != tc.wantSeparate {
				t.Fatalf("separately risk = %v (risks=%v), want %v", gotSeparate, rm.Risks, tc.wantSeparate)
			}
		})
	}
}

func TestBuildRmPlanDebianOpenHaloProtectedHintStaysAligned(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()
	config.OSType, config.OSCode = config.DistroDEB, "d12"

	rm, err := BuildRmPlan(18, []string{"openhalo", "pgsql-contrib"}, PackagePlanOptions{})
	if err == nil {
		t.Fatal("expected protected package error for openhalo + pgsql-contrib on Debian")
	}
	if rm.Command != "pig ext rm -v 18 openhalo pgsql-contrib" {
		t.Fatalf("Command = %q, want -v 18 aligned with pg18-server diagnostic", rm.Command)
	}
	if !strings.Contains(rm.Expected, "pg18-server") {
		t.Fatalf("Expected = %q, want pg18-server hint", rm.Expected)
	}
	if !strings.Contains(strings.Join(rm.Risks, " "), "separately") {
		t.Fatalf("expected cross-major risk warning, got %v", rm.Risks)
	}
}

func TestRemovalRejectsVersionSpecAndSeparatesNoPackageRisks(t *testing.T) {
	cleanup := setupPlanParityCatalog()
	defer cleanup()
	noPkg := &Extension{Name: "nopkg_ext", Pkg: "nopkg_ext", Lead: true}
	Catalog.Extensions = append(Catalog.Extensions, noPkg)
	Catalog.ExtNameMap[noPkg.Name] = noPkg
	Catalog.ExtPkgMap[noPkg.Pkg] = noPkg

	if _, err := BuildRmPlan(18, []string{"openhalo-19=1.0", "alpha"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should reject =version specifier")
	}
	if res := RmExtensions(18, []string{"openhalo-19=1.0", "alpha"}, true); res.Success || res.Code != 100101 {
		t.Fatalf("RmExtensions(=version) = %+v, want invalid args failure", res)
	}

	rm, err := BuildRmPlan(18, []string{"alpha", "nopkg_ext", "missing_ext"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan error = %v", err)
	}
	joinedRisks := strings.Join(rm.Risks, "\n")
	if !strings.Contains(joinedRisks, "Extensions not found in catalog: missing_ext") {
		t.Fatalf("missing not-found risk: %v", rm.Risks)
	}
	if !strings.Contains(joinedRisks, "No package available for extensions: nopkg_ext") {
		t.Fatalf("missing no-package risk: %v", rm.Risks)
	}
	if strings.Contains(joinedRisks, "Extensions not found in catalog: nopkg_ext") {
		t.Fatalf("no-package extension misreported as not found: %v", rm.Risks)
	}

	// Zero-package removal plan must still distinguish NoPackage from NotFound.
	onlyNoPkg, err := BuildRmPlan(18, []string{"nopkg_ext"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan(nopkg_ext) error = %v", err)
	}
	if !strings.Contains(strings.Join(onlyNoPkg.Risks, "\n"), "No package available for extensions: nopkg_ext") {
		t.Fatalf("zero-package rm plan dropped NoPackage risk: %v", onlyNoPkg.Risks)
	}
	onlyMissing, err := BuildRmPlan(18, []string{"missing_ext"}, PackagePlanOptions{})
	if err != nil {
		t.Fatalf("BuildRmPlan(missing_ext) error = %v", err)
	}
	if !strings.Contains(strings.Join(onlyMissing.Risks, "\n"), "Extensions not found in catalog: missing_ext") {
		t.Fatalf("zero-package rm plan dropped NotFound risk: %v", onlyMissing.Risks)
	}

	// =version must be rejected even when Catalog is nil.
	oldCat := Catalog
	Catalog = nil
	t.Cleanup(func() { Catalog = oldCat })
	if _, err := BuildRmPlan(18, []string{"alpha=1.0"}, PackagePlanOptions{}); err == nil {
		t.Fatal("BuildRmPlan should reject =version even with nil Catalog")
	}
}
