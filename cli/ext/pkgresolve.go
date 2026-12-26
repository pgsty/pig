package ext

import (
	"errors"
	"fmt"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"slices"
	"strconv"
	"strings"
)

// ErrInvalidPackageName marks a package operand that could be interpreted as a
// native package-manager flag or action modifier rather than a package name.
var ErrInvalidPackageName = errors.New("invalid package name")

type invalidPackageNameError struct {
	msg string
}

func (e *invalidPackageNameError) Error() string   { return e.msg }
func (e *invalidPackageNameError) Unwrap() error   { return ErrInvalidPackageName }
func (e *invalidPackageNameError) StatusCode() int { return output.CodeExtensionInvalidArgs }

// ValidatePackageNames rejects blank operands and operands whose trimmed form
// starts with '-' before they can be parsed as options by apt-get, dnf, yum,
// repotrack, or query tools.
func ValidatePackageNames(names []string) error {
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: package name must not be empty", ErrInvalidPackageName, raw)}
		}
		if strings.HasPrefix(trimmed, "-") {
			return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: package names must not start with '-'", ErrInvalidPackageName, trimmed)}
		}
	}
	return nil
}

// ValidateInstallPackageNames validates package operands for install/upgrade
// operations. In addition to rejecting blank and leading '-' operands, when apt
// is true it rejects trailing '-' because apt-get install interprets <pkg>- as
// package removal.
func ValidateInstallPackageNames(names []string, apt bool) error {
	if err := ValidatePackageNames(names); err != nil {
		return err
	}
	if !apt {
		return nil
	}
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if strings.HasSuffix(trimmed, "-") {
			return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: APT install package names must not end with '-' (use ext rm to remove packages)", ErrInvalidPackageName, trimmed)}
		}
	}
	return nil
}

// ValidateInstallRequests checks the package name in PIG's name=version syntax.
// The resolver expands a version prefix before the final native operand check.
func ValidateInstallRequests(names []string, apt bool) error {
	for _, raw := range names {
		name, _ := splitNameVersion(raw, true)
		if err := ValidateInstallPackageNames([]string{name}, apt); err != nil {
			return err
		}
	}
	return nil
}

// ValidateInstallResolution validates an install PackageResolveResult, rejecting
// operands that expanded to zero packages as well as invalid final package names.
func ValidateInstallResolution(resolved *PackageResolveResult, apt bool) error {
	if resolved != nil && len(resolved.EmptyExpansion) > 0 {
		return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: resolved to an empty package list", ErrInvalidPackageName, resolved.EmptyExpansion[0])}
	}
	if resolved == nil {
		return nil
	}
	if len(resolved.NoPackage) > 0 {
		return unavailableInstallPackages(resolved.NoPackage)
	}
	return ValidateInstallPackageNames(resolved.Packages, apt)
}

type unavailableInstallPackages []string

func (names unavailableInstallPackages) Error() string {
	return "no package available for: " + strings.Join(names, ", ")
}
func (unavailableInstallPackages) StatusCode() int { return output.CodeExtensionNoPackage }

// ValidateRemovePackageNames validates package operands for removal operations.
// When apt is true, it rejects trailing '+' (which apt-get remove interprets as
// install) and trailing '-' (which can diverge from exact protected-package rules).
func ValidateRemovePackageNames(names []string, apt bool) error {
	if err := ValidatePackageNames(names); err != nil {
		return err
	}
	if !apt {
		return nil
	}
	for _, raw := range names {
		trimmed := strings.TrimSpace(raw)
		if strings.HasSuffix(trimmed, "+") || strings.HasSuffix(trimmed, "-") {
			return &invalidPackageNameError{msg: fmt.Sprintf("%s %q: APT removal package names must not end with '+' or '-'", ErrInvalidPackageName, trimmed)}
		}
	}
	return nil
}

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
	ext      *Extension
	packages []string
}

// PackageResolveResult contains resolved package names and resolution metadata.
type PackageResolveResult struct {
	Packages       []string
	PackageOwner   map[string]string
	NotFound       []string
	NoPackage      []string
	EmptyExpansion []string
	resolved       []resolvedExt
	unresolved     []string
	requests       []packageRequest
}

type packageResolveOptions struct {
	EnableTranslation bool
	FallbackToRaw     bool
	ParseVersion      bool
}

