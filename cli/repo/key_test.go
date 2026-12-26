package repo

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestKubernetesKeyRenewal(t *testing.T) {
	want, err := keyAssets.ReadFile("assets/keys/kube.asc")
	if err != nil {
		t.Fatal(err)
	}
	for _, platform := range []struct{ family, code string }{
		{config.DistroDEB, "d13"}, {config.DistroEL, "el9"},
	} {
		t.Run(platform.code, func(t *testing.T) {
			m := setupAddKeyTest(t, platform.family, platform.code, "arm64")
			path := (signingKey{ID: "kube"}).path(m.OsType)
			if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
				t.Fatal(err)
			}
			writeRollbackFixture(t, path, "previous Kubernetes certificate")
			for _, region := range []string{"default", "china"} {
				if result := ConfigureRepos([]string{"kube"}, AddOptions{Region: region}); !result.Success {
					t.Fatal(result)
				}
				assertRollbackFixture(t, path, string(want))
				body, err := os.ReadFile(m.getModulePath("kube"))
				if err != nil || !strings.Contains(string(body), path) || !strings.Contains(string(body), "/core:/stable:/v1.36/") {
					t.Fatalf("%s kube repo = %q, %v", region, body, err)
				}
			}
		})
	}
}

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

func TestLegacyV1110CatalogKeyInheritance(t *testing.T) {
	const legacyEL = `- { name: pigsty-local, module: local, releases: [9], arch: [x86_64, aarch64], baseurl: { default: 'file:///www/pigsty' } }
- { name: pgdg14, module: pgsql, releases: [9], arch: [x86_64, aarch64], baseurl: { default: 'https://download.postgresql.org/pub/repos/yum/14/redhat/rhel-$releasever-$basearch' }, meta: { module_hotfixes: 1 } }
- { name: pgdg14-nonfree, module: extra, releases: [9], arch: [x86_64], baseurl: { default: 'https://download.postgresql.org/pub/repos/yum/non-free/14/redhat/rhel-$releasever-$basearch' }, meta: { skip_if_unavailable: 1, module_hotfixes: 1 } }
- { name: pgdg19-beta, module: beta, releases: [9], arch: [x86_64, aarch64], baseurl: { default: 'https://download.postgresql.org/pub/repos/yum/testing/19/redhat/rhel-$releasever-$basearch' }, meta: { module_hotfixes: 1 } }`
	mEL := setupAddKeyTest(t, config.DistroEL, "el9", "x86_64")
	if err := mEL.LoadData([]byte(legacyEL)); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"pgdg14", "pgdg14-nonfree", "pgdg19-beta"} {
		r := mEL.Map[name]
		if r == nil || r.Key != "pgdg-rpm" || r.Meta["gpgkey"] == "" || r.Meta["gpgcheck"] != "1" {
			t.Fatalf("legacy EL entry %s missing inherited signer: %+v", name, r)
		}
	}
	adminIP := "192.0.2.10"
	res := ConfigureRepos([]string{"local", "pgsql"}, AddOptions{Region: "default", AdminIP: &adminIP})
	if !res.Success {
		t.Fatalf("ConfigureRepos with v1.11.0 EL cache failed: %+v", res)
	}
	localBody, err := os.ReadFile(mEL.getModulePath("local"))
	if err != nil || !strings.Contains(string(localBody), "baseurl=file:///www/pigsty") || !strings.Contains(string(localBody), "gpgcheck=0") {
		t.Fatalf("fixed file URL not preserved in local.repo: %s, %v", localBody, err)
	}

	const legacyDEB = `- { name: pgdg-beta, module: beta, releases: [12], arch: [x86_64, aarch64], baseurl: { default: 'http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg-testing main 19' } }`
	mDEB := setupAddKeyTest(t, config.DistroDEB, "d12", "aarch64")
	if err := mDEB.LoadData([]byte(legacyDEB)); err != nil {
		t.Fatal(err)
	}
	if r := mDEB.Map["pgdg-beta"]; r == nil || r.Key != "pgdg-apt" || r.Meta["signed-by"] == "" {
		t.Fatalf("legacy DEB pgdg-beta missing inherited signer: %+v", r)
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

func TestExplicitAndInheritedVerificationPolicy(t *testing.T) {
	for _, tc := range []struct{ distro, code, release, name, key, source, bypass string }{
		{config.DistroDEB, "d12", "12", "pgdg", "pgdg-apt", "http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg main", "trusted: 'yes'"},
		{config.DistroDEB, "d12", "12", "pgdg", "pgdg-apt", "http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg main", "allow-insecure: 'true'"},
		{config.DistroDEB, "d12", "12", "pgdg", "pgdg-apt", "http://apt.postgresql.org/pub/repos/apt/ ${distro_codename}-pgdg main", `trusted: '"yes"'`},
		{config.DistroEL, "el9", "9", "grafana", "grafana", "https://rpm.grafana.com", "gpgcheck: 'off'"},
	} {
		m := setupAddKeyTest(t, tc.distro, tc.code, "aarch64")
		row := "- {name: " + tc.name + ", module: sample, releases: [" + tc.release + "], arch: [aarch64], baseurl: {default: '" + tc.source + "'}, meta: {" + tc.bypass + "}"
		if err := m.LoadData([]byte(row + "}")); err != nil {
			t.Fatal(err)
		}
		if r := m.Map[tc.name]; r.Key != "" || r.Meta["signed-by"] != "" || r.Meta["gpgkey"] != "" {
			t.Fatalf("inherited a key for explicit native opt-out: %v", r)
		}
		if err := m.LoadData([]byte(row + ", key: " + tc.key + "}")); err != nil {
			t.Fatal(err)
		}
		if err := m.prepareRepoTrust([]string{"sample"}, AddOptions{Remove: true}); err == nil || !strings.Contains(err.Error(), tc.name) {
			t.Fatalf("ambiguous signing policy: %v", err)
		}
	}
}

func TestDuplicateNamesOnlyBlockSelectedRepositories(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	const catalog = `- {name: internal, module: teamA, releases: [12], arch: [aarch64], key: pgdg-apt, baseurl: {default: 'https://a.example/repo stable main'}}
- {name: internal, module: teamB, releases: [12], arch: [aarch64], key: percona, baseurl: {default: 'https://b.example/repo stable main'}}
- {name: private, module: ok, releases: [12], arch: [aarch64], baseurl: {default: 'https://ok.example/repo stable main'}}
- {name: private, module: other, releases: [12], arch: [x86_64], baseurl: {default: 'https://other.example/repo stable main'}}`
	writeRollbackFixture(t, filepath.Join(config.ConfigDir, "repo.yml"), catalog)
	m = freshAPTManager(t, m)
	if result := ConfigureRepos([]string{"ok"}, AddOptions{Region: "default"}); !result.Success {
		t.Fatal(result)
	}
	for _, module := range []string{"teamA", "teamB"} {
		if result := ConfigureRepos([]string{module}, AddOptions{Remove: true, Region: "default"}); result.Success || !strings.Contains(result.Message, "duplicate repository name") {
			t.Fatal(result)
		}
		if err := m.AddModule(module); err == nil {
			t.Fatal("direct module writer accepted ambiguous name")
		}
		if result := GetRepoInfo([]string{module}); result.Success || !strings.Contains(result.Message, "duplicate repository name") {
			t.Fatal(result)
		}
	}
}

func TestMetadataOnlyNativeRPMKeyList(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroEL, "el9", "aarch64")
	first := filepath.Join(t.TempDir(), "private.asc")
	second := filepath.Join(t.TempDir(), "second.asc")
	writeRollbackFixture(t, first, "key one")
	writeRollbackFixture(t, second, "key two")
	r := &Repository{Distro: m.OsType, Meta: map[string]string{
		"gpgcheck": "0", "repo_gpgcheck": "1", "gpgkey": first + ", file://" + second + " https://private.example/key.asc",
	}}
	if err := r.prepareNativeKeys(); err != nil {
		t.Fatal(err)
	}
	if want := "file://" + first + " file://" + second + " https://private.example/key.asc"; r.Meta["gpgkey"] != want {
		t.Fatalf("key references = %s, want %s", r.Meta["gpgkey"], want)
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
	if result := ConfigureRepos([]string{"extra"}, AddOptions{Region: "default"}); !result.Success {
		t.Fatal(result)
	}
	cmds := m.refreshCommands()
	if len(cmds) != 2 || !slices.Contains(cmds[0], "--disablerepo=*") || !slices.Contains(cmds[0], "--enablerepo=timescaledb") ||
		!slices.Contains(cmds[0], "--setopt=timescaledb.gpgkey="+m.Map["timescaledb"].Meta["gpgkey"]) ||
		!slices.Equal(cmds[1], []string{"dnf", "makecache"}) {
		t.Fatalf("refresh: %v", cmds)
	}
	path := m.getModulePath("extra")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(m.RepoDir, "custom.repo")
	writeRollbackFixture(t, other, "[timescaledb]\nbaseurl=https://private.example\n")
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-approved duplicate repository ID")
	}
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	writeRollbackFixture(t, path, strings.ReplaceAll(string(original), "enabled=1", "enabled=0"))
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-enabled disabled repository")
	}
	writeRollbackFixture(t, path, string(original))
	writeRollbackFixture(t, m.Map["timescaledb"].signingKeys[0].path(config.DistroEL), "unreviewed key")
	if len(m.refreshCommands()) != 1 {
		t.Fatal("auto-approved modified key bytes")
	}
}
