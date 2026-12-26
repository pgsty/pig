// Package build - deps.go handles build dependency installation
package build

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/pgver"
	"pig/internal/utils"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"
)

var debDependencyAvailable = debPackageAvailable

// InstallDeps installs build dependencies for a single package
func InstallDeps(pkg string, pgVersion string) error {
	pkg, err := resolveBuildTarget(pkg, pgVersion)
	if err != nil {
		return err
	}
	if _, major := kernelRecipe(pkg); major > 0 {
		pgVersion = strconv.Itoa(major)
	}
	logrus.Info(strings.Repeat("=", 58))
	if pgVersion != "" {
		logrus.Infof("[DEPENDENCE] %s (PG%s)", pkg, pgVersion)
	} else {
		logrus.Infof("[DEPENDENCE] %s", pkg)
	}
	logrus.Info(strings.Repeat("=", 58))

	switch config.OSType {
	case config.DistroEL:
		return installRpmDep(pkg, pgVersion)
	case config.DistroDEB:
		return installDebDep(pkg, pgVersion)
	default:
		return fmt.Errorf("unsupported OS type: %s", config.OSType)
	}
}

// InstallDepsList processes multiple packages
func InstallDepsList(packages []string, pgVersionsStr string) error {
	if len(packages) == 0 {
		return fmt.Errorf("no packages specified")
	}
	targets, err := resolveBuildTargets(packages, pgVersionsStr)
	if err != nil {
		return err
	}

	var failed []string
	for _, pkg := range targets {
		// Check if package is an extension
		_, err := ResolvePackage(pkg)
		isExtension := err == nil

		if isExtension && strings.TrimSpace(pgVersionsStr) != "" {
			versions, err := parsePgVersions(pgVersionsStr)
			if err != nil {
				return err
			}
			pgVersions := intVersionsToStrings(versions)
			// For extensions with specified PG versions, install deps for each version
			for _, pgVer := range pgVersions {
				logrus.Infof("Installing deps for extension %s (PG%s)", pkg, pgVer)
				if err := InstallDeps(pkg, pgVer); err != nil {
					logrus.Warnf("Dependency warning for %s (PG%s): %v", pkg, pgVer, err)
					failed = append(failed, fmt.Sprintf("%s(PG%s)", pkg, pgVer))
					// Continue with next version
				}
			}
		} else {
			if err := InstallDeps(pkg, ""); err != nil {
				logrus.Warnf("Dependency warning for %s: %v", pkg, err)
				failed = append(failed, pkg)
			}
		}
	}

	if len(failed) > 0 {
		logrus.Warnf("[DEPENDENCE] %d dependency installation warning(s): %s", len(failed), strings.Join(failed, ", "))
		return fmt.Errorf("dependency installation failed for %d target(s): %s", len(failed), strings.Join(failed, ", "))
	}

	return nil
}

// Install RPM build dependency for single package
func installRpmDep(pkg string, pgVersion string) error {
	specsDir := filepath.Join(config.HomeDir, "rpmbuild", "SPECS")
	if _, err := os.Stat(specsDir); os.IsNotExist(err) {
		return fmt.Errorf("specs directory not found: run 'pig build spec' first")
	}

	// Determine package name and PG version
	var pkgName string
	var pgVer string
	reqPgVer := strings.TrimSpace(pgVersion)
	var extPkg bool

	pkgName, pgVer, extPkg = resolveRPMBuildSpecAndPG(pkg, reqPgVer)

	specFile := filepath.Join(specsDir, pkgName+".spec")
	if _, err := os.Stat(specFile); os.IsNotExist(err) {
		return fmt.Errorf("spec file not found for %s: %s", pkgName, specFile)
	}

	if pgVer == "" {
		// Prefer user-provided PG major when available.
		if reqPgVer != "" {
			pgVer = reqPgVer
		} else {
			if e, err := ResolvePackage(pkg); err == nil && len(e.RpmPg) > 0 {
				return fmt.Errorf("[FAIL] %s has no compatible PostgreSQL version on %s (declared rpm_pg: %s)",
					pkgName, config.OSCode, strings.Join(e.RpmPg, ","))
			}
			if inferred := inferRPMPGMajorFromSpec(specFile); inferred != "" {
				pgVer = inferred
			}
		}
	}
	if pgVer == "" {
		// Last-resort fallback for specs without pgmajorversion macro.
		pgVer = strconv.Itoa(pgver.DefaultForOS(config.OSCode))
		if extPkg {
			logrus.Warnf("unable to infer PG major for %s, fallback to PG%s", pkgName, pgVer)
		}
	}

	// Install dependencies
	logrus.Infof("install deps for %s (PG%s)", pkgName, pgVer)
	pkgMgr := config.PackageManagerCmd()
	if pkgMgr == "" {
		pkgMgr = "dnf"
	}
	cmd := []string{pkgMgr, "builddep", "-y", "--define", fmt.Sprintf("pgmajorversion %s", pgVer), specFile}

	if err := utils.SudoCommand(cmd); err != nil {
		return fmt.Errorf("[FAIL] %s build dep missing: %v", pkgName, err)
	}

	logrus.Infof("[DONE] %s build dep complete", pkgName)
	return nil
}

