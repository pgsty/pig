/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Plan building for ext add/rm commands.
*/
package ext

import (
	"fmt"
	"pig/internal/output"
	"pig/internal/utils"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// PackagePlanOptions captures the user's selectors separately from the resolved
// major used to translate names. Only pig install accepts NoTranslation.
type PackagePlanOptions struct {
	Target        MajorProbeOptions
	Yes           bool
	NoTranslation bool
}

// Command renders a package command with its original operand boundaries.
func (o PackagePlanOptions) Command(prefix string, names []string) string {
	args := strings.Fields(prefix)
	if o.Target.Version != 0 {
		args = append(args, "-v", strconv.Itoa(o.Target.Version))
	}
	if o.Target.PGConfig != "" {
		args = append(args, "-p", o.Target.PGConfig)
	}
	if o.Yes {
		args = append(args, "-y")
	}
	if o.NoTranslation {
		args = append(args, "-n")
	}
	for _, name := range names {
		if strings.HasPrefix(name, "-") {
			args = append(args, "--")
			break
		}
	}
	return utils.ShellQuoteArgs(append(args, names...))
}

func invalidPackagePlan(command string, err error) *output.Plan {
	return &output.Plan{
		Command:  command,
		Actions:  []output.Action{},
		Affects:  []output.Resource{},
		Expected: "error: " + err.Error(),
		Risks:    []string{err.Error()},
	}
}

// ============================================================================
// BuildAddPlan
// ============================================================================

// BuildAddPlan constructs a structured execution plan for ext add and returns
// an error if resolved packages violate package-manager operand boundaries.
func BuildAddPlan(pgVer int, names []string, opts PackagePlanOptions) (*output.Plan, error) {
	command := opts.Command("pig ext add", names)
	if err := ValidatePackageNames(names); err != nil {
		return invalidPackagePlan(command, err), err
	}
	if ActiveCatalog() == nil {
		return &output.Plan{
			Command:  command,
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: "error: extension catalog not initialized",
			Risks:    []string{"Extension catalog not loaded, cannot resolve packages"},
		}, nil
	}
	if len(names) == 0 {
		return &output.Plan{
			Command:  command,
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: "error: no extensions specified",
			Risks:    []string{"No extension names were provided"},
		}, nil
	}

	pgVer = packageMajor(pgVer, names)

	resolution := ResolveExtensionPackages(pgVer, names, true)
	if err := validateResolvedOperationPackages(pkgOpInstall, resolution); err != nil {
		return invalidPackagePlan(command, err), err
	}
	resolved := resolution.resolved
	actions := buildPackageActions(resolution, pkgOpInstall, opts.Yes)
	affects := buildAddAffects(resolved, pgVer)
	expected := buildAddExpected(resolved)
	risks := buildAddRisks(resolved, resolution.NotFound, resolution.NoPackage)

	return &output.Plan{
		Command:  command,
		Actions:  actions,
		Affects:  affects,
		Expected: expected,
		Risks:    risks,
	}, nil
}

func buildPackageActions(resolution *PackageResolveResult, operation pkgOp, yes bool) []output.Action {
	resolved := resolution.resolved
	actions := []output.Action{}
	step := 1

	if len(resolved) > 0 && len(resolution.Packages) > 0 {
		// Step: resolve extension names
		var resolveDetails []string
		for _, r := range resolved {
			if len(r.packages) == 0 {
				continue
			}
			pkgStr := strings.Join(r.packages, " ")
			resolveDetails = append(resolveDetails, fmt.Sprintf("%s -> %s", r.name, pkgStr))
		}
		actions = append(actions, output.Action{
			Step:        step,
			Description: fmt.Sprintf("Resolve extension names: %s", strings.Join(resolveDetails, ", ")),
		})
		step++

		// Step: execute package manager
		command := buildPackageManagerCommand(operation, yes, resolution.Packages)
		actions = append(actions, output.Action{
			Step:        step,
			Description: "Execute: sudo " + utils.ShellQuoteArgs(command),
		})
		step++
	}

	if len(resolution.NotFound) > 0 {
		actions = append(actions, output.Action{
			Step:        step,
			Description: fmt.Sprintf("Skip (not found): %s", strings.Join(resolution.NotFound, ", ")),
		})
		step++
	}
	if len(resolution.NoPackage) > 0 {
		actions = append(actions, output.Action{
			Step:        step,
			Description: fmt.Sprintf("Skip (no package available): %s", strings.Join(resolution.NoPackage, ", ")),
		})
	}

	return actions
}

func buildAddAffects(resolved []resolvedExt, pgVer int) []output.Resource {
	affects := []output.Resource{}

	for _, r := range resolved {
		for _, pkg := range r.packages {
			detail := ""
			if r.ext != nil {
				detail = r.ext.EnDesc
			}
			affects = append(affects, output.Resource{
				Type:   "package",
				Name:   pkg,
				Impact: "install",
				Detail: detail,
			})
		}
	}

	seenService := make(map[int]bool)
	for _, r := range resolved {
		if r.ext == nil || !r.ext.NeedLoad {
			continue
		}
		major := pgVer
		if kernel, _ := OpenHaloTarget(r.ext.Name); kernel != "" {
			major = openHaloMajor
		}
		if seenService[major] {
			continue
		}
		seenService[major] = true
		affects = append(affects, output.Resource{
			Type:   "service",
			Name:   fmt.Sprintf("postgresql-%d", major),
			Impact: "may require restart",
			Detail: fmt.Sprintf("extension %s needs shared_preload_libraries", r.name),
		})
	}

	return affects
}

func buildAddExpected(resolved []resolvedExt) string {
	if len(resolved) > 0 {
		var names []string
		for _, r := range resolved {
			names = append(names, r.name)
		}
		return fmt.Sprintf("Extensions installed: %s", strings.Join(names, ", "))
	}
	return "No extensions to install"
}

func buildAddRisks(resolved []resolvedExt, notFound, noPackage []string) []string {
	var risks []string

	// NeedLoad risk
	for _, r := range resolved {
		if r.ext != nil && r.ext.NeedLoad {
			risks = append(risks, fmt.Sprintf("Extension %s requires shared_preload_libraries configuration and PostgreSQL restart", r.name))
		}
	}

	// Not found / no package risks
	if len(notFound) > 0 {
		risks = append(risks, fmt.Sprintf("Extensions not found in catalog: %s", strings.Join(notFound, ", ")))
	}
	if len(noPackage) > 0 {
		risks = append(risks, fmt.Sprintf("No package available for extensions: %s", strings.Join(noPackage, ", ")))
	}

	return risks
}

// ============================================================================
// BuildRmPlan
// ============================================================================

// BuildRmPlan constructs a structured execution plan for ext rm.
// It shows what will happen without actually executing the removal.
func BuildRmPlan(pgVer int, names []string, opts PackagePlanOptions) (*output.Plan, error) {
	pgVer = packageMajor(pgVer, names)
	opts.Target = MajorProbeOptions{Version: pgVer}
	if err := ValidateRemovalOperands(names); err != nil {
		return invalidPackagePlan(opts.Command("pig ext rm", names), err), err
	}
	if ActiveCatalog() == nil {
		return &output.Plan{
			Command:  opts.Command("pig ext rm", names),
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: "error: extension catalog not initialized",
			Risks:    []string{"Extension catalog not loaded, cannot resolve packages"},
		}, nil
	}
	if len(names) == 0 {
		return &output.Plan{
			Command:  opts.Command("pig ext rm", names),
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: "error: no extensions specified",
			Risks:    []string{"No extension names were provided"},
		}, nil
	}

	resolution := ResolveExtensionPackages(pgVer, names, false)
	if err := validateResolvedOperationPackages(pkgOpRemove, resolution); err != nil {
		return invalidPackagePlan(opts.Command("pig ext rm", names), err), err
	}
	blocked := checkRemovalSafety(pgVer, resolution)
	replayMajor, replayRisks := removalReplayTarget(pgVer, names, resolution, blocked)
	opts.Target = MajorProbeOptions{Version: replayMajor}
	command := opts.Command("pig ext rm", names)
	if len(blocked) > 0 {
		message := removalSafetyMessage(blocked)
		checks := make([]output.Check, 0, len(blocked))
		for _, failure := range blocked {
			checks = append(checks, output.Check{Name: "protected package: " + failure.Name, Status: "failed", Detail: failure.Error})
		}
		return &output.Plan{
			Command:       command,
			Boundary:      "OS package removal; protected packages require an explicit kernel/package-group alias",
			Actions:       []output.Action{},
			Affects:       []output.Resource{},
			Expected:      message,
			Preconditions: checks,
			Risks:         replayRisks,
		}, fmt.Errorf("%s", message)
	}
	plan := buildRmPlanFromState(command, resolution, opts.Yes)
	plan.Boundary = "OS packages, including all extensions they provide; package-manager dependency removals are not simulated"
	addRemovalPackageDetails(plan, pgVer, resolution)
	plan.Risks = append(plan.Risks, replayRisks...)
	if len(replayRisks) != 0 {
		plan.NextActions = separateRemovalPreviews(pgVer, names)
	}
	return plan, nil
}

// A single explicit major cannot replay a mixed plan. Offer only read-only
// previews so each group is resolved and checked again on its own.
func separateRemovalPreviews(major int, names []string) []output.NextAction {
	var fixed, generic []string
	for _, name := range names {
		if fixedPG19Kernel(name) != "" {
			fixed = append(fixed, name)
		} else {
			generic = append(generic, name)
		}
	}
	preview := func(version int, group []string) output.NextAction {
		opts := PackagePlanOptions{Target: MajorProbeOptions{Version: version}}
		return output.NextAction{
			Command: opts.Command("pig ext rm --plan", group),
			Reason:  fmt.Sprintf("preview PostgreSQL %d packages separately", version),
		}
	}
	return []output.NextAction{preview(19, fixed), preview(major, generic)}
}

// removalReplayTarget pins a destructive replay to a fixed major even if
// pg_config later moves. Pin PG 19 for its private kernels when the other
// operands resolve identically under that major.
func removalReplayTarget(pgVer int, names []string, resolution *PackageResolveResult, blocked []*FailedExtItem) (int, []string) {
	var kernel string
	for _, name := range names {
		if kernel = fixedPG19Kernel(name); kernel != "" {
			break
		}
	}
	if pgVer == 19 || kernel == "" {
		return pgVer, nil
	}
	alt := ResolveExtensionPackages(19, names, false)
	altBlocked := checkRemovalSafety(19, alt)
	if sameRemovalOutcome(resolution, blocked, alt, altBlocked) {
		return 19, nil
	}
	return pgVer, []string{fmt.Sprintf(
		"This command cannot be replayed as written. It pins PostgreSQL %d and %s requires 19. Preview the two major versions separately before removal.",
		pgVer, kernel,
	)}
}

func sameRemovalOutcome(a *PackageResolveResult, aBlocked []*FailedExtItem, b *PackageResolveResult, bBlocked []*FailedExtItem) bool {
	if !slices.Equal(a.Packages, b.Packages) || !slices.Equal(a.NotFound, b.NotFound) || !slices.Equal(a.NoPackage, b.NoPackage) {
		return false
	}
	if len(aBlocked) != len(bBlocked) {
		return false
	}
	for i := range aBlocked {
		if aBlocked[i].Name != bBlocked[i].Name || aBlocked[i].Package != bBlocked[i].Package || aBlocked[i].Code != bBlocked[i].Code || aBlocked[i].Error != bBlocked[i].Error {
			return false
		}
	}
	return true
}

// Describe catalog contents, not installed database objects. A PL or PostGIS
// package can supply more extensions than the user named.
func addRemovalPackageDetails(plan *output.Plan, pgVer int, resolution *PackageResolveResult) {
	targets := map[int]bool{}
	for _, request := range resolution.requests {
		_, target := removalAliasTarget(request.alias, pgVer)
		targets[target] = true
	}
	contents := make(map[string][]string)
	for target := range targets {
		for _, ext := range ActiveCatalog().Extensions {
			for _, pkg := range ProcessPkgName(ext.PackageName(target), target) {
				if !slices.Contains(contents[pkg], ext.Name) {
					contents[pkg] = append(contents[pkg], ext.Name)
				}
			}
		}
	}
	for i := range plan.Affects {
		names := contents[plan.Affects[i].Name]
		if len(names) > 0 {
			sort.Strings(names)
			plan.Affects[i].Detail = "Includes catalog extensions: " + strings.Join(names, ", ")
		}
	}
}

// buildRmPlanFromState constructs a remove plan from given state.
// This is separated for easier testing.
func buildRmPlanFromState(command string, resolution *PackageResolveResult, yes bool) *output.Plan {
	resolved := resolution.resolved
	if len(resolved) == 0 || len(resolution.Packages) == 0 {
		return &output.Plan{
			Command:  command,
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: "No packages to remove",
			Risks:    buildRmRisks(nil, resolution.NotFound, resolution.NoPackage),
		}
	}

	actions := buildPackageActions(resolution, pkgOpRemove, yes)
	affects := buildRmAffects(resolved)
	expected := buildRmExpected(resolved)
	risks := buildRmRisks(resolved, resolution.NotFound, resolution.NoPackage)

	return &output.Plan{
		Command:  command,
		Actions:  actions,
		Affects:  affects,
		Expected: expected,
		Risks:    risks,
	}
}

func buildRmAffects(resolved []resolvedExt) []output.Resource {
	affects := []output.Resource{}

	for _, r := range resolved {
		for _, pkg := range r.packages {
			detail := ""
			if r.ext != nil {
				detail = r.ext.EnDesc
			}
			affects = append(affects, output.Resource{
				Type:   "package",
				Name:   pkg,
				Impact: "remove",
				Detail: detail,
			})
		}
	}

	return affects
}

func buildRmExpected(resolved []resolvedExt) string {
	var packages, names []string
	for _, r := range resolved {
		packages = append(packages, r.packages...)
		names = append(names, r.name)
	}
	return fmt.Sprintf("Packages removed: %s (requested: %s)", strings.Join(packages, ", "), strings.Join(names, ", "))
}

func buildRmRisks(resolved []resolvedExt, notFound, noPackage []string) []string {
	var risks []string

	// Check for dependents (RequiredBy / Dependency reverse map)
	for _, r := range resolved {
		if r.ext != nil {
			dependents := r.ext.DependsOn()
			if len(dependents) > 0 {
				risks = append(risks, fmt.Sprintf("Dependent extensions: %s (require %s)", strings.Join(dependents, ", "), r.name))
			}
			// Also check RequireBy field directly
			if len(r.ext.RequireBy) > 0 {
				// Only add if different from DependsOn result
				if len(dependents) == 0 {
					risks = append(risks, fmt.Sprintf("Required by: %s", strings.Join(r.ext.RequireBy, ", ")))
				}
			}
		}
	}

	// General removal risks
	if len(resolved) > 0 {
		risks = append(risks, "Database objects using these extensions will become inaccessible")
		risks = append(risks, "Applications relying on these extensions may fail")
	}

	if len(notFound) > 0 {
		risks = append(risks, fmt.Sprintf("Extensions not found in catalog: %s", strings.Join(notFound, ", ")))
	}
	if len(noPackage) > 0 {
		risks = append(risks, fmt.Sprintf("No package available for extensions: %s", strings.Join(noPackage, ", ")))
	}

	return risks
}
