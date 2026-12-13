package repo

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"
)

func isolateSigningKeys(t *testing.T) {
	t.Helper()
	t.Setenv("PIG_NO_SUDO", "1")
	orig := keyRoot
	keyRoot = t.TempDir()
	t.Cleanup(func() { keyRoot = orig })
}

func setupAddKeyTest(t *testing.T, osType, code, arch string) *Manager {
	t.Helper()
	isolateSigningKeys(t)
	origType, origCode, origArch, origDir := config.OSType, config.OSCode, config.OSArch, config.ConfigDir
	origManager, origRun, origAccess := newAddRepoManager, runAddRepoCommand, checkAPTKeyAccess
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch, config.ConfigDir = origType, origCode, origArch, origDir
		newAddRepoManager, runAddRepoCommand, checkAPTKeyAccess = origManager, origRun, origAccess
	})
	config.OSType, config.OSCode, config.OSArch, config.ConfigDir = osType, code, arch, t.TempDir()
	for _, id := range []string{"debian", "ubuntu"} {
		path := filepath.Join(keyRoot, "usr/share/keyrings", id+"-archive-keyring.gpg")
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("test system keyring"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	m.RepoDir = filepath.Join(t.TempDir(), "repos.d")
	if err := os.Mkdir(m.RepoDir, 0755); err != nil {
		t.Fatal(err)
	}
	m.BackupDir = filepath.Join(m.RepoDir, "backup")
	newAddRepoManager = func(...string) (*Manager, error) { return m, nil }
	runAddRepoCommand = func([]string) error { t.Fatal("unexpected backup or update"); return nil }
	checkAPTKeyAccess = func(string) error { return nil } // The fixture tree is owned by the test user.
	return m
}

func TestConfigureCatalogKeys(t *testing.T) {
	for _, tc := range []struct{ typ, code, arch, pgdg string }{
		{config.DistroEL, "el7", "x86_64", "pgdg-rhel7"},
		{config.DistroEL, "el8", "arm64", "pgdg-arm"},
		{config.DistroEL, "el9", "amd64", "pgdg-rhel"},
		{config.DistroEL, "el10", "aarch64", "pgdg-arm"},
		{config.DistroDEB, "d12", "arm64", "pgdg-apt"},
		{config.DistroDEB, "u24", "amd64", "pgdg-apt"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := setupAddKeyTest(t, tc.typ, tc.code, tc.arch)
			m.Module["custom"] = append([]string{}, m.Module["pgsql"]...)
			result := ConfigureRepos([]string{"custom,pgsql"}, AddOptions{Mirror: true})
			if !result.Success {
				t.Fatal(result)
			}
			body, err := os.ReadFile(m.getModulePath("custom"))
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Dir((signingKey{ID: "pigsty"}).path(tc.typ))
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 2 {
				t.Fatalf("selected keys: %v, %v", entries, err)
			}
			for _, id := range []string{"pigsty", tc.pgdg} {
				path := filepath.Join(dir, id+".asc")
				want, err := keyAssets.ReadFile("assets/keys/" + id + ".asc")
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(want, got) {
					t.Fatalf("incorrect %s key: %v", id, err)
				}
				info, err := os.Stat(path)
				if err != nil || info.Mode().Perm() != 0644 {
					t.Fatalf("key permissions: %v, %v", info, err)
				}
				field := "signed-by="
				if tc.typ == config.DistroEL {
					field = "gpgkey=file://"
				}
				if !strings.Contains(string(body), field+path) {
					t.Fatalf("missing %s%s: %s", field, path, body)
				}
			}
			if strings.Contains(string(body), "trusted=yes") || strings.Contains(string(body), "gpgcheck=0") {
				t.Fatalf("insecure configuration: %s", body)
			}
			if !strings.Contains(string(body), "repo.pigsty.cc") {
				t.Fatalf("mirror not selected: %s", body)
			}
		})
	}
}

func TestSigningKeyFailurePrecedesRepoChanges(t *testing.T) {
	for _, remove := range []bool{false, true} {
		m := setupAddKeyTest(t, config.DistroDEB, "d12", "arm64")
		key := (signingKey{ID: "pgdg-apt"}).path(config.DistroDEB)
		if err := os.MkdirAll(key, 0755); err != nil {
			t.Fatal(err)
		}
		old := "deb https://example.org/debian stable main\n"
		path := m.getModulePath("pgdg")
		writeRollbackFixture(t, path, old)
		result := ConfigureRepos([]string{"pgdg"}, AddOptions{Region: "default", Remove: remove, Update: true})
		if result.Success || result.Code != output.CodeRepoAddFailed || !strings.Contains(result.Message, "pgdg-apt") {
			t.Fatal(result)
		}
		data := result.Data.(*RepoAddData)
		if data.BackupInfo != nil || data.UpdateResult != nil || len(data.AddedRepos) != 0 {
			t.Fatal(data)
		}
		assertRollbackFixture(t, path, old)
	}
}