func resolveRPMBuildSpecAndPG(pkg string, reqPgVer string) (string, string, bool) {
	reqPgVer = strings.TrimSpace(reqPgVer)
	if target, _ := ext.OpenHaloTarget(pkg); target != "" {
		return target, "19", false
	}
	if base, major := kernelRecipe(pkg); base == "ivorysql-contrib" {
		pgVer := reqPgVer
		if pgVer == "" {
			if major == 0 {
				major = defaultKernelRecipeMajor(base)
			}
			pgVer = strconv.Itoa(major)
		}
		return base, pgVer, false
	}

	if ext, err := ResolvePackage(pkg); err == nil {
		pkgName := ext.Pkg
		if shouldUseMakeForKernelPackage(pkg, ext) {
			if kernel := strings.TrimSpace(ext.GetExtraString("kernel")); kernel != "" {
				pkgName = kernel
			}
		}

		pgVer := reqPgVer
		if pgVer == "" && len(ext.RpmPg) > 0 {
			// Use extension's first OS-compatible declared RPM PG version.
			pgVer = selectRPMBuildPGVersion(ext.RpmPg, config.OSCode)
		}
		return pkgName, pgVer, true
	}

	if basePkg, pgMajor, ok := splitPGMajorSuffix(pkg); ok {
		if reqPgVer != "" {
			pgMajor = reqPgVer
		}
		return basePkg, pgMajor, false
	}

	return pkg, reqPgVer, false
}

func selectRPMBuildPGVersion(rpmPg []string, osCode string) string {
	var fallback string
	for _, raw := range rpmPg {
		verStr := strings.TrimSpace(raw)
		ver, err := strconv.Atoi(verStr)
		if err != nil || !pgver.SupportsOS(osCode, ver) {
			continue
		}
		if pgver.IsInstallable(ver) {
			return verStr
		}
		if fallback == "" {
			fallback = verStr
		}
	}
	return fallback
}

func inferRPMPGMajorFromSpec(specFile string) string {
	content, err := os.ReadFile(specFile)
	if err != nil {
		return ""
	}

	for _, line := range strings.Split(string(content), "\n") {
		trimmed := strings.TrimSpace(line)
		if !(strings.HasPrefix(trimmed, "%global pgmajorversion ") || strings.HasPrefix(trimmed, "%define pgmajorversion ")) {
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) < 3 {
			continue
		}
		if v := leadingDigits(fields[2]); v != "" {
			return v
		}
	}
	return ""
}

// Install DEB build dependency for single package
func installDebDep(pkg string, pgVersion string) error {
	debDir := filepath.Join(config.HomeDir, "debbuild")
	if _, err := os.Stat(debDir); os.IsNotExist(err) {
		return fmt.Errorf("debbuild directory not found: run 'pig build spec' first")
	}

	recipe := resolveDebBuildRecipe(pkg)

	// Convert package name
	controlFile := filepath.Join(debDir, recipe, "debian", "control.in")
	if _, err := os.Stat(controlFile); os.IsNotExist(err) {
		controlFile = filepath.Join(debDir, recipe, "debian", "control")
		if _, err := os.Stat(controlFile); os.IsNotExist(err) {
			return fmt.Errorf("control file not found for %s: %s", recipe, controlFile)
		}
	}

	// Extract and install dependencies
	content, err := os.ReadFile(controlFile)
	if err != nil {
		return fmt.Errorf("failed to read control file: %v", err)
	}

	deps := parseDebBuildDepends(string(content), pgVersion)
	pgVers, err := resolveDebPGVersionsForDeps(pkg, pgVersion, deps)
	if err != nil {
		return err
	}
	deps = expandDebPGVersionDeps(deps, pgVers)

	if len(deps) == 0 {
		logrus.Warnf("no deb build dependencies parsed for %s", pkg)
		logrus.Infof("[DONE] %s build dep complete", pkg)
		return nil
	}

	logrus.Infof("install deps for %s dependencies", pkg)
	cmd := append([]string{"apt", "install", "-y"}, deps...)

	if err := utils.SudoCommand(cmd); err != nil {
		return fmt.Errorf("[FAIL] %s build dep missing: %v", pkg, err)
	}

	logrus.Infof("[DONE] %s build dep complete", pkg)
	return nil
}

