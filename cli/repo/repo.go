package repo

import (
	"cmp"
	_ "embed"
	"fmt"
	"pig/internal/config"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/sirupsen/logrus"
)

// DefaultAdminIP is the repository host used when --admin-ip is omitted.
const DefaultAdminIP = "127.0.0.1"

// Repository represents a package repository configuration
type Repository struct {
	Name        string            `yaml:"name"`
	Description string            `yaml:"description"`
	Module      string            `yaml:"module"`
	Releases    []int             `yaml:"releases"`
	Arch        []string          `yaml:"arch"`
	BaseURL     map[string]string `yaml:"baseurl"`
	Key         string            `yaml:"key,omitempty"`
	Meta        map[string]string `yaml:"meta"`
	Minor       bool              `yaml:"minor"` // if true, use full version (e.g. 9.6) instead of major (e.g. 9) in $releasever
	Distro      string            `yaml:"-"`     // el|deb

	signingKeys   []signingKey
	signingKeyErr error // Report a binding error when the repository is selected.
}

// InferOS infers the OS type from the repository releases fields and base URL
func (r *Repository) InferOS() string {
	if len(r.Releases) == 0 {
		return ""
	}

	for _, rel := range r.Releases {
		switch rel {
		case 11, 12, 13, 20, 22, 24, 26:
			return config.DistroDEB
		case 7, 8, 9, 10:
			return config.DistroEL
		}
	}

	// Infer from base URL if releases do not provide enough information
	for _, url := range r.BaseURL {
		if distro := inferOSFromURL(url); distro != "" {
			return distro
		}
	}
	return ""
}

func inferOSFromURL(url string) string {
	u := strings.ToLower(url)
	if strings.Contains(u, "debian") || strings.Contains(u, "ubuntu") || strings.Contains(u, "/deb/") || strings.Contains(u, "/apt/") {
		return config.DistroDEB
	}
	if strings.Contains(u, "centos") || strings.Contains(u, "redhat") || strings.Contains(u, "fedora") || strings.Contains(u, "/yum/") || strings.Contains(u, "/rpm/") {
		return config.DistroEL
	}
	return ""
}

// GetBaseURL returns the base URL for given regions, tries one by one and falls back to default
func (r *Repository) GetBaseURL(regions ...string) string {
	for _, region := range regions {
		if url, ok := r.BaseURL[region]; ok {
			return url
		}
	}
	return r.BaseURL["default"]
}

// AvailableInCurrentOS checks if the repository is available for the current OS
func (r *Repository) AvailableInCurrentOS() bool {
	return r.Available(config.OSCode, config.OSArch)
}

// Available checks if the repository is available for a given distribution and architecture
func (r *Repository) Available(code string, arch string) bool {
	code = strings.ToLower(code)
	arch, _ = config.RPMArch(arch)
	if config.OSType == config.DistroMAC {
		return false
	}
	major := GetMajorVersionFromCode(code)
	if code != "" && (major == -1 || !slices.Contains(r.Releases, major)) {
		return false
	}
	if arch != "" && !slices.Contains(r.Arch, arch) {
		return false
	}
	return true
}

// releaseverTarget returns the value that should replace $releasever for RPM repos.
// This is required for:
// 1. EPEL repos on EL10+, where EPEL uses the 10z stream
// 2. PGDG repos on EL10+ or EL9.6+, where PGDG builds for minor versions
// 3. Repos with Minor=true explicitly set, which use the full OS version
func (r *Repository) releaseverTarget() (string, bool) {
	// Only applies to EL (RPM) systems
	if config.OSType != config.DistroEL {
		return "", false
	}

	repoName := strings.ToLower(r.Name)
	target := ""
	if config.OSMajor >= 10 && strings.HasPrefix(repoName, "epel") {
		target = config.OSVersion
		if target == "" {
			target = strconv.Itoa(config.OSMajor)
		}
		target += "z"
	}

	if strings.HasPrefix(repoName, "pgdg") {
		if config.OSMajor >= 10 {
			target = config.OSVersionFull
		} else if config.OSMajor == 9 {
			if majorMinor, ok := el9PGDGReleasever(config.OSVersionFull); ok {
				target = majorMinor
			}
		}
	}

	// Explicit minor flag takes precedence over repo-specific defaults.
	if r.Minor {
		target = config.OSVersionFull
	}
	return target, target != ""
}

func el9PGDGReleasever(version string) (string, bool) {
	parts := strings.Split(version, ".")
	if len(parts) < 2 {
		return "", false
	}
	major, err := strconv.Atoi(parts[0])
	if err != nil || major != 9 {
		return "", false
	}
	minor, err := strconv.Atoi(parts[1])
	if err != nil || minor < 6 {
		return "", false
	}
	return fmt.Sprintf("%d.%d", major, minor), true
}

// Content returns the repo file content for a given region
func (r *Repository) Content(region ...string) string {
	regionStr := "default"
	if len(region) > 0 {
		regionStr = region[0]
	}
	return r.content(regionStr, DefaultAdminIP)
}

func (r *Repository) content(region, adminIP string) string {
	if r.Distro == "" {
		return ""
	}
	baseURL := strings.ReplaceAll(r.GetBaseURL(region), "${admin_ip}", cmp.Or(adminIP, DefaultAdminIP))
	switch r.Distro {
	case config.DistroEL:
		logrus.Debugf("generate EL repo content for %s.%s", r.Name, r.Distro)
		rpmMeta := ""
		// Get sorted keys
		keys := make([]string, 0, len(r.Meta))
		for k := range r.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		// Add meta in sorted order
		for _, k := range keys {
			rpmMeta += fmt.Sprintf("%s=%s\n", k, r.Meta[k])
		}

		if target, ok := r.releaseverTarget(); ok {
			logrus.Debugf("substituting $releasever with %s for repo %s", target, r.Name)
			baseURL = strings.ReplaceAll(baseURL, "$releasever", target)
		}

		return fmt.Sprintf("[%s]\nname=%s\nbaseurl=%s\n%s", r.Name, r.Name, baseURL, rpmMeta)

	case config.DistroDEB:
		logrus.Debugf("generate DEB repo content for %s.%s", r.Name, r.Distro)
		// Get sorted keys
		keys := make([]string, 0, len(r.Meta))
		for k := range r.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)

		// Build meta string in sorted order
		debMeta := ""
		for _, k := range keys {
			debMeta += fmt.Sprintf("%s=%s ", k, r.Meta[k])
		}
		debMeta = strings.TrimSpace(debMeta)
		baseURL = strings.ReplaceAll(baseURL, "${distro_codename}", config.OSVersionCode)
		baseURL = strings.ReplaceAll(baseURL, "${distro_name}", config.OSVendor)
		if debMeta != "" {
			debMeta = "[" + debMeta + "] "
		}
		return fmt.Sprintf("# %s %s\ndeb %s%s", r.Name, r.Description, debMeta, baseURL)
	}
	return ""
}
