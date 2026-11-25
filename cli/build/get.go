// Package build - source.go handles source code download for packages
package build

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/utils"
	"slices"
	"strings"

	"github.com/sirupsen/logrus"
)

// SpecialSourceMapping defines authoritative source bundles for packages that
// need manual overrides or supplemental source artifacts beyond catalog Source.
var cloudberrySourceBundle = []string{
	"apache-cloudberry-2.1.0-incubating-src.tar.gz",
	"psutil-5.7.0.tar.gz",
	"PyGreSQL-5.2.tar.gz",
	"PyYAML-5.4.1.tar.gz",
	"cloudberry-2.1.0-rpm-patches.tar.gz",
	"Cython-0.29.37.tar.gz",
	"apache-cloudberry-backup-2.1.0-incubating-src.tar.gz",
	"apache-cloudberry-pxf-2.1.0-incubating-src.tar.gz",
	"cloudberry-pxf-2.1.0-rpm-patches.tar.gz",
	"gradle-wrapper-6.8.2.jar",
	"gradle-wrapper-6.8.2.jar.sha256",
	"gradle-wrapper-8.5.jar",
	"gradle-wrapper-8.5.jar.sha256",
	"gradle-6.8.2-bin.zip",
	"gradle-8.5-bin.zip",
}

var cloudberryPXFSourceBundle = []string{
	"apache-cloudberry-pxf-2.1.0-incubating-src.tar.gz",
	"cloudberry-pxf-2.1.0-rpm-patches.tar.gz",
	"gradle-wrapper-6.8.2.jar",
	"gradle-wrapper-6.8.2.jar.sha256",
	"gradle-wrapper-8.5.jar",
	"gradle-wrapper-8.5.jar.sha256",
	"gradle-6.8.2-bin.zip",
	"gradle-8.5-bin.zip",
}

var SpecialSourceMapping = map[string][]string{
	"scws":              {"scws-1.2.3.tar.bz2"},
	"cloudberry":        cloudberrySourceBundle,
	"cloudberry-backup": {"apache-cloudberry-backup-2.1.0-incubating-src.tar.gz"},
	"cloudberry-pxf":    cloudberryPXFSourceBundle,
	"ivorysql":          {"ivorysql-5.4.tar.gz"},
	"babelfish":         {"babelfish-17-17.7-5.4.0.tar.gz"},
	"babelfish-17":      {"babelfish-17-17.7-5.4.0.tar.gz"},
	"babelfish-18":      {"babelfish-18-18.3-6.0.0.tar.gz"},
	"antlr4":            {"antlr4-cpp-runtime-4.13.2-source.zip"},
	"orioledb":          orioledbSources("postgres-patches18_1.tar.gz"),
	"orioledb-16":       orioledbSources("postgres-patches16_47.tar.gz"),
	"orioledb-17":       orioledbSources("postgres-patches17_20.tar.gz"),
	"orioledb-18":       orioledbSources("postgres-patches18_1.tar.gz"),
	"agensgraph":        {"agensgraph-2.17.0.tar.gz"},
	"polardb":           {"polardb-for-postgresql-17.10.1.0.tar.gz"},
	"polarstore":        {"polarstore-1.2.42-d0c5dc6.tar.gz"},
	"zlog":              {"zlog-1.2.18.tar.gz"},
	"pgedge":            pgedgeSources("postgresql-18.4.tar.gz"),
	"pgedge-15":         pgedgeSources("postgresql-15.18.tar.gz"),
	"pgedge-16":         pgedgeSources("postgresql-16.14.tar.gz"),
	"pgedge-17":         pgedgeSources("postgresql-17.10.tar.gz"),
	"pgedge-18":         pgedgeSources("postgresql-18.4.tar.gz"),
	"hunspell":          {"hunspell-1.0.tar.gz"},
	"libfq":             {"libfq-0.6.2.tar.gz"},
	"pdu":               {"pdu-3.0.25.12.tar.gz"},
	"pgdog":             {"pgdog-0.1.32.tar.gz"},
	"inchi":             {"inchi-1.07.3.tar.gz"},
	"graphblas":         {"graphblas-10.2.0.tar.gz"},
	"lagraph":           {"lagraph-1.2.1.tar.gz"},
	"rdkit": {
		"rdkit_202503.6.orig.tar.xz",
		"better-enums-0.11.3-enum.h",
		"rapidjson-1.1.0.tar.gz",
		"inchi-1.07.3.tar.gz",
	},
	"onesparse": {
		"onesparse-1.0.0.tar.gz",
		"graphblas-10.2.0.tar.gz",
		"lagraph-1.2.1.tar.gz",
	},

	// Multi-version PostgreSQL source packages
	"libpgfeutils": {
		"postgresql-15.20.tar.gz",
		"postgresql-16.16.tar.gz",
		"postgresql-17.12.tar.gz",
		"postgresql-18.7.tar.gz",
		"postgresql-19.0.tar.gz",
	},
}