func resolveDebBuildRecipe(pkg string) string {
	if target, _ := ext.OpenHaloTarget(pkg); target != "" {
		return target
	}
	if base, _ := kernelRecipe(pkg); base != "" {
		return base
	}
	if ext, err := ResolvePackage(pkg); err == nil {
		return resolveMakeBuildTarget(pkg, ext)
	}
	return pkg
}

func parseDebBuildDepends(controlContent string, pgVersion string) []string {
	buildDependsFields := []string{
		"Build-Depends",
		"Build-Depends-Arch",
		"Build-Depends-Indep",
	}
	seen := make(map[string]struct{})
	var deps []string

	for _, field := range buildDependsFields {
		buildDepends := extractDebField(controlContent, field)
		if buildDepends == "" {
			continue
		}
		for _, entry := range strings.Split(buildDepends, ",") {
			dep := normalizeDebDependencyEntry(entry, pgVersion)
			if dep == "" {
				continue
			}
			if dep == "postgresql-all" || dep == "debhelper-compat" {
				continue
			}
			if _, ok := seen[dep]; ok {
				continue
			}
			seen[dep] = struct{}{}
			deps = append(deps, dep)
		}
	}

	return deps
}

func resolveDebPGVersionsForDeps(pkg string, pgVersion string, deps []string) ([]string, error) {
	if !containsPGVersionPlaceholder(deps) {
		return nil, nil
	}
	if strings.TrimSpace(pgVersion) != "" {
		return []string{strings.TrimSpace(pgVersion)}, nil
	}

	if e, err := ResolvePackage(pkg); err == nil {
		installed := intVersionsToStrings(detectInstalledPGVersionsInDir(debianPgLibDir))
		if len(e.DebPg) > 0 {
			declared := filterCompatibleBuildPGStrings(e.DebPg, config.OSCode)
			if len(declared) == 0 {
				return nil, fmt.Errorf("[FAIL] %s build dep missing: no compatible PostgreSQL version on %s (declared deb_pg: %s)",
					pkg, config.OSCode, strings.Join(e.DebPg, ","))
			}
			if len(installed) > 0 {
				if inter := intersectStringSets(installed, declared); len(inter) > 0 {
					return inter, nil
				}
			}
			return declared, nil
		}
		if len(installed) > 0 {
			return dedupeStrings(installed), nil
		}
		if declared := filterCompatibleBuildPGStrings(e.PgVer, config.OSCode); len(declared) > 0 {
			return declared, nil
		}
	} else {
		installed := detectInstalledPGVersionsInDir(debianPgLibDir)
		if len(installed) > 0 {
			return intVersionsToStrings(installed), nil
		}
	}

	return nil, fmt.Errorf("[FAIL] %s build dep missing: PGVERSION placeholder exists but no PG version can be resolved (use --pg <major>)", pkg)
}

func filterCompatibleBuildPGStrings(versions []string, osCode string) []string {
	var installable []string
	var legacy []string
	seen := make(map[string]struct{}, len(versions))
	for _, raw := range versions {
		verStr := strings.TrimSpace(raw)
		ver, err := strconv.Atoi(verStr)
		if err != nil || !pgver.SupportsOS(osCode, ver) {
			continue
		}
		if _, ok := seen[verStr]; ok {
			continue
		}
		seen[verStr] = struct{}{}
		if pgver.IsInstallable(ver) {
			installable = append(installable, verStr)
		} else {
			legacy = append(legacy, verStr)
		}
	}
	if len(installable) > 0 {
		return installable
	}
	return legacy
}

func containsPGVersionPlaceholder(deps []string) bool {
	for _, dep := range deps {
		if strings.Contains(dep, "PGVERSION") {
			return true
		}
	}
	return false
}

