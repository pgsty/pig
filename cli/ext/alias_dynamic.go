package ext

import (
	"slices"
	"strconv"
	"strings"

	"pig/internal/config"
	"pig/internal/pgver"
)

// packageAliases keeps platform-defined aliases and expansions from the
// selected catalog local to a single resolution or import.
type packageAliases struct {
	catalog    *ExtensionCatalog
	static     map[string]string
	categories map[categoryAliasSpec]string
}

func newPackageAliases(catalog *ExtensionCatalog) packageAliases {
	return packageAliases{
		catalog:    catalog,
		static:     platformAliases(config.OSType),
		categories: make(map[categoryAliasSpec]string),
	}
}

type categoryAliasSpec struct {
	category string
	targetPG int
}

// lookup returns the provenance as well as the package pattern because only
// registered static aliases can authorize removal of a protected bundle.
func (a *packageAliases) lookup(pgVer int, alias string) (string, packageSource) {
	if pattern, ok := a.static[alias]; ok {
		// An implicit host major still applies to other operands in the same request.
		switch alias {
		case "openhalo", "openhalodb":
			pgVer = openHaloMajor
		case "mimus", "mimus-extra":
			pgVer = mimusMajor
		case "ivorysql", "ivorysqldb":
			return ivorySQLGroup(config.OSCode, pgVer), packageExplicitAlias
		}
		return platformPackagePattern(strings.TrimSpace(pattern), config.OSCode, pgVer), packageExplicitAlias
	}
	spec, ok := parseCategoryAlias(alias, pgVer)
	if !ok {
		return "", packageRaw
	}
	if !pgver.SupportsOS(config.OSCode, spec.targetPG) {
		return "", packageCategoryAlias
	}
	if pattern, ok := a.categories[spec]; ok {
		return pattern, packageCategoryAlias
	}
	matrixOS, arch, fallback := resolveCategoryAliasMatrixTarget()
	pkgs := a.catalog.buildCategoryPackageList(spec, matrixOS, arch, fallback)
	pattern := strings.Join(pkgs, " ")
	a.categories[spec] = pattern
	return pattern, packageCategoryAlias
}

func parseCategoryAlias(alias string, targetPgVer int) (spec categoryAliasSpec, ok bool) {
	if strings.HasPrefix(alias, "pgsql-") {
		category := strings.TrimPrefix(alias, "pgsql-")
		if _, exists := CategoryMap[category]; !exists {
			return categoryAliasSpec{}, false
		}
		if targetPgVer == 0 {
			targetPgVer = pgver.DefaultForOS(config.OSCode)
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
	if !pgver.IsKnown(ver) {
		return categoryAliasSpec{}, false
	}

	category := parts[1]
	if _, exists := CategoryMap[category]; !exists {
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
	if norm, ok := config.NormalizeArch(arch); ok {
		return norm
	}
	return "amd64"
}

func (ec *ExtensionCatalog) buildCategoryPackageList(spec categoryAliasSpec, matrixOS, matrixArch string, allowMetadataFallback bool) []string {
	pkgs := make([]string, 0, 16)
	seen := make(map[string]struct{})

	// betaTarget: the requested major is the current beta placeholder and has
	// no catalog matrix data of its own yet.
	betaTarget := pgver.IsBeta(spec.targetPG)
	legacyTarget := pgver.IsLegacy(spec.targetPG)
	// Beta targets have no catalog matrix row of their own yet, so borrow the
	// latest stable template and keep only PGDG-origin entries. Stable targets,
	// including pgsql-* aliases with an explicit -v, use their exact PG row.
	selectPG := spec.targetPG
	if betaTarget {
		selectPG = pgver.LatestMajor()
	}

	for _, ext := range ec.Extensions {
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