func pgedgeSources(pgSource string) []string {
	return []string{
		pgSource,
		"spock-5.0.10.tar.gz",
		"lolor-1.2.2.tar.gz",
		"snowflake-2.5.0.tar.gz",
	}
}

func orioledbSources(pgPatchSource string) []string {
	return []string{
		pgPatchSource,
		"orioledb-beta16.tar.gz",
	}
}

// DownloadSource downloads source tarball for a single package
func DownloadSource(pkg string, force bool, mirror bool) error {
	if _, err := ext.OpenHaloTarget(pkg); err != nil {
		return err
	}
	logrus.Info(strings.Repeat("=", 58))
	logrus.Infof("[GET SOURCE] %s", pkg)
	logrus.Info(strings.Repeat("=", 58))

	// Ensure source directory exists
	srcDir := filepath.Join(config.HomeDir, "ext", "src")
	if err := os.MkdirAll(srcDir, 0755); err != nil {
		return fmt.Errorf("failed to create src directory: %v", err)
	}

	// Get source files for this package
	sources := getSourceFiles(pkg)
	if len(sources) == 0 {
		logrus.Infof("No source files for %s", pkg)
		return nil
	}

	// Prefer the requested base URL, but fallback to the other one to reduce flakiness
	// during mirror switching or CDN propagation.
	baseURLs := []string{config.RepoPigstyIO, config.RepoPigstyCC}
	if mirror {
		baseURLs = []string{config.RepoPigstyCC, config.RepoPigstyIO}
	}

	// Download each source file
	for _, src := range sources {
		if err := downloadFile(src, srcDir, force, baseURLs); err != nil {
			return err
		}
	}

	return nil
}

// DownloadSources processes multiple packages
func DownloadSources(packages []string, force bool, mirror bool) error {
	if len(packages) == 0 {
		return fmt.Errorf("no packages specified")
	}

	var names []string
	for _, pkg := range packages {
		target, err := ext.OpenHaloTarget(pkg)
		if err != nil {
			return err
		}
		if target != "" {
			if slices.Contains(names, target) {
				continue
			}
			pkg = target
		}
		names = append(names, pkg)
	}
	var failed []string
	for _, pkg := range names {
		if err := DownloadSource(pkg, force, mirror); err != nil {
			logrus.Errorf("Failed to download %s: %v", pkg, err)
			failed = append(failed, pkg)
			continue
		}
	}

	if len(failed) > 0 {
		return fmt.Errorf("%d of %d package(s) failed to download: %s", len(failed), len(names), strings.Join(failed, ", "))
	}
	return nil
}

