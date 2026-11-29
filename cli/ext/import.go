package ext

import (
	"errors"
	"fmt"
	"os/exec"
	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/internal/utils"
	"strings"
	"time"

	"github.com/sirupsen/logrus"
)

// ImportExtensionsResult returns a structured Result for the ext import command
func ImportExtensionsResult(pgVer int, names []string, importPath string) *output.Result {
	startTime := time.Now()

	if len(names) == 0 {
		return output.Fail(output.CodeExtensionInvalidArgs, "no extension names provided")
	}

	if err := ValidateOpenHaloPackages(names, 0); err != nil {
		return output.Fail(output.CodeExtensionInvalidArgs, err.Error())
	}

	if pgVer == 0 {
		logrus.Debugf("no PostgreSQL version specified, set target version to the default major version: %d", pgver.DefaultMajor)
		pgVer = pgver.DefaultMajor
	}

	if importPath == "" {
		importPath = "/www/pigsty"
	}

	if err := utils.Mkdir(importPath); err != nil {
		result := output.Fail(output.CodeExtensionImportFailed, fmt.Sprintf("failed to create import directory: %v", err))
		result.Data = &ImportResultData{
			PgVersion:  pgVer,
			OSCode:     config.OSCode,
			Arch:       config.OSArch,
			RepoDir:    importPath,
			Requested:  names,
			DurationMs: time.Since(startTime).Milliseconds(),
		}
		return result
	}

	// Check Catalog is initialized
	if Catalog == nil {
		result := output.Fail(output.CodeExtensionCatalogError, "extension catalog not initialized")
		result.Data = &ImportResultData{
			PgVersion:  pgVer,
			OSCode:     config.OSCode,
			Arch:       config.OSArch,
			RepoDir:    importPath,
			Requested:  names,
			DurationMs: time.Since(startTime).Milliseconds(),
		}
		return result
	}

	aliases := newPackageAliases(Catalog)
	if err := validateTool(); err != nil {
		result := output.Fail(output.CodeExtensionImportFailed, err.Error())
		result.Data = &ImportResultData{
			PgVersion:  pgVer,
			OSCode:     config.OSCode,
			Arch:       config.OSArch,
			RepoDir:    importPath,
			Requested:  names,
			DurationMs: time.Since(startTime).Milliseconds(),
		}
		return result
	}

	pkgNames, failed, emptyBad := resolveImportPackages(aliases, pgVer, names)
	if emptyBad != "" {
		return importInvalidExpansionResult(pgVer, importPath, names, emptyBad, startTime)
	}

	if len(pkgNames) == 0 {
		result := output.Fail(output.CodeExtensionNoPackage, "no packages to be downloaded")
		result.Data = &ImportResultData{
			PgVersion:  pgVer,
			OSCode:     config.OSCode,
			Arch:       config.OSArch,
			RepoDir:    importPath,
			Requested:  names,
			Failed:     failed,
			DurationMs: time.Since(startTime).Milliseconds(),
		}
		return result
	}

	var downloaded []string
	var downloadErr error
	switch config.OSType {
	case config.DistroEL:
		downloaded, downloadErr = DownloadRPM(pkgNames, importPath)
	case config.DistroDEB:
		downloaded, downloadErr = DownloadDEB(pkgNames, importPath)
	default:
		downloadErr = fmt.Errorf("unsupported package manager: %s on %s %s", config.OSType, config.OSVendor, config.OSCode)
	}

	durationMs := time.Since(startTime).Milliseconds()

	if downloadErr != nil {
		code := output.CodeExtensionImportFailed
		if errors.Is(downloadErr, ErrInvalidPackageName) {
			code = output.CodeExtensionInvalidArgs
		}
		result := output.Fail(code, downloadErr.Error())
		result.Data = &ImportResultData{
			PgVersion:  pgVer,
			OSCode:     config.OSCode,
			Arch:       config.OSArch,
			RepoDir:    importPath,
			Requested:  names,
			Packages:   pkgNames,
			PkgCount:   len(pkgNames),
			Failed:     failed,
			DurationMs: durationMs,
		}
		return result
	}

	data := &ImportResultData{
		PgVersion:  pgVer,
		OSCode:     config.OSCode,
		Arch:       config.OSArch,
		RepoDir:    importPath,
		Requested:  names,
		Packages:   pkgNames,
		PkgCount:   len(pkgNames),
		Downloaded: downloaded,
		Failed:     failed,
		DurationMs: durationMs,
	}

	if len(failed) > 0 {
		message := fmt.Sprintf("imported %d package(s), %d failed", len(pkgNames), len(failed))
		return output.Fail(output.CodeExtensionImportFailed, message).
			WithData(data).
			WithDetail(fmt.Sprintf("failed: %s", strings.Join(failed, ", ")))
	}

	message := fmt.Sprintf("Imported %d packages to %s", len(pkgNames), importPath)
	return output.OK(message, data)
}

