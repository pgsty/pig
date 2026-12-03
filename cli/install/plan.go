package install

import (
	"fmt"
	"pig/cli/ext"
	"pig/internal/output"
	"pig/internal/utils"
	"strings"
)

// BuildInstallPlan constructs a structured execution plan for pig install
// and returns the preparation error so callers can fail closed on invalid operands.
func BuildInstallPlan(pgVer int, names []string, opts ext.PackagePlanOptions) (*output.Plan, error) {
	command := opts.Command("pig install", names)
	tx, err := prepareInstall(pgVer, names, PackageOptions{Yes: opts.Yes, NoTranslation: opts.NoTranslation})
	if err != nil {
		risk := "No compatible package manager available for current OS"
		if len(names) == 0 {
			risk = "No package names were provided"
		} else if output.StatusCodeOf(err, 0) != 0 {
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
		Expected: "Packages installed: " + strings.Join(tx.resolved.Packages, ", "),
		Risks:    installRisks(opts.NoTranslation),
	}, nil
}

func buildInstallActions(tx *installTransaction) []output.Action {
	return []output.Action{
		{Step: 1, Description: "Resolve package names: " + strings.Join(describeResolvedPackages(tx.resolved), ", ")},
		{Step: 2, Description: "Execute: sudo " + utils.ShellQuoteArgs(tx.install)},
	}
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

func installRisks(noTranslation bool) []string {
	if noTranslation {
		return []string{"Package translation is disabled; package names are used as-is"}
	}
	return nil
}