func expandDebPGVersionDeps(deps []string, pgVersions []string) []string {
	if !containsPGVersionPlaceholder(deps) || len(pgVersions) == 0 {
		return dedupeStrings(deps)
	}
	var expanded []string
	for _, dep := range deps {
		if strings.Contains(dep, "PGVERSION") {
			for _, v := range pgVersions {
				v = strings.TrimSpace(v)
				if v == "" {
					continue
				}
				expanded = append(expanded, strings.ReplaceAll(dep, "PGVERSION", v))
			}
			continue
		}
		expanded = append(expanded, dep)
	}
	return dedupeStrings(expanded)
}

func intVersionsToStrings(versions []int) []string {
	out := make([]string, 0, len(versions))
	for _, v := range versions {
		out = append(out, fmt.Sprintf("%d", v))
	}
	return out
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]struct{})
	out := make([]string, 0, len(items))
	for _, item := range items {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

func intersectStringSets(a []string, b []string) []string {
	bSet := make(map[string]struct{}, len(b))
	for _, v := range b {
		v = strings.TrimSpace(v)
		if v != "" {
			bSet[v] = struct{}{}
		}
	}

	var out []string
	seen := make(map[string]struct{})
	for _, v := range a {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := bSet[v]; !ok {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func extractDebField(content string, field string) string {
	fieldPrefix := field + ":"
	lines := strings.Split(content, "\n")
	var value strings.Builder
	capturing := false

	for _, line := range lines {
		if !capturing {
			if strings.HasPrefix(line, fieldPrefix) {
				capturing = true
				head := strings.TrimSpace(strings.TrimPrefix(line, fieldPrefix))
				if head != "" {
					value.WriteString(head)
				}
			}
			continue
		}

		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			break
		}

		if strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			if value.Len() > 0 {
				value.WriteString(" ")
			}
			value.WriteString(trimmed)
			continue
		}

		break
	}

	return value.String()
}

func normalizeDebDependencyEntry(entry string, pgVersion string) string {
	dep := strings.TrimSpace(entry)
	if dep == "" {
		return ""
	}

	// Drop version constraints, architecture qualifiers and build profiles.
	dep = stripDelimitedSegments(dep, '(', ')')
	dep = stripDelimitedSegments(dep, '[', ']')
	dep = stripDelimitedSegments(dep, '<', '>')

	candidates := normalizeDebDependencyCandidates(dep, pgVersion)
	if len(candidates) == 0 {
		return ""
	}
	if len(candidates) > 1 {
		for _, candidate := range candidates {
			if debDependencyAvailable(candidate) {
				return candidate
			}
		}
	}
	return candidates[0]
}

func normalizeDebDependencyCandidates(entry string, pgVersion string) []string {
	rawCandidates := strings.Split(entry, "|")
	candidates := make([]string, 0, len(rawCandidates))
	for _, dep := range rawCandidates {
		dep = strings.TrimSpace(strings.Join(strings.Fields(dep), " "))
		if dep == "" {
			continue
		}

		// Keep package atom only.
		if idx := strings.Index(dep, " "); idx >= 0 {
			dep = dep[:idx]
		}

		if strings.HasPrefix(dep, "${") {
			continue
		}

		// Kernel control templates use @PG_MAJOR@ for the same placeholder.
		dep = strings.ReplaceAll(dep, "@PG_MAJOR@", "PGVERSION")
		if pgVersion != "" {
			dep = strings.ReplaceAll(dep, "PGVERSION", pgVersion)
		}
		candidates = append(candidates, dep)
	}
	return candidates
}

func debPackageAvailable(pkg string) bool {
	if pkg == "" || strings.Contains(pkg, "PGVERSION") {
		return false
	}
	aptCache, err := exec.LookPath("apt-cache")
	if err != nil {
		return false
	}
	output, err := exec.Command(aptCache, "policy", pkg).Output()
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(output), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "Candidate:") {
			continue
		}
		candidate := strings.TrimSpace(strings.TrimPrefix(line, "Candidate:"))
		return candidate != "" && candidate != "(none)"
	}
	return false
}

func leadingDigits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		b.WriteRune(r)
	}
	return b.String()
}

func stripDelimitedSegments(input string, open rune, close rune) string {
	var b strings.Builder
	depth := 0
	for _, r := range input {
		switch {
		case r == open:
			depth++
		case r == close && depth > 0:
			depth--
		case depth == 0:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}