func resolveImportPackages(aliases packageAliases, pgVer int, names []string) (pkgNames, failed []string, emptyBad string) {
	for _, name := range names {
		if target, _ := OpenHaloTarget(name); target != "" {
			pkgNames = append(pkgNames, target)
			continue
		}
		ext, ok := aliases.catalog.ExtNameMap[name]
		if !ok {
			ext, ok = aliases.catalog.ExtPkgMap[name]
		}
		if !ok {
			pgPkg, source := aliases.lookup(pgVer, name)
			if source == packageRaw {
				logrus.Debugf("cannot find '%s' in extension name or alias", name)
				failed = append(failed, name)
				continue
			}
			if pgPkg == "" {
				failed = append(failed, name)
				continue
			}
			expanded := ProcessPkgName(pgPkg, pgVer)
			if len(expanded) == 0 {
				return nil, nil, name
			}
			pkgNames = append(pkgNames, expanded...)
			continue
		}
		pkgName := ext.PackageName(pgVer)
		if pkgName == "" {
			logrus.Warnf("no package found for extension %s", ext.Name)
			failed = append(failed, name)
			continue
		}
		logrus.Debugf("translate extension %s to package name: %s", ext.Name, pkgName)
		expanded := ProcessPkgName(pkgName, pgVer)
		if len(expanded) == 0 {
			return nil, nil, name
		}
		pkgNames = append(pkgNames, expanded...)
	}
	return pkgNames, failed, ""
}

func importInvalidExpansionResult(pgVer int, importPath string, names []string, badName string, startTime time.Time) *output.Result {
	err := &invalidPackageNameError{msg: fmt.Sprintf("%s %q: resolved to an empty package list", ErrInvalidPackageName, badName)}
	result := output.Fail(output.CodeExtensionInvalidArgs, err.Error())
	result.Data = &ImportResultData{
		PgVersion:  pgVer,
		OSCode:     config.OSCode,
		Arch:       config.OSArch,
		RepoDir:    importPath,
		Requested:  names,
		Failed:     []string{badName},
		DurationMs: time.Since(startTime).Milliseconds(),
	}
	return result
}

// DownloadRPM downloads RPM packages and dependencies with dnf (repotrack on EL7).
func DownloadRPM(pkgNames []string, workDir string) ([]string, error) {
	if err := ValidatePackageNames(pkgNames); err != nil {
		return nil, err
	}
	osarch := config.OSArch
	if rpmArch, ok := config.RPMArch(osarch); ok {
		osarch = rpmArch + ",noarch"
	}

	downloadCmds := []string{"dnf", "download", "--resolve", "--alldeps", "--arch", osarch}
	if config.OSMajor == 7 {
		downloadCmds = []string{"repotrack", "--arch", osarch}
	}
	downloadCmds = append(downloadCmds, pkgNames...)
	logrus.Infof("download commands: %s", strings.Join(downloadCmds, " "))
	if err := utils.SudoCommandInDir(downloadCmds, workDir); err != nil {
		return nil, fmt.Errorf("failed to download packages: %w", err)
	} else {
		logrus.Infof("downloaded %s successfully", strings.Join(pkgNames, " "))
		logrus.Infof("consider using: pig repo create  to update repo meta")
	}
	return pkgNames, nil
}