func isPGTDEPackage(raw string) bool {
	name, _, _ := strings.Cut(raw, "=")
	name = strings.TrimSpace(name)
	return name == "pgtde" || name == "pg_tde"
}

func isBabelfishPackage(raw string) bool {
	name, _ := splitNameVersion(raw, true)
	if name == "babelfish" || name == "babelfishpg" {
		return true
	}
	if catalog := ActiveCatalog(); catalog != nil {
		e := catalog.ExtNameMap[name]
		return e != nil && e.Pkg == "babelfish"
	}
	return false
}

// Only implicit package selections are capped. Babelfish 19 is an alpha,
// even when a stable PostgreSQL 19 installation is already on PATH.
func implicitPackageMajor(major int, names []string) int {
	if !pgver.SupportsOS(config.OSCode, major) {
		major = pgver.DefaultForOS(config.OSCode)
	}
	if slices.ContainsFunc(names, isBabelfishPackage) {
		major = min(major, 18)
	}
	return major
}

// An all-kernel request has a fixed target even when PATH selects a
// different major. Mixed requests keep the original generic package target.
// Explicit version conflicts are checked by ProbePackageVersion first.
func packageMajor(major int, names []string) int {
	if len(names) > 0 && !slices.ContainsFunc(names, func(name string) bool {
		return fixedPG19Kernel(name) == ""
	}) {
		return 19
	}
	if major != 0 {
		return major
	}
	if slices.ContainsFunc(names, isMimusPackage) {
		return mimusMajor
	}
	major = implicitPackageMajor(pgver.DefaultMajor, names)
	for _, name := range names {
		if limit := kernelMajorLimit(name); limit != 0 {
			major = min(major, limit)
		}
	}
	return major
}

// These kernels have no PG 19 build. Keep their aliases on the last
// supported major on a fresh host, and reject newer selections.
func kernelMajorLimit(raw string) int {
	name, _ := splitNameVersion(raw, true)
	switch name {
	case "agens", "agensgraph", "orioledb", "orioledb-server":
		return 18
	case "polar", "polardb":
		return 17
	}
	return 0
}

func fixedPG19Kernel(raw string) string {
	if isMimusPackage(raw) {
		return "Mimus"
	}
	name, _ := splitNameVersion(raw, true)
	if target, _ := OpenHaloTarget(name); target != "" {
		return "OpenHalo"
	}
	return ""
}

func privatePG19AvailableOn(osCode string) bool {
	return validOSCodes[osCode] && pgver.SupportsOS(osCode, 19)
}

func validateKernelPackage(name string, major, explicitPG int) error {
	base, _ := splitNameVersion(name, true)
	switch base {
	case "ivorysql18", "ivorysql5", "ivorysql-5":
		return fmt.Errorf("retired IvorySQL alias %q, use ivorysql -v 18", base)
	case "ivorysql19":
		return fmt.Errorf("retired IvorySQL alias %q, use ivorysql -v 19", base)
	}
	if limit := kernelMajorLimit(name); limit != 0 && major > limit {
		return fmt.Errorf("%w for PostgreSQL %d", unavailableInstallPackages{name}, major)
	}
	if isMimusPackage(name) {
		if explicitPG != 0 && explicitPG != mimusMajor {
			return fmt.Errorf("%s requires PostgreSQL %d, got %d", name, mimusMajor, explicitPG)
		}
		if !mimusAvailableOn(config.OSCode) || (config.OSType != config.DistroEL && config.OSType != config.DistroDEB) {
			return fmt.Errorf("%w on %s/%s", unavailableInstallPackages{name}, config.OSCode, config.OSArch)
		}
		return nil
	}
	if !isPGTDEPackage(name) {
		return validateOpenHaloPackage(name, explicitPG)
	}
	if major != 18 && major != 19 {
		return fmt.Errorf("pgtde supports PostgreSQL 18 and 19, got %d", major)
	}
	target := fmt.Sprintf("pgtde-%d", major)
	if !validOSCodes[config.OSCode] || (config.OSType != config.DistroEL && config.OSType != config.DistroDEB) {
		return fmt.Errorf("%w on %s", unavailableInstallPackages{target}, config.OSCode)
	}
	if !pgver.SupportsOS(config.OSCode, major) {
		return fmt.Errorf("%w on %s, use -v 18", unavailableInstallPackages{target}, config.OSCode)
	}
	return nil
}

