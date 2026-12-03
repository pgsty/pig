package repo

import (
	"embed"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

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

var (
	keyRoot       = "/"
	importRPMKeys = utils.SudoCommand
)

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
		return filepath.Join(keyRoot, key.System)
	}
	dir := "/etc/apt/keyrings/pig"
	if distro == config.DistroEL {
		dir = "/etc/pki/rpm-gpg/pig"
	}
	return filepath.Join(keyRoot, dir, key.ID+".asc")
}

func (m *Manager) bindSigningKeys(r *Repository, keys []signingKey) error {
	if r.Key == "" {
		return nil
	}
	if r.Meta["gpgkey"] != "" || r.Meta["signed-by"] != "" {
		return fmt.Errorf("repository %q declares both key and a native signing-key reference", r.Name)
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

// Match an older catalog by repository name and canonical upstream, never by
// module or mirror. Only inherit the trust contract. Native overrides are owned
// by the administrator, including private repositories using the same name.
func inheritCatalogKeys(repos []Repository) error {
	var builtin []Repository
	if err := yaml.Unmarshal(embedRepoData, &builtin); err != nil {
		return err
	}
	type identity struct{ name, url string }
	bySource := make(map[identity]*Repository, len(builtin))
	for i := range builtin {
		r := &builtin[i]
		bySource[identity{r.Name, r.BaseURL["default"]}] = r
	}
	// Cached EL catalogs used the local filesystem and an implicit gpgcheck=0.
	// Match the exact old URL map under the same override rules as current entries.
	const legacyLocalURL = "file:///www/pigsty"
	bySource[identity{"pigsty-local", legacyLocalURL}] = &Repository{
		BaseURL: map[string]string{"default": legacyLocalURL},
		Meta:    map[string]string{"gpgcheck": "0"},
	}
	for i := range repos {
		r := &repos[i]
		if r.Key != "" || r.Meta["gpgkey"] != "" || r.Meta["signed-by"] != "" {
			continue
		}
		b := bySource[identity{r.Name, r.BaseURL["default"]}]
		if b == nil || (b.Key == "" && !maps.Equal(r.BaseURL, b.BaseURL)) {
			continue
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

func (m *Manager) selectedRepositories(modules []string) []*Repository {
	var result []*Repository
	for _, module := range modules {
		for _, name := range m.Module[module] {
			r := m.Map[name]
			if r != nil && r.Available(m.OsDistroCode, m.OsArch) && !slices.Contains(result, r) {
				result = append(result, r)
			}
		}
	}
	return result
}

// Validate the APT source set before installing keys. Prepare every required
// key before changing definitions, including before a replacement backup.
func (m *Manager) prepareRepoTrust(modules []string, replace bool) error {
	repositories := m.selectedRepositories(modules)
	for _, r := range repositories {
		if r.signingKeyErr != nil {
			return r.signingKeyErr
		}
	}
	if m.OsType == config.DistroDEB {
		if err := m.checkAPTTrust(modules, repositories, replace); err != nil {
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
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("inspect signing key directory: %w", err)
	}
	if os.IsNotExist(err) {
		// install -d creates traversable parents even with a private umask.
		// APT reads these public files as the sandboxed _apt user.
		if err := utils.SudoCommand([]string{"install", "-d", "-m", "0755", dir}); err != nil {
			return fmt.Errorf("create signing key directory: %w", err)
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
	if err != nil {
		return fmt.Errorf("required signing key %q: %w", path, err)
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("required signing key %q must be a non-empty regular file", path)
	}
	return nil
}

func (r *Repository) prepareNativeKeys() error {
	if r.Distro == config.DistroEL {
		if r.Meta["signed-by"] != "" {
			return fmt.Errorf("use gpgkey on RPM repositories")
		}
		if keys := strings.Fields(r.Meta["gpgkey"]); len(keys) > 0 {
			for _, ref := range keys {
				if err := r.prepareLegacyPigstyKey(strings.TrimPrefix(ref, "file://")); err != nil {
					return err
				}
			}
			// Preserve explicit RPM key import during configuration.
			return importRPMKeys(append([]string{"rpm", "--import", "--"}, keys...))
		}
		return nil
	}
	if r.Meta["gpgkey"] != "" {
		return fmt.Errorf("use signed-by on APT repositories")
	}
	if refs := r.Meta["signed-by"]; refs != "" {
		for _, path := range strings.Split(refs, ",") {
			if err := r.prepareLegacyPigstyKey(path); err != nil {
				return err
			}
			if err := checkKeyFile(path); err != nil {
				return err
			}
		}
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
