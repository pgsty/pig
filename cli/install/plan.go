package install

import (
	"errors"
	"fmt"
	"pig/cli/ext"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
)

// BuildInstallPlan constructs a structured execution plan for pig install.
// It previews package resolution and command execution without running install.
func BuildInstallPlan(pgVer int, names []string, opts ext.PackagePlanOptions) *output.Plan {
	plan, _ := BuildInstallPlanWithError(pgVer, names, opts)
	return plan
}

// BuildInstallPlanWithError constructs a structured execution plan for pig install
// and returns the preparation error so callers can fail closed on invalid operands.
func BuildInstallPlanWithError(pgVer int, names []string, opts ext.PackagePlanOptions) (*output.Plan, error) {
	command := opts.Command("pig install", names)
	tx, err := prepareInstall(pgVer, names, PackageOptions{Yes: opts.Yes, NoTranslation: opts.NoTranslation})
	if err != nil {
		risk := "No compatible package manager available for current OS"
		if len(names) == 0 {
			risk = "No package names were provided"
		} else if errors.Is(err, ErrInvalidPackageName) {
			risk = err.Error()
		}
		return &output.Plan{
			Command:  command,
			Actions:  []output.Action{},
			Affects:  []output.Resource{},
			Expected: fmt.Sprintf("error: %v", err),
			Risks:    []string{risk},
		}, err
	}
	return &output.Plan{
		Command:  command,
		Actions:  buildInstallActions(tx),
		Affects:  buildInstallAffects(tx.resolved),
		Expected: buildInstallExpected(tx.resolved),
		Risks:    buildInstallRisks(tx.resolved, opts.NoTranslation),
	}, nil
}

func buildInstallActions(tx *installTransaction) []output.Action {
	resolved := tx.resolved
	actions := []output.Action{}
	step := 1

	if len(resolved.Packages) > 0 {
		actions = append(actions, output.Action{
			Step:        step,
			Description: fmt.Sprintf("Resolve package names: %s", strings.Join(describeResolvedPackages(resolved), ", ")),
		})
		step++

		actions = append(actions, output.Action{
			Step:        step,
			Description: "Execute: sudo " + utils.ShellQuoteArgs(tx.install),
		})
		step++
	}

	if len(resolved.NoPackage) > 0 {
		actions = append(actions, output.Action{
			Step:        step,
			Description: fmt.Sprintf("Skip (no package available): %s", strings.Join(resolved.NoPackage, ", ")),
		})
	}

	return actions
}

func describeResolvedPackages(resolved *ext.PackageResolveResult) []string {
	if resolved == nil || len(resolved.Packages) == 0 {
		return []string{}
	}
	details := make([]string, 0, len(resolved.Packages))
	for _, pkg := range resolved.Packages {
		owner := resolved.PackageOwner[pkg]
		if owner != "" && owner != pkg {
			details = append(details, fmt.Sprintf("%s <- %s", pkg, owner))
			continue
		}
		details = append(details, pkg)
	}
	return details
}

func buildInstallAffects(resolved *ext.PackageResolveResult) []output.Resource {
	if resolved == nil {
		return []output.Resource{}
	}
	affects := make([]output.Resource, 0, len(resolved.Packages))
	for _, pkg := range resolved.Packages {
		detail := ""
		if owner := resolved.PackageOwner[pkg]; owner != "" && owner != pkg {
			detail = fmt.Sprintf("requested by %s", owner)
		}
		affects = append(affects, output.Resource{
			Type:   "package",
			Name:   pkg,
			Impact: "install",
			Detail: detail,
		})
	}
	return affects
}

func buildInstallExpected(resolved *ext.PackageResolveResult) string {
	if resolved == nil {
		return "No packages to install"
	}

	parts := make([]string, 0, 2)
	if len(resolved.Packages) > 0 {
		parts = append(parts, fmt.Sprintf("Packages installed: %s", strings.Join(resolved.Packages, ", ")))
	}
	if len(resolved.NoPackage) > 0 {
		parts = append(parts, fmt.Sprintf("Skipped (no package available): %s", strings.Join(resolved.NoPackage, ", ")))
	}
	if len(parts) == 0 {
		return "No packages to install"
	}
	return strings.Join(parts, "; ")
}

func buildInstallRisks(resolved *ext.PackageResolveResult, noTranslation bool) []string {
	risks := make([]string, 0, 2)
	if noTranslation {
		risks = append(risks, "Package translation is disabled; package names are used as-is")
	}
	if resolved != nil && len(resolved.NoPackage) > 0 {
		risks = append(risks, fmt.Sprintf("No package available for: %s", strings.Join(resolved.NoPackage, ", ")))
	}
	if len(risks) == 0 {
		return nil
	}
	return risks
}
