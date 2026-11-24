package ext

import (
	"fmt"
	"pig/internal/config"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var (
	categoryAliasSet = map[string]struct{}{
		"time":  {},
		"gis":   {},
		"rag":   {},
		"fts":   {},
		"olap":  {},
		"feat":  {},
		"lang":  {},
		"type":  {},
		"util":  {},
		"func":  {},
		"admin": {},
		"stat":  {},
		"sec":   {},
		"fdw":   {},
		"sim":   {},
		"etl":   {},
	}

	categoryAliasCache sync.Map // key -> []string
)

type categoryAliasSpec struct {
	category string
	targetPG int
}

// resolveAliasPattern resolves both static aliases and dynamic category aliases.
// Returns:
// - pattern: space-separated package pattern list
// - matched: true if alias is recognized (static or dynamic category)
// - noPackage: true if alias is recognized but resolved package list is empty
func resolveAliasPattern(pgVer int, alias string) (pattern string, matched bool, noPackage bool) {
	if Catalog == nil {
		return "", false, false
	}

	if pgPkg, ok := Catalog.AliasMap[alias]; ok {
		if strings.TrimSpace(pgPkg) == "" {
			return "", true, true
		}
		return pgPkg, true, false
	}

	pkgs, catMatched := resolveCategoryAliasPackages(alias, pgVer)
	if !catMatched {
		return "", false, false
	}
	if len(pkgs) == 0 {
		return "", true, true
	}
	return strings.Join(pkgs, " "), true, false
}

func resolveCategoryAliasPackages(alias string, targetPgVer int) ([]string, bool) {
	spec, ok := parseCategoryAlias(alias, targetPgVer)
	if !ok || Catalog == nil {
		return nil, false
	}

	matrixOS, arch, allowMetadataFallback := resolveCategoryAliasMatrixTarget()
	betaTarget := IsBetaPGMajor(spec.targetPG)
	legacyTarget := IsLegacyPGMajor(spec.targetPG)
	cacheKey := fmt.Sprintf("%p|%s|%s|%s|%s|%d|%s|%t|%t|%t", Catalog, config.OSType, config.OSCode, matrixOS, arch, spec.targetPG, spec.category, allowMetadataFallback, betaTarget, legacyTarget)
	if v, ok := categoryAliasCache.Load(cacheKey); ok {
		if cached, ok := v.([]string); ok {
			return cached, true
		}
	}

	pkgList := buildCategoryPackageList(spec, matrixOS, arch, allowMetadataFallback)
	categoryAliasCache.Store(cacheKey, pkgList)
	return pkgList, true
}

func parseCategoryAlias(alias string, targetPgVer int) (spec categoryAliasSpec, ok bool) {
	if strings.HasPrefix(alias, "pgsql-") {
		category := strings.TrimPrefix(alias, "pgsql-")
		if _, exists := categoryAliasSet[category]; !exists {
			return categoryAliasSpec{}, false
		}
		if targetPgVer == 0 {
			targetPgVer = PostgresDefaultMajorVersion
		}
		return categoryAliasSpec{
			category: category,
			targetPG: targetPgVer,
		}, true
	}

	if !strings.HasPrefix(alias, "pg") {
		return categoryAliasSpec{}, false
	}

	parts := strings.SplitN(strings.TrimPrefix(alias, "pg"), "-", 2)
	if len(parts) != 2 {
		return categoryAliasSpec{}, false
	}

	ver, err := strconv.Atoi(parts[0])
	if err != nil {
		return categoryAliasSpec{}, false
	}
	if !IsKnownPGMajor(ver) {
		return categoryAliasSpec{}, false
	}

	category := parts[1]
	if _, exists := categoryAliasSet[category]; !exists {
		return categoryAliasSpec{}, false
	}

	return categoryAliasSpec{
		category: category,
		targetPG: ver,
	}, true
}

func resolveCategoryAliasMatrixTarget() (osCode, arch string, allowMetadataFallback bool) {
	arch = normalizeMatrixArch(config.OSArch)

	switch config.OSType {
	case config.DistroEL:
		switch config.OSCode {
		case "el8", "el9", "el10":
			return config.OSCode, arch, false
		default:
			return "el10", arch, true
		}
	case config.DistroDEB:
		switch config.OSCode {
		case "d12", "d13", "u22", "u24", "u26":
			return config.OSCode, arch, false
		default:
			return "d13", arch, true
		}
	default:
		return config.OSCode, arch, false
	}
}

func normalizeMatrixArch(arch string) string {
	switch arch {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	default:
		return "amd64"
	}
}

func buildCategoryPackageList(spec categoryAliasSpec, matrixOS, matrixArch string, allowMetadataFallback bool) []string {
	if Catalog == nil {
		return nil
	}

	pkgs := make([]string, 0, 16)
	seen := make(map[string]struct{})

	// betaTarget: the requested major is the current beta placeholder and has
	// no catalog matrix data of its own yet.
	betaTarget := IsBetaPGMajor(spec.targetPG)
	legacyTarget := IsLegacyPGMajor(spec.targetPG)
	// Beta targets have no catalog matrix row of their own yet, so borrow the
	// latest stable template and keep only PGDG-origin entries. Stable targets,
	// including pgsql-* aliases with an explicit -v, use their exact PG row.
	selectPG := spec.targetPG
	if betaTarget {
		selectPG = PostgresLatestMajorVersion()
	}

	for _, ext := range Catalog.Extensions {
		if ext == nil || !ext.Lead || ext.Contrib {
			continue
		}
		if strings.ToLower(ext.Category) != spec.category {
			continue
		}

		if !isCategoryExtensionVisible(ext, selectPG, matrixOS, matrixArch, allowMetadataFallback, betaTarget, legacyTarget) {
			continue
		}

		// Package names are always rendered for the requested target version,
		// regardless of which version the visibility check borrowed.
		pkgName := ext.PackageName(spec.targetPG)
		if pkgName == "" {
			continue
		}

		for _, pkg := range ProcessPkgName(pkgName, spec.targetPG) {
			if _, ok := seen[pkg]; ok {
				continue
			}
			seen[pkg] = struct{}{}
			pkgs = append(pkgs, pkg)
		}
	}

	return pkgs
}

func isCategoryExtensionVisible(ext *Extension, pgVer int, matrixOS, matrixArch string, allowMetadataFallback bool, pgdgOnly bool, legacyTarget bool) bool {
	if ext == nil {
		return false
	}

	matrix := ext.GetPkgMatrix()
	if matrix != nil {
		if entry := matrix.Get(matrixOS, matrixArch, pgVer); entry != nil {
			if visible, decided := evalCategoryMatrixEntry(entry, allowMetadataFallback, pgdgOnly); decided {
				return visible
			}
		}
		if !allowMetadataFallback {
			return legacyTarget && len(matrix.FilterByPG(pgVer)) == 0 && isLegacyCategoryExtensionDeclared(ext, pgVer)
		}
	} else if !allowMetadataFallback {
		return legacyTarget && isLegacyCategoryExtensionDeclared(ext, pgVer)
	}

	return isPGDGMetadataFallback(ext, pgVer)
}

func evalCategoryMatrixEntry(entry *PkgMatrixEntry, allowMetadataFallback, pgdgOnly bool) (bool, bool) {
	if entry.State != PkgAvail || entry.Hide {
		return false, true
	}
	if pgdgOnly && entry.Org != OrgPGDG {
		return false, true
	}
	// Unknown/new distro fallback mode should include PGDG-only packages.
	// For known distros we keep full parity with Pigsty conf.
	if !allowMetadataFallback || entry.Org == OrgPGDG {
		return true, true
	}
	if entry.Org == OrgPigsty {
		return false, true
	}
	// Unknown matrix org: fallback to repo metadata check.
	return false, false
}

func isPGDGMetadataFallback(ext *Extension, pgVer int) bool {
	verStr := strconv.Itoa(pgVer)
	switch config.OSType {
	case config.DistroEL:
		return slices.Contains(ext.RpmPg, verStr) && repoIsPGDG(ext.RpmRepo)
	case config.DistroDEB:
		return slices.Contains(ext.DebPg, verStr) && repoIsPGDG(ext.DebRepo)
	default:
		return false
	}
}

func isLegacyCategoryExtensionDeclared(ext *Extension, pgVer int) bool {
	if ext == nil || slices.Contains(ext.Tags, "fork") {
		return false
	}
	switch config.OSType {
	case config.DistroEL:
		if len(ext.RpmPg) == 0 {
			return false
		}
	case config.DistroDEB:
		if len(ext.DebPg) == 0 {
			return false
		}
	default:
		return false
	}
	return ext.AvailableByMetadata(pgVer)
}

func repoIsPGDG(repo string) bool {
	return strings.EqualFold(strings.TrimSpace(repo), "PGDG")
}
