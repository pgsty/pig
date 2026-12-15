package repo

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode"

	"pig/internal/config"
	"pig/internal/utils"

	"go.yaml.in/yaml/v4"
)

//go:embed assets/keys.json assets/keys/*.asc
var keyAssets embed.FS

// The source URLs and primary fingerprints in the same registry are used by
// bin/repo-keys.py at release time. Hosts only use the embedded public bytes.
type signingKey struct {
	ID       string
	Group    string
	Arch     string
	Releases []int
	System   string
}

var readSigningKeys = sync.OnceValues(func() ([]signingKey, error) {
	data, err := keyAssets.ReadFile("assets/keys.json")
	if err != nil {
		return nil, err
	}
	var keys []signingKey
	err = json.Unmarshal(data, &keys)
	return keys, err
})

var keyRoot = "/"

func (key signingKey) matches(group, arch string, major int) bool {
	name := key.Group
	if name == "" {
		name = key.ID
	}
	return name == group && (key.Arch == "" || key.Arch == arch) &&
		(len(key.Releases) == 0 || slices.Contains(key.Releases, major))
}

func (key signingKey) path(distro string) string {
	if key.System != "" {
		path := filepath.Join(keyRoot, key.System)
		if key.ID == "debian" {
			// New debian-archive-keyring packages install .pgp; older ones use .gpg.
			pgp := strings.TrimSuffix(path, ".gpg") + ".pgp"
			if _, err := os.Stat(path); sameArchiveKey(path, pgp) || os.IsNotExist(err) && utils.IsRegularFileNoFollow(pgp) {
				return pgp
			}
		}
		return path
	}
	dir := "/etc/apt/keyrings/pig"
	if distro == config.DistroEL {
		dir = "/etc/pki/rpm-gpg/pig"
	}
	return filepath.Join(keyRoot, dir, key.ID+".asc")
}

func (m *Manager) bindSigningKeys(r *Repository, keys []signingKey) error {
	if r.Key == "" {
		if r.Distro == config.DistroDEB && r.Meta["signed-by"] != "" {
			refs, err := parseAPTSignedByRefs(r.Meta["signed-by"])
			if err != nil {
				return fmt.Errorf("repository %q: %w", r.Name, err)
			}
			r.Meta["signed-by"] = strings.Join(refs, ",")
		}
		return nil
	}
	if r.Meta["gpgkey"] != "" || r.Meta["signed-by"] != "" {
		return fmt.Errorf("repository %q declares both key and a native signing-key reference", r.Name)
	}
	if option := disabledVerification(r.Distro, r.Meta); option != "" {
		return fmt.Errorf("repository %q declares key %q with %s; choose a signing key or an explicit unsigned policy", r.Name, r.Key, option)
	}
	arch, _ := config.RPMArch(m.OsArch)
	major := GetMajorVersionFromCode(m.OsDistroCode)
	var refs []string
	for _, key := range keys {
		if !key.matches(r.Key, arch, major) {
			continue
		}
		r.signingKeys = append(r.signingKeys, key)
		path := key.path(r.Distro)
		if r.Distro == config.DistroEL {
			path = "file://" + path
		}
		refs = append(refs, path)
	}
	if len(refs) == 0 {
		return fmt.Errorf("repository %q: unknown signing key %q for %s/%s; update pig or correct repo.yml", r.Name, r.Key, m.OsDistroCode, arch)
	}
	if r.Distro == config.DistroEL {
		r.Meta["gpgkey"] = strings.Join(refs, " ")
	} else {
		r.Meta["signed-by"] = strings.Join(refs, ",")
	}
	return nil
}

func disabledVerification(distro string, meta map[string]string) string {
	if distro == config.DistroDEB {
		for _, option := range []string{"trusted", "allow-insecure", "allow-weak", "allow-downgrade-to-insecure"} {
			if aptEnabled.MatchString(strings.TrimSpace(aptOptionWord(meta[option]))) {
				return option + "=" + meta[option]
			}
		}
	} else if distro == config.DistroEL {
		switch strings.ToLower(strings.TrimSpace(meta["gpgcheck"])) {
		case "0", "no", "false", "off":
			switch strings.ToLower(strings.TrimSpace(meta["repo_gpgcheck"])) {
			case "1", "yes", "true", "on":
				return ""
			default:
				return "package and metadata verification disabled"
			}
		}
	}
	return ""
}

