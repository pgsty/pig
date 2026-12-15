package build

import (
	"fmt"
	"pig/cli/ext"
	"pig/internal/config"
	"pig/internal/pgver"
	"strconv"
	"strings"
)

// ResolvePackage resolves user input to standard extension package
// Handles various input formats: extension name, package name, aliases
func ResolvePackage(input string) (*ext.Extension, error) {
	input = strings.TrimSpace(input)
	if input == "" {
		return nil, fmt.Errorf("empty package name")
	}
	catalog := ext.ActiveCatalog()
	if catalog == nil {
		return nil, fmt.Errorf("extension catalog is not initialized")
	}
	if e, ok := catalog.ExtNameMap[input]; ok {
		return e, nil
	}
	if e, ok := catalog.ExtPkgMap[input]; ok {
		return e, nil
	}
	return nil, fmt.Errorf("package '%s' not found in extension catalog", input)
}

// parsePgVersions parses comma-separated PG version string
func parsePgVersions(pgVersions string) ([]int, error) {
	return parseKernelPgVersions(pgVersions, "")
}

func parseKernelPgVersions(pgVersions, kernel string) ([]int, error) {
	if pgVersions == "" {
		return nil, nil
	}

	var versions []int
	seen := make(map[int]bool)

	for _, v := range strings.Split(pgVersions, ",") {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}

		ver, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("invalid PG version: %s", v)
		}

		// Validate installable PostgreSQL major versions, including beta targets.
		if !pgver.IsInstallable(ver) {
			return nil, fmt.Errorf("PG version %d is not supported (valid: %s)", ver, pgver.InstallableStringForOS(config.OSCode))
		}
		if config.OSType != config.DistroMAC && !pgver.SupportsKernelOS(config.OSCode, ver, kernel) {
			return nil, fmt.Errorf("PG version %d is not supported on %s (valid: %s)", ver, config.OSCode, pgver.InstallableStringForOS(config.OSCode))
		}

		if !seen[ver] {
			versions = append(versions, ver)
			seen[ver] = true
		}
	}
	if len(versions) == 0 {
		return nil, fmt.Errorf("invalid PG version: %s", pgVersions)
	}
	return versions, nil
}

// getElArch returns the system architecture alias used by EL
func getElArch() string {
	if rpmArch, ok := config.RPMArch(config.OSArch); ok {
		return rpmArch
	}
	return "x86_64"
}

// truncateLine truncates a line to specified length
func truncateLine(line string, maxLen int) string {
	if len(line) <= maxLen {
		return line
	}
	return line[:maxLen-3] + "..."
}

// BuildRepoModules resolves the repository module list for `pig build repo`,
// appending the beta repository module when requested without duplicating it.
func BuildRepoModules(args []string, includeBeta bool) []string {
	if !includeBeta {
		return args
	}
	modules := append([]string(nil), args...)
	if len(modules) == 0 {
		modules = []string{"all"}
	}
	if !moduleArgsContain(modules, "beta") {
		modules = append(modules, "beta")
	}
	return modules
}

func moduleArgsContain(args []string, target string) bool {
	for _, arg := range args {
		for _, part := range strings.Split(arg, ",") {
			if strings.TrimSpace(part) == target {
				return true
			}
		}
	}
	return false
}
