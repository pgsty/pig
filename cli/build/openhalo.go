package build

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/pgver"
)

// The first major is the default unless the recipe has a platform-specific
// default in defaultKernelRecipeMajor.
var kernelRecipeMajors = map[string][]int{
	"pgtde": {18, 19}, "pgedge": {18, 19, 17, 16, 15},
	"orioledb": {18, 17, 16}, "babelfish": {18, 17, 19},
	"ivorysql": {19, 18, 17, 16, 15}, "ivorysql-contrib": {19, 18},
}

func defaultKernelRecipeMajor(base string) int {
	if base == "pgtde" {
		return pgver.DefaultPGTDEMajor(config.OSCode)
	}
	if base == "ivorysql" || base == "ivorysql-contrib" {
		return pgver.DefaultForOS(config.OSCode)
	}
	return kernelRecipeMajors[base][0]
}

// A filename such as pgtde-19.0.sources.sha256 remains a literal download.
func kernelRecipe(pkg string) (base string, major int) {
	name := normalizeBuildName(pkg)
	if name == "pg_tde" {
		return "pgtde", 0
	}
	if _, ok := kernelRecipeMajors[name]; ok {
		return name, 0
	}
	base, suffix, _ := strings.Cut(name, "-")
	if ver, ok := strings.CutSuffix(suffix, "-contrib"); base == "ivorysql" && ok {
		base, suffix = "ivorysql-contrib", ver
	}
	n, err := strconv.Atoi(suffix)
	if _, ok := kernelRecipeMajors[base]; ok && err == nil && n > 0 && strconv.Itoa(n) == suffix {
		return base, n
	}
	return "", 0
}

// Resolve the complete request before downloading sources or installing dependencies.
func resolveBuildTargets(packages []string, pgVersions string) ([]string, error) {
	targets := make([]string, 0, len(packages))
	for _, pkg := range packages {
		target, err := resolveBuildTarget(pkg, pgVersions)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(targets, target) {
			targets = append(targets, target)
		}
	}
	return targets, nil
}

func resolveBuildTarget(pkg, pgVersions string) (string, error) {
	target, err := ext.OpenHaloTarget(pkg)
	if err != nil {
		return "", err
	}
	base, major := kernelRecipe(pkg)
	versions, err := parseKernelPgVersions(pgVersions, base)
	if err != nil {
		return "", err
	}
	if target != "" {
		if len(versions) > 0 && !slices.Equal(versions, []int{19}) {
			return "", fmt.Errorf("%s requires --pg 19, got %q", pkg, pgVersions)
		}
		return target, ext.ValidateOpenHaloPackages([]string{target}, 0)
	}
	if base != "" {
		return versionedKernelTarget(base, major, versions)
	}
	if len(versions) > 0 {
		e, err := ResolvePackage(pkg)
		if err != nil || shouldUseMakeForKernelPackage(pkg, e) {
			return "", fmt.Errorf("standalone recipe %s does not select a PostgreSQL major with --pg", pkg)
		}
	}
	return pkg, nil
}

func versionedKernelTarget(base string, major int, versions []int) (string, error) {
	if len(versions) > 1 {
		return "", fmt.Errorf("%s takes one --pg major per recipe, e.g. %s %s", base, kernelTargetName(base, versions[0]), kernelTargetName(base, versions[1]))
	}
	if len(versions) == 1 {
		if major != 0 && major != versions[0] {
			return "", fmt.Errorf("%s conflicts with --pg %d", kernelTargetName(base, major), versions[0])
		}
		major = versions[0]
	}
	if major == 0 {
		major = defaultKernelRecipeMajor(base)
	}
	if !slices.Contains(kernelRecipeMajors[base], major) || !pgver.SupportsKernelOS(config.OSCode, major, base) {
		return "", fmt.Errorf("no %s recipe for PostgreSQL %d on %s", base, major, config.OSCode)
	}
	return kernelTargetName(base, major), nil
}

// Source bundle keys and Make goals use the same spelling.
func kernelTargetName(base string, major int) string {
	if base == "ivorysql-contrib" {
		return fmt.Sprintf("ivorysql-%d-contrib", major)
	}
	return fmt.Sprintf("%s-%d", base, major)
}