// DownloadDEB downloads DEB packages with apt-get and apt-cache
func DownloadDEB(pkgNames []string, workDir string) ([]string, error) {
	if err := ValidatePackageNames(pkgNames); err != nil {
		return nil, err
	}

	// Step 1: Get dependencies one by one
	dependencySet := make(map[string][]string)

	// Iterate over pkgNames and call apt-cache depends to get the dependency list
	for _, pkg := range pkgNames {
		// Call apt-cache depends
		logrus.Debugf("getting dependencies for %s with: %s", pkg, strings.Join([]string{"apt-cache", "depends", "--recurse", "--no-recommends", "--no-suggests", "--no-conflicts", "--no-breaks", "--no-replaces", "--no-enhances", pkg}, " "))
		out, err := utils.ShellOutput(
			"apt-cache", "depends", "--recurse", "--no-recommends", "--no-suggests", "--no-conflicts", "--no-breaks", "--no-replaces", "--no-enhances", pkg,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to run apt-cache depends for %s: %w", pkg, err)
		}

		depList := parseAptDependsOutput(out)
		logrus.Debugf("resolve dependencies for %s: %s", pkg, strings.Join(depList, ", "))
		dependencySet[pkg] = depList
	}

	// Merge requested packages + dependencies into a large list and remove duplicates.
	// NOTE: apt-get download does not include dependencies automatically.
	candidates := mergeDEBCandidates(pkgNames, dependencySet)
	if err := ValidatePackageNames(candidates); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		logrus.Infof("no packages to download")
		return nil, nil
	}
	logrus.Infof("got %d packages & dependencies", len(candidates))

	downloadCmds := []string{"apt-get", "download"}
	downloadCmds = append(downloadCmds, candidates...)

	logrus.Infof("download commands: %s", strings.Join(downloadCmds, " "))
	if err := utils.SudoCommandInDir(downloadCmds, workDir); err != nil {
		return nil, fmt.Errorf("failed to download packages: %w", err)
	} else {
		logrus.Infof("downloaded %s successfully", strings.Join(candidates, " "))
		logrus.Infof("consider using: pig repo create  to update repo meta")
	}
	return candidates, nil
}

func mergeDEBCandidates(pkgNames []string, dependencySet map[string][]string) []string {
	if len(pkgNames) == 0 {
		return nil
	}

	seen := make(map[string]struct{})
	candidates := make([]string, 0, len(pkgNames))
	add := func(name string) {
		if name == "" {
			return
		}
		if _, ok := seen[name]; ok {
			return
		}
		seen[name] = struct{}{}
		candidates = append(candidates, name)
	}

	// Keep deterministic order: requested packages first.
	for _, pkg := range pkgNames {
		add(pkg)
	}
	// Then their dependencies, per-request order.
	for _, pkg := range pkgNames {
		for _, dep := range dependencySet[pkg] {
			add(dep)
		}
	}
	return candidates
}

func parseAptDependsOutput(out string) []string {
	lines := strings.Split(out, "\n")
	deps := make([]string, 0, len(lines))
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "|") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "|"))
		}
		if strings.HasPrefix(line, "<") {
			continue
		}
		if idx := strings.Index(line, ":"); idx != -1 {
			key := strings.TrimSpace(line[:idx])
			value := strings.TrimSpace(line[idx+1:])
			switch key {
			case "Depends", "PreDepends", "Recommends", "Suggests", "Conflicts", "Breaks", "Replaces", "Enhances":
				if value != "" && !strings.HasPrefix(value, "<") {
					deps = append(deps, value)
				}
			}
		}
	}
	return deps
}

// validateTool checks if the required tools are installed
func validateTool() error {
	switch config.OSType {
	case config.DistroEL:
		if config.OSMajor == 7 {
			if _, err := exec.LookPath("repotrack"); err != nil {
				return fmt.Errorf("repotrack not found, please install yum-utils: %w", err)
			}
			logrus.Debugf("repotrack (yum-utils) is installed")
			return nil
		}
		if _, err := exec.LookPath("dnf"); err != nil {
			return fmt.Errorf("dnf not found: %w", err)
		}
		logrus.Debugf("dnf is installed")
		return nil
	case config.DistroDEB:
		if _, err := exec.LookPath("apt-get"); err != nil {
			logrus.Warnf("apt-get is required to download deb package")
			return fmt.Errorf("apt-get not found: %w", err)
		} else {
			logrus.Debugf("apt-get is installed")
			return nil
		}
	default:
		return fmt.Errorf("unsupported package manager: %s on %s %s", config.OSType, config.OSVendor, config.OSCode)
	}
}