func ivorySQLGroup(osCode string, major int) string {
	if major < 15 || major > 19 || !pgver.SupportsKernelOS(osCode, major, "ivorysql") {
		return ""
	}
	// The EL 8 repository ships the standalone PG 19 kernel only.
	if major >= 18 && !(osCode == "el8" && major == 19) {
		return fmt.Sprintf("ivorysql-%d ivorysql-%d-contrib", major, major)
	}
	return fmt.Sprintf("ivorysql-%d", major)
}

// A versioned alias with no package on this OS stays recognized as unavailable.
func platformPackagePattern(pattern, osCode string, major int) string {
	if major == 0 || !strings.Contains(pattern, "$v") {
		return pattern
	}
	if !pgver.SupportsOS(osCode, major) {
		return ""
	}
	return strings.ReplaceAll(pattern, "$v", strconv.Itoa(major))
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
		pgVer = packageMajor(pgVer, names)
		for _, raw := range names {
			if err := validateKernelPackage(raw, pgVer, 0); err != nil {
				res.NoPackage = append(res.NoPackage, raw)
				res.unresolved = append(res.unresolved, raw)
			}
		}
		if len(res.NoPackage) > 0 {
			return res
		}
		catalog := ActiveCatalog()
		if catalog != nil {
			aliases = newPackageAliases(catalog)
		}
	}

	for _, raw := range names {
		name, version := splitNameVersion(raw, opts.ParseVersion)
		if target, _ := OpenHaloTarget(name); opts.EnableTranslation && target != "" {
			name = strings.ToLower(name)
		}
		pkgPattern, owner, ext, source, reason := aliases.resolvePackagePattern(pgVer, raw, name, opts)
		request := packageRequest{input: raw, source: source, ext: ext}
		if source == packageExplicitAlias || source == packageCategoryAlias {
			request.alias = name
		}
		request.packages = expandRequestPackages(opts.EnableTranslation, pkgPattern, version, pgVer)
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
		if len(request.packages) == 0 {
			res.EmptyExpansion = append(res.EmptyExpansion, raw)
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

func expandRequestPackages(enableTranslation bool, pkgPattern, version string, pgVer int) []string {
	if !enableTranslation {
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
	if parse {
		if name, version, ok := strings.Cut(raw, "="); ok && !strings.Contains(version, "=") {
			return strings.TrimSpace(name), strings.TrimSpace(version)
		}
	}
	return strings.TrimSpace(raw), ""
}

// Explicit requests accept Pigsty's conventional alias for a distribution
// packaged only on the other family. Keep category selection and catalog
// availability independent of these names.
func (e *Extension) explicitPackageName(pgVer int) string {
	// A package pattern alone does not imply a build for every stable major.
	// Use the distro's declared versions, independently of category visibility.
	if pgver.IsActive(pgVer) {
		versions := e.RpmPg
		if config.OSType == config.DistroDEB {
			versions = e.DebPg
		}
		if len(versions) != 0 && !slices.Contains(versions, strconv.Itoa(pgVer)) {
			return ""
		}
	}
	if name := e.PackageName(pgVer); name != "" {
		return name
	}
	if !e.Lead || e.Pkg == "" || e.Contrib || slices.Contains(e.Tags, "fork") {
		return ""
	}
	switch {
	case config.OSType == config.DistroEL && e.RpmPkg == "" && e.DebPkg != "":
		return platformPackagePattern(e.Pkg+"_$v", config.OSCode, pgVer)
	case config.OSType == config.DistroDEB && e.DebPkg == "" && e.RpmPkg != "":
		return platformPackagePattern("postgresql-$v-"+strings.ReplaceAll(e.Pkg, "_", "-"), config.OSCode, pgVer)
	}
	return ""
}

func (a *packageAliases) resolvePackagePattern(pgVer int, rawName, baseName string, opts packageResolveOptions) (pkgPattern string, owner string, ext *Extension, source packageSource, reason string) {
	if a.catalog != nil {
		if baseName == OpenHaloPackage || isMimusRuntimePackage(baseName) {
			return baseName, baseName, nil, packageRaw, ""
		}
		if baseName == "aux_mysql" {
			return OpenHaloPackage, baseName, a.catalog.ExtNameMap[baseName], packageExtension, ""
		}

		if ext, ok := a.catalog.ExtNameMap[baseName]; ok {
			pkgName := ext.explicitPackageName(pgVer)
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
			pkgName := ext.explicitPackageName(pgVer)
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