type catalogSource struct{ name, url string }

var catalogKeyDefaults = sync.OnceValues(func() (map[catalogSource]*Repository, error) {
	var builtin []Repository
	if err := yaml.Unmarshal(embedRepoData, &builtin); err != nil {
		return nil, err
	}
	bySource := make(map[catalogSource]*Repository, len(builtin))
	for i := range builtin {
		r := &builtin[i]
		bySource[catalogSource{r.Name, r.BaseURL["default"]}] = r
	}
	// Cached EL catalogs used the local filesystem and an implicit gpgcheck=0.
	// Match the exact old URL map under the same override rules as current entries.
	const legacyLocalURL = "file:///www/pigsty"
	bySource[catalogSource{"pigsty-local", legacyLocalURL}] = &Repository{
		BaseURL: map[string]string{"default": legacyLocalURL},
		Meta:    map[string]string{"gpgcheck": "0"},
	}
	// Older catalogs may still use HTTP or retired PGDG definitions.
	// Keep their exact URLs associated with the original publisher keys.
	for _, legacy := range []struct {
		name, url, key string
	}{
		{"pgdg14", "https://download.postgresql.org/pub/repos/yum/14/redhat/rhel-$releasever-$basearch", "pgdg-rpm"},
		{"pgdg14-nonfree", "https://download.postgresql.org/pub/repos/yum/non-free/14/redhat/rhel-$releasever-$basearch", "pgdg-rpm"},
		{"pgdg19-beta", "https://download.postgresql.org/pub/repos/yum/testing/19/redhat/rhel-$releasever-$basearch", "pgdg-rpm"},
		{"pgdg", "http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg main", "pgdg-apt"},
		{"pgdg-beta", "http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg-testing main 19", "pgdg-apt"},
	} {
		bySource[catalogSource{legacy.name, legacy.url}] = &Repository{Key: legacy.key}
	}
	return bySource, nil
})

// Match an older catalog by repository name and canonical upstream. Only
// inherit the trust contract; the administrator owns native overrides.
func inheritCatalogKeys(repos []Repository) error {
	bySource, err := catalogKeyDefaults()
	if err != nil {
		return err
	}
	for i := range repos {
		r := &repos[i]
		if r.Key != "" || r.Meta["gpgkey"] != "" || r.Meta["signed-by"] != "" {
			continue
		}
		b := bySource[catalogSource{r.Name, r.BaseURL["default"]}]
		if b == nil || (b.Key == "" && !maps.Equal(r.BaseURL, b.BaseURL)) {
			continue
		}
		if b.Key != "" && disabledVerification(r.InferOS(), r.Meta) != "" {
			continue // An explicit native opt-out in a keyless catalog belongs to its owner.
		}
		r.Key = b.Key
		if r.Meta == nil {
			r.Meta = make(map[string]string)
		}
		for _, option := range []string{"trusted", "gpgcheck", "repo_gpgcheck"} {
			if value, ok := b.Meta[option]; ok && r.Meta[option] == "" {
				r.Meta[option] = value
			}
		}
	}
	return nil
}

func (m *Manager) selectedRepositories(modules []string) ([]*Repository, error) {
	var result []*Repository
	for _, module := range modules {
		for _, name := range m.Module[module] {
			r, err := m.lookupRepository(name)
			if err != nil {
				return nil, err
			}
			if r != nil && r.Available(m.OsDistroCode, m.OsArch) && !slices.Contains(result, r) {
				result = append(result, r)
			}
		}
	}
	return result, nil
}

// Validate the APT source set before installing keys. Prepare every required
// key before changing definitions, including before a replacement backup.
func (m *Manager) prepareRepoTrust(modules []string, opts AddOptions) error {
	repositories, err := m.selectedRepositories(modules)
	if err != nil {
		return err
	}
	for _, r := range repositories {
		if r.signingKeyErr != nil {
			return r.signingKeyErr
		}
		if opts.RequireSigned && !r.signedUpstream(m.Region) {
			return fmt.Errorf("repository %q requires a publisher signing key and verification for online bootstrap. Update repo.yml or use the bundled catalog", r.Name)
		}
	}
	if m.OsType == config.DistroDEB {
		if err := m.checkAPTTrust(modules, repositories, opts.Remove); err != nil {
			return err
		}
	}
	prepared := make(map[string]bool)
	for _, r := range repositories {
		if err := r.prepareKeys(prepared); err != nil {
			return fmt.Errorf("repository %q: %w", r.Name, err)
		}
	}
	return nil
}

