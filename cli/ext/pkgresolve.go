package ext

import (
	"fmt"
	"pig/internal/config"
	"strconv"
	"strings"
)

// resolvedExt holds the extension metadata and unique packages contributed by
// one resolved request. It is shared by runtime package resolution and plans.
type resolvedExt struct {
	name     string
	ext      *Extension
	packages []string
}

type packageSource uint8

const (
	packageRaw packageSource = iota
	packageExtension
	packageExtensionAlias
	packageExplicitAlias
	packageCategoryAlias
)

// packageRequest preserves provenance before deduplication. In particular, an
// explicit kernel alias must not authorize another operand for the same package.
type packageRequest struct {
	input    string
	alias    string
	source   packageSource
	packages []string
}

// PackageResolveResult contains resolved package names and resolution metadata.
type PackageResolveResult struct {
	Packages     []string
	PackageOwner map[string]string
	NotFound     []string
	NoPackage    []string
	resolved     []resolvedExt
	unresolved   []string
	requests     []packageRequest
}

type packageResolveOptions struct {
	EnableTranslation bool
	FallbackToRaw     bool
	ParseVersion      bool
}

// ProcessPkgName expands package patterns and replaces $v with target PostgreSQL version.
func ProcessPkgName(pkgName string, pgVer int) []string {
	if pkgName == "" {
		return []string{}
	}
	parts := strings.Split(strings.ReplaceAll(strings.TrimSpace(pkgName), ",", " "), " ")
	var pkgNames []string
	pkgNameSet := make(map[string]struct{})
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		partStr := strings.ReplaceAll(part, "$v", strconv.Itoa(pgVer))
		if _, exists := pkgNameSet[partStr]; !exists {
			pkgNames = append(pkgNames, partStr)
			pkgNameSet[partStr] = struct{}{}
		}
	}
	return pkgNames
}

// ResolveInstallPackages resolves package names for install command.
// If noTranslation is true, raw package names are used directly.
func ResolveInstallPackages(pgVer int, names []string, noTranslation bool) *PackageResolveResult {
	return resolvePackageRequests(pgVer, names, packageResolveOptions{
		EnableTranslation: !noTranslation,
		FallbackToRaw:     true,
		ParseVersion:      true,
	})
}

// ResolveExtensionPackages resolves package names for ext add/rm/update operations.
// parseVersionSpec should be true only for add operation.
func ResolveExtensionPackages(pgVer int, names []string, parseVersionSpec bool) *PackageResolveResult {
	return resolvePackageRequests(pgVer, names, packageResolveOptions{
		EnableTranslation: true,
		FallbackToRaw:     false,
		ParseVersion:      parseVersionSpec,
	})
}

func resolvePackageRequests(pgVer int, names []string, opts packageResolveOptions) *PackageResolveResult {
	res := &PackageResolveResult{
		Packages:     make([]string, 0, len(names)),
		PackageOwner: make(map[string]string),
		resolved:     make([]resolvedExt, 0, len(names)),
	}
	seenPackages := make(map[string]struct{})

	var aliases packageAliases
	if opts.EnableTranslation {
		for _, raw := range names {
			if err := validateOpenHaloPackage(raw, 0); err != nil {
				res.NoPackage = append(res.NoPackage, raw)
				res.unresolved = append(res.unresolved, raw)
			}
		}
		if len(res.NoPackage) > 0 {
			return res
		}
		if Catalog != nil {
			aliases = newPackageAliases(Catalog)
		}
	}

	for _, raw := range names {
		name, version := splitNameVersion(raw, opts.ParseVersion)
		if target, _ := OpenHaloTarget(name); opts.EnableTranslation && target != "" {
			name = strings.ToLower(strings.TrimSpace(name))
		}
		pkgPattern, owner, ext, source, reason := aliases.resolvePackagePattern(pgVer, raw, name, opts)
		request := packageRequest{input: raw, source: source}
		if source == packageExplicitAlias || source == packageCategoryAlias {
			request.alias = name
		}
		request.packages = expandRequestPackages(source, pkgPattern, version, pgVer)
		res.requests = append(res.requests, request)

		switch reason {
		case "not_found":
			res.NotFound = append(res.NotFound, raw)
			res.unresolved = append(res.unresolved, raw)
			continue
		case "no_package":
			res.NoPackage = append(res.NoPackage, raw)
			res.unresolved = append(res.unresolved, raw)
			continue
		}

		requestPackages := make([]string, 0)
		for _, resolvedPkg := range request.packages {
			if _, exists := seenPackages[resolvedPkg]; exists {
				continue
			}
			seenPackages[resolvedPkg] = struct{}{}
			res.Packages = append(res.Packages, resolvedPkg)
			res.PackageOwner[resolvedPkg] = owner
			requestPackages = append(requestPackages, resolvedPkg)
		}
		resolvedName := name
		if ext != nil {
			resolvedName = ext.Name
		}
		res.resolved = append(res.resolved, resolvedExt{
			name:     resolvedName,
			ext:      ext,
			packages: requestPackages,
		})
	}

	return res
}

