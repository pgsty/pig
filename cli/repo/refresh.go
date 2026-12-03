package repo

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"pig/internal/config"
	"pig/internal/utils"
)

// DNF and Yum keep metadata keys in per-repository keyrings. On the first
// makecache they prompt even for file:// keys. Approve only the embedded keys
// of enabled, catalog-generated stanzas. The ordinary host-wide refresh keeps
// its native confirmation policy for administrator-managed repositories.
func (m *Manager) refreshCommands() [][]string {
	normal := [][]string{m.UpdateCmd}
	if m.OsType != config.DistroEL || len(m.UpdateCmd) == 0 ||
		(m.UpdateCmd[0] != "dnf" && m.UpdateCmd[0] != "yum") {
		return normal
	}
	byStanza := make(map[string]*Repository)
	for _, r := range m.Map {
		if r == nil || r.signingKeyErr != nil || !isSafeModuleName(r.Name) || r.Meta["repo_gpgcheck"] != "1" || r.Meta["enabled"] != "1" || len(r.signingKeys) == 0 {
			continue
		}
		for region := range r.BaseURL {
			byStanza[strings.TrimSpace(r.content(region, m.adminIP))] = r
		}
	}
	ids := m.installedMetadataRepos(byStanza)
	if len(ids) == 0 {
		return normal
	}
	args := []string{m.UpdateCmd[0], "-y", "--disablerepo=*"}
	for _, id := range ids {
		r := m.Map[id]
		args = append(args, "--enablerepo="+id, "--setopt="+id+".gpgkey="+r.Meta["gpgkey"], "--setopt="+id+".repo_gpgcheck=1")
	}
	return [][]string{append(args, "makecache"), m.UpdateCmd}
}

var rpmSection = regexp.MustCompile(`(?m)^[ \t]*\[([^]\r\n]+)\]`)

func rpmRepoSections(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	data, err := os.ReadFile(path)
	if !os.IsPermission(err) {
		return data, err
	}
	// Only the IDs of private stanzas leave the privileged process. An ID
	// alone can disqualify an import but cannot match a full generated stanza.
	return utils.SudoCommandOutput([]string{"sed", "-n", `s/^[[:space:]]*\(\[[^]]*\]\).*$/\1/p`, path})
}

func (m *Manager) installedMetadataRepos(byStanza map[string]*Repository) []string {
	if len(byStanza) == 0 {
		return nil
	}
	paths, err := filepath.Glob(filepath.Join(m.RepoDir, "*.repo"))
	if err != nil {
		return nil
	}
	seen := make(map[string]int)
	var ids []string
	for _, path := range paths {
		data, err := rpmRepoSections(path)
		if os.IsNotExist(err) { // No repository IDs behind a dangling symlink.
			continue
		}
		if err != nil {
			return nil
		}
		for _, header := range rpmSection.FindAllSubmatch(data, -1) {
			seen[string(header[1])]++
		}
		for _, section := range strings.Split("\n"+string(data), "\n[")[1:] {
			r := byStanza[strings.TrimSpace("["+section)]
			if r != nil && installedBundledKeys(r) {
				ids = append(ids, r.Name)
			}
		}
	}
	ids = slices.DeleteFunc(ids, func(id string) bool { return seen[id] != 1 })
	slices.Sort(ids)
	return ids
}

func installedBundledKeys(r *Repository) bool {
	for _, key := range r.signingKeys {
		path := key.path(r.Distro)
		if !utils.IsRegularFileNoFollow(path) {
			return false
		}
		got, err := os.ReadFile(path)
		want, assetErr := keyAssets.ReadFile("assets/keys/" + key.ID + ".asc")
		if err != nil || assetErr != nil || !bytes.Equal(got, want) {
			return false
		}
	}
	return true
}
