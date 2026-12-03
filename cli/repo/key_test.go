package repo

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestManagedKeyRenewal(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroDEB, "d12", "arm64")
	path := m.Map["pgdg"].signingKeys[0].path(m.OsType)
	opts := AddOptions{Region: "default"}
	if result := ConfigureRepos([]string{"pgdg"}, opts); !result.Success {
		t.Fatal(result)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if result := ConfigureRepos([]string{"pgdg"}, opts); !result.Success {
		t.Fatal(result)
	}
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("replaced identical key")
	}
	if err := os.WriteFile(path, []byte("obsolete certificate"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := ConfigureRepos([]string{"pgdg"}, opts); !result.Success {
		t.Fatal(result)
	}
	want, err := keyAssets.ReadFile("assets/keys/pgdg-apt.asc")
	if err != nil {
		t.Fatal(err)
	}
	assertRollbackFixture(t, path, string(want))
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "admin.asc")
	writeRollbackFixture(t, target, "administrator key")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if result := ConfigureRepos([]string{"pgdg"}, opts); result.Success {
		t.Fatal("followed managed key symlink")
	}
	assertRollbackFixture(t, target, "administrator key")
}

func TestLegacyCatalogKeyBinding(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroDEB, "d12", "amd64")
	const definition = "- {name: pgdg, module: custom, releases: [12], arch: [x86_64], baseurl: {default: 'http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg main'}}"
	if err := m.LoadData([]byte(definition)); err != nil {
		t.Fatal(err)
	}
	if r := m.Map["pgdg"]; r.Key != "pgdg-apt" || r.Meta["signed-by"] == "" {
		t.Fatal(r)
	}
	if err := m.LoadData([]byte(strings.Replace(definition, "apt.postgresql.org", "private.example", 1))); err != nil {
		t.Fatal(err)
	}
	if r := m.Map["pgdg"]; r.Key != "" || r.Meta["trusted"] == "yes" || strings.Contains(r.Content(), "deb []") {
		t.Fatal(r)
	}
}

func TestUnknownSigningKeyOnlyBlocksSelectedRepositories(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	const catalog = `- {name: pigsty-local, module: local, releases: [12], arch: [aarch64], baseurl: {default: 'http://${admin_ip}/pigsty ./'}, meta: {trusted: "yes"}}
- {name: signed, module: signed, releases: [12], arch: [aarch64], key: pigsty, baseurl: {default: 'https://signed.example/ stable main'}}
- {name: upcoming, module: upcoming, releases: [12], arch: [aarch64], key: unknown-publisher, baseurl: {default: 'https://upcoming.example/ stable main'}}`
	writeRollbackFixture(t, filepath.Join(config.ConfigDir, "repo.yml"), catalog)
	m = freshAPTManager(t, m)

	if result := ConfigureRepos([]string{"local"}, AddOptions{Region: "default"}); !result.Success {
		t.Fatal(result)
	}
	local := m.getModulePath("local")
	body, err := os.ReadFile(local)
	if err != nil || !strings.Contains(string(body), "deb [trusted=yes] http://127.0.0.1/pigsty ./") {
		t.Fatalf("local definition: %s, %v", body, err)
	}
	const old = "deb https://previous.example/ stable main\n"
	target := m.getModulePath("upcoming")
	writeRollbackFixture(t, target, old)
	for _, replace := range []bool{false, true} {
		result := ConfigureRepos([]string{"signed", "upcoming"}, AddOptions{Region: "default", Remove: replace, Update: true})
		if result.Success || !strings.Contains(result.Message, "unknown-publisher") {
			t.Fatal(result)
		}
		assertRollbackFixture(t, local, string(body))
		assertRollbackFixture(t, target, old)
	}
	if err := m.AddModule("upcoming"); err == nil || !strings.Contains(err.Error(), "unknown-publisher") {
		t.Fatalf("AddModule with unknown key: %v", err)
	}
	assertRollbackFixture(t, target, old)
	for _, path := range []string{m.BackupDir, m.getModulePath("signed"), m.Map["signed"].Meta["signed-by"]} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("unexpected side effect at %s: %v", path, err)
		}
	}
}