// Get source files for a package
func getSourceFiles(pkg string) []string {
	if target, _ := ext.OpenHaloTarget(pkg); target != "" {
		return []string{"openhalodb-19.0.0.tar.gz"}
	}
	// 1. Prefer authoritative special bundles, even for extension packages, so
	// stale catalog Source entries can be overridden with the exact build set.
	if ext, err := ResolvePackage(pkg); err == nil {
		if special := getSpecialSources(pkg, ext.Name, ext.Pkg); len(special) > 0 {
			return special
		}
		if ext.Source != "" {
			return splitAndCleanSources(ext.Source)
		}
	}

	// 2. Check special mapping
	if special := getSpecialSources(pkg); len(special) > 0 {
		return special
	}

	// 3. Treat as filename
	return []string{pkg}
}

func getSpecialSources(keys ...string) []string {
	var sources []string
	seenKeys := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, seen := seenKeys[key]; seen {
			continue
		}
		seenKeys[key] = struct{}{}
		mapped, exists := SpecialSourceMapping[key]
		if !exists {
			continue
		}
		for _, item := range mapped {
			sources = append(sources, splitAndCleanSources(item)...)
		}
	}
	return dedupeSources(sources)
}

// splitAndCleanSources splits source field by whitespace and removes empty items.
func splitAndCleanSources(raw string) []string {
	parts := strings.Fields(raw)
	sources := make([]string, 0, len(parts))
	for _, part := range parts {
		if src := strings.TrimSpace(part); src != "" {
			sources = append(sources, src)
		}
	}
	return sources
}

func dedupeSources(sources []string) []string {
	if len(sources) <= 1 {
		return sources
	}
	result := make([]string, 0, len(sources))
	seen := make(map[string]struct{}, len(sources))
	for _, src := range sources {
		if _, exists := seen[src]; exists {
			continue
		}
		seen[src] = struct{}{}
		result = append(result, src)
	}
	return result
}

// Download a single file
func downloadFile(filename, dstDir string, force bool, baseURLs []string) error {
	dstPath, err := resolveSourceDestination(dstDir, filename)
	if err != nil {
		return err
	}

	// Check if exists
	if info, statErr := os.Lstat(dstPath); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("source destination is not a regular file: %s", dstPath)
		}
		if !force {
			logrus.Infof("Already exists: %s", dstPath)
			return nil
		}
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("failed to inspect source destination %s: %w", dstPath, statErr)
	}

	if len(baseURLs) == 0 {
		baseURLs = []string{config.RepoPigstyIO, config.RepoPigstyCC}
	}

	var lastErr error
	escapedFilename := url.PathEscape(filename)
	for _, baseURL := range baseURLs {
		sourceURL := fmt.Sprintf("%s/ext/src/%s", strings.TrimRight(baseURL, "/"), escapedFilename)
		logrus.Infof("Downloading from %s", sourceURL)
		if err := utils.DownloadFile(sourceURL, dstPath); err != nil {
			lastErr = err
			logrus.Debugf("download attempt failed: %s: %v", sourceURL, err)
			continue
		}
		logrus.Infof("Downloaded to %s", dstPath)
		return nil
	}

	return fmt.Errorf("failed to download %s from %s: %v", filename, strings.Join(baseURLs, ", "), lastErr)
}

func resolveSourceDestination(dstDir, filename string) (string, error) {
	if filename == "" || filename == "." || filename == ".." || strings.TrimSpace(filename) != filename {
		return "", fmt.Errorf("invalid source filename %q", filename)
	}
	if filepath.IsAbs(filename) || filepath.Base(filename) != filename ||
		strings.Contains(filename, "/") || strings.Contains(filename, `\`) || strings.ContainsRune(filename, 0) {
		return "", fmt.Errorf("invalid source filename %q: only a basename is allowed", filename)
	}

	absDir, err := filepath.Abs(dstDir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve source directory %s: %w", dstDir, err)
	}
	realDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return "", fmt.Errorf("failed to resolve source directory %s: %w", absDir, err)
	}
	realTarget := filepath.Join(realDir, filename)
	inside, err := utils.IsPathWithin(realDir, realTarget)
	if err != nil {
		return "", err
	}
	if !inside {
		return "", fmt.Errorf("source destination escapes %s: %s", realDir, filename)
	}
	return filepath.Join(absDir, filename), nil
}