func TestNativeKeyReferences(t *testing.T) {
	for _, typ := range []string{config.DistroDEB, config.DistroEL} {
		code, field := "d12", "signed-by"
		if typ == config.DistroEL {
			code, field = "el9", "gpgkey"
		}
		m := setupAddKeyTest(t, typ, code, "aarch64")
		key := filepath.Join(t.TempDir(), "private.asc")
		catalog := "- {name: private, module: private, releases: [" + strconv.Itoa(GetMajorVersionFromCode(code)) + "], arch: [aarch64], baseurl: {default: 'https://internal.example/packages stable main'}, meta: {" + field + ": '" + key + "'}}"
		if err := m.LoadData([]byte(catalog)); err != nil {
			t.Fatal(err)
		}
		opts := AddOptions{Region: "default"}
		if result := ConfigureRepos([]string{"private"}, opts); result.Success {
			t.Fatal("accepted absent key")
		}
		writeRollbackFixture(t, key, "administrator key")
		if result := ConfigureRepos([]string{"private"}, opts); !result.Success {
			t.Fatal(result)
		}
		if typ == config.DistroEL && m.Map["private"].Meta["gpgkey"] != "file://"+key {
			t.Fatalf("expected native local file reference, got %q", m.Map["private"].Meta["gpgkey"])
		}
		assertRollbackFixture(t, key, "administrator key")
	}
}

func TestSignedBootstrapRepositories(t *testing.T) {
	for _, tc := range []struct{ code, typ, arch string }{
		{"d12", config.DistroDEB, "amd64"}, {"u24", config.DistroDEB, "arm64"},
		{"el9", config.DistroEL, "amd64"}, {"el10", config.DistroEL, "arm64"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := setupAddKeyTest(t, tc.typ, tc.code, tc.arch)
			if tc.typ == config.DistroDEB {
				old := config.OSVersionCode
				t.Cleanup(func() { config.OSVersionCode = old })
				config.OSVersionCode = map[string]string{"d12": "bookworm", "u24": "noble"}[tc.code]
			}
			for _, mirror := range []bool{false, true} {
				result := ConfigureRepos([]string{"node", "pigsty"}, AddOptions{RequireSigned: true, Region: "default", Mirror: mirror})
				if !result.Success {
					t.Fatal(result)
				}
				for _, module := range []string{"node", "pigsty"} {
					body, err := os.ReadFile(m.getModulePath(module))
					if err != nil {
						t.Fatal(err)
					}
					content := string(body)
					if strings.Contains(content, "trusted=yes") || strings.Contains(content, "gpgcheck=0") {
						t.Fatalf("unsigned %s", module)
					}
					for _, name := range m.Module[module] {
						r := m.Map[name]
						if len(r.signingKeys) == 0 {
							t.Fatalf("%s has no publisher key", name)
						}
						for _, key := range r.signingKeys {
							path := key.path(tc.typ)
							if _, err := os.Stat(path); err != nil || !strings.Contains(content, path) {
								t.Errorf("%s missing %s: %v", name, path, err)
							}
						}
					}
					if tc.typ == config.DistroEL && strings.Count(content, "gpgcheck=1") != len(m.Module[module]) {
						t.Errorf("package verification missing from %s", module)
					}
					if tc.typ == config.DistroDEB && strings.Count(content, "signed-by=") != len(m.Module[module]) {
						t.Errorf("Signed-By missing from %s", module)
					}
				}
			}
		})
	}
}

func TestBootstrapRejectsUnsignedCatalogBeforeWrites(t *testing.T) {
	for _, tc := range []struct{ code, typ, meta string }{
		{"d12", config.DistroDEB, "trusted: 'yes'"},
		{"d12", config.DistroDEB, "Trusted: 'TRUE', signed-by: /tmp/unused.asc"},
		{"d12", config.DistroDEB, "allow-insecure: 'yes'"},
		{"d12", config.DistroDEB, ""},
		{"el9", config.DistroEL, "gpgcheck: '0', gpgkey: 'file:///unused'"},
		{"el9", config.DistroEL, "gpgcheck: '1', pkg_gpgcheck: '0', gpgkey: 'file:///unused'"},
		{"el9", config.DistroEL, ""},
	} {
		t.Run(tc.code+"/"+tc.meta, func(t *testing.T) {
			m := setupAddKeyTest(t, tc.typ, tc.code, "amd64")
			source, release := "https://custom.example/apt stable main", "12"
			if tc.typ == config.DistroEL {
				source, release = "https://custom.example/yum", "9"
			}
			row := "- {name: base, module: node, releases: [" + release + "], arch: [x86_64], baseurl: {default: '" + source + "'}, meta: {" + tc.meta + "}}"
			if err := m.LoadData([]byte(row)); err != nil {
				t.Fatal(err)
			}
			for _, replace := range []bool{false, true} {
				result := ConfigureRepos([]string{"node"}, AddOptions{Region: "default", RequireSigned: true, Remove: replace, Update: true})
				if result.Success || !strings.Contains(result.Message, "publisher signing key") {
					t.Fatalf("unsigned source: %+v", result)
				}
				if entries, err := os.ReadDir(m.RepoDir); err != nil || len(entries) > 0 {
					t.Fatalf("unexpected writes: %v, %v", entries, err)
				}
			}
		})
	}
}