func TestCatalogSigningCoverage(t *testing.T) {
	for _, code := range []string{"el7", "el8", "el9", "el10", "d11", "d12", "d13", "u22", "u24", "u26"} {
		for _, arch := range []string{"x86_64", "aarch64"} {
			t.Run(code+"/"+arch, func(t *testing.T) {
				typ := config.DistroDEB
				if strings.HasPrefix(code, "el") {
					typ = config.DistroEL
				}
				m := setupAddKeyTest(t, typ, code, arch)
				if len(m.List) == 0 {
					t.Fatal("empty platform")
				}
				for _, r := range m.List {
					if r.Name == "pigsty-local" {
						continue
					}
					if len(r.signingKeys) == 0 || r.Key == "" {
						t.Fatalf("%s has no signer", r.Name)
					}
					if typ == config.DistroDEB && (r.Meta["signed-by"] == "" || r.Meta["trusted"] != "") {
						t.Fatal(r)
					}
					if typ == config.DistroEL && (r.Meta["gpgkey"] == "" || r.Meta["gpgcheck"] != "1" && r.Meta["repo_gpgcheck"] != "1") {
						t.Fatal(r)
					}
					for _, key := range r.signingKeys {
						if key.System != "" {
							continue
						}
						if _, err := keyAssets.ReadFile("assets/keys/" + key.ID + ".asc"); err != nil {
							t.Fatal(err)
						}
					}
				}
			})
		}
	}
}

func TestExplicitLegacyPigstyPath(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroDEB, "u24", "arm64")
	path := legacyPigstyKeyPath(m.OsType)
	catalog := "- {name: pigsty-infra, module: infra, releases: [24], arch: [aarch64], baseurl: {default: 'https://apt.example/infra stable main'}, meta: {signed-by: '" + path + "'}}"
	if err := m.LoadData([]byte(catalog)); err != nil {
		t.Fatal(err)
	}
	opts := AddOptions{Region: "default"}
	if result := ConfigureRepos([]string{"infra"}, opts); !result.Success {
		t.Fatal(result)
	}
	want, err := keyAssets.ReadFile("assets/keys/pigsty.asc")
	if err != nil {
		t.Fatal(err)
	}
	assertRollbackFixture(t, path, string(want))
	writeRollbackFixture(t, path, "administrator-managed key")
	if result := ConfigureRepos([]string{"infra"}, opts); !result.Success {
		t.Fatal(result)
	}
	assertRollbackFixture(t, path, "administrator-managed key")
}

func TestAutomaticMetadataKeyImportScope(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroEL, "el9", "arm64")
	if result := ConfigureRepos([]string{"click"}, AddOptions{Region: "default"}); !result.Success {
		t.Fatal(result)
	}
	cmds := m.refreshCommands()
	if len(cmds) != 2 || !slices.Contains(cmds[0], "--disablerepo=*") || !slices.Contains(cmds[0], "--enablerepo=clickhouse") ||
		!slices.Contains(cmds[0], "--setopt=clickhouse.gpgkey="+m.Map["clickhouse"].Meta["gpgkey"]) ||
		!slices.Equal(cmds[1], []string{"dnf", "makecache"}) {
		t.Fatalf("refresh: %v", cmds)
	}
	path := m.getModulePath("click")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(m.RepoDir, "custom.repo")
	writeRollbackFixture(t, other, "[clickhouse]\nbaseurl=https://private.example\n")
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-approved duplicate repository ID")
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	writeRollbackFixture(t, path, strings.Replace(string(original), "enabled=1", "enabled=0", 1))
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-enabled disabled repository")
	}
	writeRollbackFixture(t, path, string(original))
	writeRollbackFixture(t, m.Map["clickhouse"].signingKeys[0].path(config.DistroEL), "unreviewed key")
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-approved modified key bytes")
	}
}
