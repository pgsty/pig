package ext

import (
	"slices"
	"strings"

	"pig/internal/config"
)

const mimusMajor = 19
const mimusKernelPackages = "mimus-$v mimus-$v-contrib"

const mimusExtensionPackages = "mimus-$v-pgtde mimus-$v-mysql mimus-$v-babelfish mimus-$v-spock " +
	"mimus-$v-documentdb mimus-$v-postgis mimus-$v-anon mimus-$v-vchord " +
	"mimus-$v-vector mimus-$v-wal2json mimus-$v-cron mimus-$v-lolor " +
	"mimus-$v-snowflake mimus-$v-pgaudit mimus-$v-pg-stat-monitor mimus-$v-set-user mimus-$v-credcheck"

// Only exact native package names may select the Mimus default major.
var mimusRuntimePackages = ProcessPkgName(mimusKernelPackages+" "+mimusExtensionPackages, mimusMajor)

func mimusAvailableOn(osCode string) bool {
	_, archOK := config.NormalizeArch(config.OSArch)
	return archOK && privatePG19AvailableOn(osCode)
}

func isMimusPackage(raw string) bool {
	name, _ := splitNameVersion(raw, true)
	return name == "mimus" || name == "mimus-extra" || isMimusRuntimePackage(name)
}

func isMimusRuntimePackage(name string) bool {
	return strings.HasPrefix(name, "mimus-") && slices.Contains(mimusRuntimePackages, name)
}
