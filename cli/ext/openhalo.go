package ext

import (
	"fmt"
	"pig/internal/pgver"
	"regexp"
	"strings"

	"pig/internal/config"
)

// OpenHaloPackage is both the native package name and the build recipe.
const OpenHaloPackage = "openhalodb-19"

const openHaloMajor = 19

var numberedOpenHalo = regexp.MustCompile("^openhalo(db)?-?[0-9]+$")

// OpenHaloTarget recognizes kernel operands without treating source filenames as aliases.
func OpenHaloTarget(name string) (string, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "openhalo", "openhalodb", "openhalo-19", "openhalo19", OpenHaloPackage, "aux_mysql":
		return OpenHaloPackage, nil
	}
	if numberedOpenHalo.MatchString(name) {
		return "", fmt.Errorf("unsupported OpenHalo target %q, use openhalo-19", name)
	}
	return "", nil
}

func openHaloAvailableOn(osCode string) bool {
	return validOSCodes[osCode] && pgver.SupportsOS(osCode, openHaloMajor)
}

// ValidateOpenHaloPackages checks translated operands. Zero means the caller did not select a major.
func ValidateOpenHaloPackages(names []string, explicitPG int) error {
	for _, name := range names {
		if err := validateOpenHaloPackage(name, explicitPG); err != nil {
			return err
		}
	}
	return nil
}

func validateOpenHaloPackage(name string, explicitPG int) error {
	base, _, _ := strings.Cut(name, "=")
	target, err := OpenHaloTarget(base)
	if err != nil || target == "" {
		return err
	}
	if explicitPG != 0 && explicitPG != openHaloMajor {
		return fmt.Errorf("%s requires PostgreSQL %d, got %d", base, openHaloMajor, explicitPG)
	}
	if (config.OSType != config.DistroEL && config.OSType != config.DistroDEB) || !openHaloAvailableOn(config.OSCode) {
		return fmt.Errorf("%w on %s", unavailableInstallPackages{target}, config.OSCode)
	}
	return nil
}
