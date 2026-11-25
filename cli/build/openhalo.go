package build

import (
	"fmt"
	"slices"
	"strings"

	"pig/cli/ext"
)

// Resolve the complete request before downloading sources or installing dependencies.
func resolveBuildTargets(packages []string, pgVersions string) ([]string, error) {
	targets := make([]string, 0, len(packages))
	for _, pkg := range packages {
		target, err := resolveBuildTarget(pkg, pgVersions)
		if err != nil {
			return nil, err
		}
		if target == ext.OpenHaloPackage && slices.Contains(targets, target) {
			continue
		}
		targets = append(targets, target)
	}
	return targets, nil
}

func resolveBuildTarget(pkg, pgVersions string) (string, error) {
	target, err := ext.OpenHaloTarget(pkg)
	if err != nil || target == "" {
		return pkg, err
	}
	if err := ext.ValidateOpenHaloPackages([]string{target}, 0); err != nil {
		return "", err
	}
	if strings.TrimSpace(pgVersions) != "" {
		versions, err := parsePgVersions(pgVersions)
		if err != nil || !slices.Equal(versions, []int{19}) {
			return "", fmt.Errorf("%s requires --pg 19, got %q", pkg, pgVersions)
		}
	}
	return target, nil
}