// An explicit opt-out is valid for a user-managed repo add, but a bootstrap
// must not turn it into an implicit trust decision. Inspect the effective
// options after key binding, including any legacy catalog overrides.
func (r *Repository) signedUpstream(region string) bool {
	switch r.Distro {
	case config.DistroDEB:
		sources, err := parseAPTList(r.Content(region))
		if err != nil || len(sources) != 1 || sources[0].trust["signed-by"] == "" {
			return false
		}
		for option, value := range sources[0].trust {
			if option != "signed-by" && value != "no" {
				return false
			}
		}
		return true
	case config.DistroEL:
		if strings.TrimSpace(r.Meta["gpgkey"]) == "" {
			return false
		}
		for key, value := range r.Meta {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "gpgcheck", "pkg_gpgcheck":
				switch strings.ToLower(strings.TrimSpace(value)) {
				case "1", "yes", "on", "true":
				default:
					return false
				}
			}
		}
		return r.Meta["gpgcheck"] != ""
	}
	return false
}

func (r *Repository) prepareKeys(prepared map[string]bool) error {
	if len(r.signingKeys) == 0 {
		return r.prepareNativeKeys()
	}
	for _, key := range r.signingKeys {
		path := key.path(r.Distro)
		if prepared[path] {
			continue
		}
		if key.System != "" {
			if err := checkKeyFile(path); err != nil {
				return err
			}
		} else if err := installBundledKey(key.ID, path); err != nil {
			return err
		}
		if r.Distro == config.DistroDEB {
			if err := checkAPTKeyAccess(path); err != nil {
				return err
			}
		}
		prepared[path] = true
	}
	return nil
}

func installBundledKey(id, path string) error {
	data, err := keyAssets.ReadFile("assets/keys/" + id + ".asc")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		return fmt.Errorf("signing key directory %q is not a directory", dir)
	}
	if err != nil {
		if !os.IsPermission(err) && !os.IsNotExist(err) {
			return fmt.Errorf("inspect signing key directory: %w", err)
		}
		// Check with the privileges used for installation if the parent is private.
		if err := utils.QuietSudoCommand([]string{"sh", "-c", `[ ! -L "$1" ] && { [ -d "$1" ] || install -d -m 0755 -- "$1"; }`, "pig-keydir", dir}); err != nil {
			return fmt.Errorf("inspect or create signing key directory %q: %w", dir, err)
		}
	}
	// PutFileMode compares the bytes and mode, rejects symlinks and replaces
	// stale material atomically. A same-fingerprint renewal can change bytes.
	if err := utils.PutFileMode(path, data, 0644); err != nil {
		return fmt.Errorf("install signing key %q: %w", id, err)
	}
	return nil
}

func checkKeyFile(path string) error {
	if !filepath.IsAbs(path) {
		return fmt.Errorf("signing key must name an absolute file")
	}
	info, err := os.Stat(path)
	if os.IsPermission(err) && utils.QuietSudoCommand([]string{"sh", "-c", `[ -f "$1" ] && [ -s "$1" ]`, "pig-key", path}) == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("required signing key %q: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("required signing key %q must be a non-empty regular file", path)
	}
	return nil
}

var aptSandboxUser = sync.OnceValues(func() (string, error) {
	out, err := exec.Command("apt-config", "dump", "--format", "%v", "APT::Sandbox::User").Output()
	return strings.TrimSpace(string(out)), err
})

var checkAPTKeyAccess = func(path string) error {
	user, err := aptSandboxUser()
	if err != nil {
		return fmt.Errorf("read APT sandbox configuration: %w", err)
	}
	if user != "" && user != "root" {
		if err := utils.QuietSudoCommand([]string{"runuser", "-u", user, "--", "test", "-r", path}); err != nil {
			return fmt.Errorf("APT user %q must be able to read signing key %q and traverse its parent directories: %w", user, path, err)
		}
	}
	return nil
}

