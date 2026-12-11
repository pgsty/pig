package ext

import (
	"slices"
	"strings"

	"pig/internal/config"
)

const mimusKernelPackages = "mimus-19 mimus-19-contrib"

// Native packages install under /usr/mimus-19, alongside the kernel's contrib bundle.
const mimusExtensionPackages = "mimus-19-pgtde mimus-19-mysql mimus-19-babelfish mimus-19-spock " +
	"mimus-19-documentdb mimus-19-postgis mimus-19-anon mimus-19-vchord " +
	"mimus-19-vector mimus-19-wal2json mimus-19-cron mimus-19-lolor " +
	"mimus-19-snowflake mimus-19-pgaudit mimus-19-pg-stat-monitor mimus-19-set-user mimus-19-credcheck"

func mimusAvailableOn(osCode string) bool {
	_, archOK := config.NormalizeArch(config.OSArch)
	return archOK && privatePG19AvailableOn(osCode)
}

func isMimusPackage(raw string) bool {
	name, _ := splitNameVersion(raw, true)
	return name == "mimus" || name == "mimus-extra" || isMimusRuntimePackage(name)
}

func isMimusRuntimePackage(name string) bool {
	return strings.HasPrefix(name, "mimus-19") && slices.Contains(strings.Fields(mimusKernelPackages+" "+mimusExtensionPackages), name)
}
