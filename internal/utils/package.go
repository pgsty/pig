package utils

import (
	"fmt"
	"pig/internal/config"
)

// LocalPackageUpgradeCommand returns a non-destructive package transaction for
// installing, upgrading, downgrading, or reinstalling one local package.
func LocalPackageUpgradeCommand(osType, packagePath string) ([]string, error) {
	switch osType {
	case config.DistroEL:
		return []string{"rpm", "-U", "--replacepkgs", "--oldpackage", packagePath}, nil
	case config.DistroDEB:
		return []string{"apt-get", "install", "-y", "--reinstall", "--allow-downgrades", packagePath}, nil
	default:
		return nil, fmt.Errorf("unsupported package type: %s", osType)
	}
}