func (r *Repository) prepareNativeKeys() error {
	if r.Distro == config.DistroEL {
		if r.Meta["signed-by"] != "" {
			return fmt.Errorf("use gpgkey on RPM repositories")
		}
		return r.prepareRPMKeyReferences()
	}
	if r.Meta["gpgkey"] != "" {
		return fmt.Errorf("use signed-by on APT repositories")
	}
	if refs := r.Meta["signed-by"]; refs != "" {
		for _, ref := range strings.Split(refs, ",") {
			if aptFingerprintPattern.MatchString(ref) {
				continue
			}
			if err := r.prepareLegacyPigstyKey(ref); err != nil {
				return err
			}
			if err := checkKeyFile(ref); err != nil {
				return err
			}
			if err := checkAPTKeyAccess(ref); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseAPTSignedByRefs(raw string) ([]string, error) {
	if strings.Contains(raw, "-----BEGIN PGP PUBLIC KEY BLOCK-----") {
		return nil, fmt.Errorf("inline PGP key blocks require Deb822 .sources format; use an absolute signing key file")
	}
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && strings.HasPrefix(trimmed, `"`) && strings.HasSuffix(trimmed, `"`) {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if trimmed == "" {
		return nil, fmt.Errorf("signing key must name an absolute file or 40-hex OpenPGP fingerprint")
	}
	var refs []string
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, fmt.Errorf("signing key must name an absolute file or 40-hex OpenPGP fingerprint")
		}
		for _, token := range strings.Fields(part) {
			switch {
			case aptFingerprintPattern.MatchString(token):
				refs = append(refs, strings.ToUpper(token))
			case filepath.IsAbs(token):
				refs = append(refs, token)
			default:
				return nil, fmt.Errorf("signing key must name an absolute file or 40-hex OpenPGP fingerprint")
			}
		}
	}
	return refs, nil
}

// Let DNF/Yum import keys into the appropriate package or metadata keyring.
func (r *Repository) prepareRPMKeyReferences() error {
	refs := strings.FieldsFunc(r.Meta["gpgkey"], func(c rune) bool { return c == ',' || unicode.IsSpace(c) })
	for i, ref := range refs {
		if filepath.IsAbs(ref) || !strings.Contains(ref, ":") && !strings.HasPrefix(ref, "$") {
			path, err := filepath.Abs(ref)
			if err != nil {
				return fmt.Errorf("resolve local RPM signing key: %w", err)
			}
			if strings.Contains(path, "$") {
				refs[i] = "file://" + path
				continue
			}
			refs[i] = (&url.URL{Scheme: "file", Path: path}).String()
		}
		if !strings.HasPrefix(refs[i], "file:") {
			continue // Remote and variable-dependent references are resolved by the package manager.
		}
		u, err := url.Parse(refs[i])
		if err != nil {
			return fmt.Errorf("invalid local RPM signing key URL")
		}
		if (u.Host != "" && u.Host != "localhost") || strings.Contains(u.Path, "$") {
			continue
		}
		if err := r.prepareLegacyPigstyKey(u.Path); err != nil {
			return err
		}
		if err := checkKeyFile(u.Path); err != nil {
			return err
		}
	}
	if len(refs) > 0 {
		r.Meta["gpgkey"] = strings.Join(refs, " ")
	}
	return nil
}

// Older custom catalogs may explicitly name the original Pigsty key file.
// That path can already be administrator-managed. New definitions reference
// the PIG-owned directory instead, where renewals can safely replace bytes.
func (r *Repository) prepareLegacyPigstyKey(path string) error {
	if (r.Name == "pigsty-infra" || r.Name == "pigsty-pgsql") && path == legacyPigstyKeyPath(r.Distro) {
		return InstallPigstyKey()
	}
	return nil
}

func legacyPigstyKeyPath(distro string) string {
	if distro == config.DistroEL {
		return filepath.Join(keyRoot, "etc/pki/rpm-gpg/RPM-GPG-KEY-pigsty")
	}
	return filepath.Join(keyRoot, "etc/apt/keyrings/pigsty.asc")
}

// InstallPigstyKey prepares the legacy standalone Pigsty key for explicit callers.
func InstallPigstyKey() error {
	if config.OSType != config.DistroEL && config.OSType != config.DistroDEB {
		return fmt.Errorf("unsupported platform for Pigsty signing key: %s", config.OSType)
	}
	path := legacyPigstyKeyPath(config.OSType)
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return nil
	}
	return installBundledKey("pigsty", path)
}