func expandRequestPackages(source packageSource, pkgPattern, version string, pgVer int) []string {
	if source == packageRaw {
		pkg := strings.TrimSpace(pkgPattern)
		if pkg == "" {
			return nil
		}
		return []string{applyPackageVersion(pkg, version)}
	}
	rawPkgs := ProcessPkgName(pkgPattern, pgVer)
	pkgs := make([]string, 0, len(rawPkgs))
	for _, pkg := range rawPkgs {
		pkgs = append(pkgs, applyPackageVersion(pkg, version))
	}
	return pkgs
}

func splitNameVersion(raw string, parse bool) (name string, version string) {
	name = raw
	if !parse {
		return name, ""
	}
	parts := strings.Split(raw, "=")
	if len(parts) == 2 {
		return parts[0], parts[1]
	}
	return raw, ""
}

func (a *packageAliases) resolvePackagePattern(pgVer int, rawName, baseName string, opts packageResolveOptions) (pkgPattern string, owner string, ext *Extension, source packageSource, reason string) {
	if a.catalog != nil {
		if baseName == "aux_mysql" {
			return OpenHaloPackage, baseName, a.catalog.ExtNameMap[baseName], packageExtension, ""
		}

		if ext, ok := a.catalog.ExtNameMap[baseName]; ok {
			pkgName := ext.PackageName(pgVer)
			if pkgName == "" {
				return "", "", ext, packageExtension, "no_package"
			}
			return pkgName, ext.Name, ext, packageExtension, ""
		}
		// Explicit aliases may define package groups that intentionally override
		// the catalog's normalized package alias (for example, IvorySQL + contrib).
		if pgPkg, source := a.lookup(pgVer, baseName); source != packageRaw {
			if pgPkg == "" {
				return "", "", nil, source, "no_package"
			}
			return pgPkg, rawName, nil, source, ""
		}
		if ext, ok := a.catalog.ExtPkgMap[baseName]; ok {
			pkgName := ext.PackageName(pgVer)
			if pkgName == "" {
				return "", "", ext, packageExtensionAlias, "no_package"
			}
			return pkgName, ext.Name, ext, packageExtensionAlias, ""
		}
		if !opts.FallbackToRaw {
			return "", "", nil, packageRaw, "not_found"
		}
	}

	if opts.FallbackToRaw {
		return baseName, baseName, nil, packageRaw, ""
	}
	return "", "", nil, packageRaw, "not_found"
}

func applyPackageVersion(pkg, version string) string {
	if version == "" {
		return pkg
	}
	switch config.OSType {
	case config.DistroEL:
		return fmt.Sprintf("%s-%s", pkg, version)
	case config.DistroDEB:
		// APT package version pins are prefix matches so explicit user requests like
		// "postgis=3.5" can match Debian revisions such as "3.5-1.pgdg...".
		// This is only for user-provided version pins, not build tool package lists.
		return fmt.Sprintf("%s=%s*", pkg, version)
	default:
		return pkg
	}
}
