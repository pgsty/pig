package repo

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"pig/internal/config"
	"pig/internal/utils"
)

// DNF and Yum keep metadata keys in per-repository keyrings. On the first
// makecache they prompt even for file:// keys. Approve only the embedded keys
// of enabled, catalog-generated stanzas. The ordinary host-wide refresh keeps
// its native confirmation policy for administrator-managed repositories.
func (m *Manager) refreshCommands(replacementModules ...string) [][]string {
	if m.OsType != config.DistroEL || len(m.UpdateCmd) == 0 ||
		(m.UpdateCmd[0] != "dnf" && m.UpdateCmd[0] != "yum") {
		return [][]string{m.UpdateCmd}
	}
	var commands [][]string
	refresh := m.UpdateCmd
	// A replacement relying solely on pigsty-local must fetch its metadata
	// before committing, even though ordinary package operations may skip it.
	if repos := m.selectedRepositories(replacementModules); len(repos) == 1 && repos[0].Name == "pigsty-local" {
		refresh = append(slices.Clone(refresh), "--setopt=pigsty-local.skip_if_unavailable=0")
		if refresh[0] == "yum" {
			// Yum 3 can reuse old repomd.xml after a failed download, even when expired.
			commands = append(commands, []string{"yum", "--disablerepo=*", "--enablerepo=pigsty-local", "clean", "metadata"})
		} else {
			refresh = append(refresh, "--refresh")
		}
	}
	byStanza := make(map[string]*Repository)
	for _, r := range m.Map {
		if !isSafeModuleName(r.Name) || r.Meta["repo_gpgcheck"] != "1" || r.Meta["enabled"] != "1" || len(r.signingKeys) == 0 {
			continue
		}
		for region := range r.BaseURL {
			byStanza[strings.TrimSpace(r.content(region, m.adminIP))] = r
		}
	}
	ids := m.installedMetadataRepos(byStanza)
	if len(ids) > 0 {
		args := []string{m.UpdateCmd[0], "-y", "--disablerepo=*"}
		for _, id := range ids {
			r := m.Map[id]
			args = append(args, "--enablerepo="+id, "--setopt="+id+".gpgkey="+r.Meta["gpgkey"], "--setopt="+id+".repo_gpgcheck=1")
		}
		commands = append(commands, append(args, "makecache"))
	}
	return append(commands, refresh)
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
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		for _, section := range strings.Split("\n"+string(data), "\n[")[1:] {
			id, _, _ := strings.Cut(section, "]")
			seen[id]++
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
