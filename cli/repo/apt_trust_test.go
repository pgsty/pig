package repo

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/config"
)

func setupAPTTrustTest(t *testing.T, code string) *Manager {
	t.Helper()
	t.Setenv("PIG_NO_SUDO", "1")
	m := setupAddKeyTest(t, config.DistroDEB, code, "aarch64")
	oldCodename := config.OSVersionCode
	t.Cleanup(func() { config.OSVersionCode = oldCodename })
	config.OSVersionCode = "bookworm"
	if code == "u24" {
		config.OSVersionCode = "noble"
	}
	m.RepoDir = filepath.Join(t.TempDir(), "sources.list.d")
	m.BackupDir = filepath.Join(m.RepoDir, "backup")
	if err := os.Mkdir(m.RepoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return m
}

func freshAPTManager(t *testing.T, previous *Manager) *Manager {
	t.Helper()
	m, err := NewManager()
	if err != nil {
		t.Fatal(err)
	}
	m.RepoDir, m.BackupDir, m.UpdateCmd = previous.RepoDir, previous.BackupDir, previous.UpdateCmd
	newAddRepoManager = func(...string) (*Manager, error) { return m, nil }
	return m
}

func TestAPTTrustBootThenAddIsIdempotent(t *testing.T) {
	for _, code := range []string{"d12", "u24"} {
		t.Run(code, func(t *testing.T) {
			m := setupAPTTrustTest(t, code)
			boot := ConfigureRepos([]string{"all"}, AddOptions{Region: "default"})
			if !boot.Success {
				t.Fatal(boot)
			}
			before := make(map[string]string)
			for _, module := range []string{"infra", "pgsql", "node"} {
				content, err := os.ReadFile(m.getModulePath(module))
				if err != nil {
					t.Fatal(err)
				}
				before[module] = string(content)
			}
			var generated string
			for i := 0; i < 2; i++ {
				m = freshAPTManager(t, m)
				result := ConfigureRepos([]string{"pigsty"}, AddOptions{Region: "default"})
				if !result.Success {
					t.Fatal(result)
				}
				for module, content := range before {
					assertRollbackFixture(t, m.getModulePath(module), content)
				}
				content, err := os.ReadFile(m.getModulePath("pigsty"))
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(content), "trusted=") || strings.Count(string(content), "signed-by="+m.Map["pigsty-infra"].Meta["signed-by"]) != 2 {
					t.Fatalf("boot trust policy changed: %s", content)
				}
				if i > 0 && string(content) != generated {
					t.Fatal("repeated add changed generated definitions")
				}
				generated = string(content)
			}
		})
	}
}

func TestAPTTrustRetainedSource(t *testing.T) {
	for _, tc := range []struct{ name, file, content string }{
		{"legacy bypass", "retained.list", "deb [trusted=yes] https://repo.pigsty.io/apt/infra generic main"},
		{"unscoped", "../sources.list", "deb https://repo.pigsty.io/apt/infra/ generic main"},
		{"different key", "custom.sources", "Types: deb-src\nURIs: https://repo.pigsty.io/apt/infra\nSuites: generic\nComponents: other\nSigned-By: /custom/key.asc"},
		{"enabled", "custom.sources", "Enabled: yes\nTypes: deb\nURIs: https://repo.pigsty.io/apt/infra\nSuites: generic\nComponents: main\nTrusted: yes"},
		{"inline key", "custom.sources", "Types: deb\nURIs: https://repo.pigsty.io/apt/infra/\nSuites: generic\nComponents: main\nSigned-By:\n -----BEGIN PGP PUBLIC KEY BLOCK-----\n .\n inline-key-data\n -----END PGP PUBLIC KEY BLOCK-----"},
		{"allow insecure", "custom.list", "deb [signed-by=KEY allow-insecure=yes] https://repo.pigsty.io/apt/infra/ generic main"},
		{"quoted bypass", "custom.list", `deb [arch="arm64 amd64" signed-by="KEY" trusted="yes"] https://repo.pigsty.io/apt/infra/ generic main`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := setupAPTTrustTest(t, "d12")
			key := m.Map["pigsty-infra"].Meta["signed-by"]
			content := strings.ReplaceAll(tc.content, "KEY", key) + "\n"
			path := filepath.Join(m.RepoDir, tc.file)
			writeRollbackFixture(t, path, content)
			result := ConfigureRepos([]string{"infra"}, AddOptions{Region: "default", Update: true})
			if result.Success || !strings.Contains(result.Message, path) || strings.Contains(result.Message, "inline-key-data") {
				t.Fatal(result)
			}
			assertRollbackFixture(t, path, content)
			if _, err := os.Stat(key); !os.IsNotExist(err) {
				t.Fatalf("conflict installed key: %v", err)
			}
		})
	}
}

func TestAPTTrustMigratesSelectedOverlapsTogether(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	old := "deb [trusted=yes] https://repo.pigsty.io/apt/infra/ generic main\n"
	for _, name := range []string{"infra", "pigsty"} {
		writeRollbackFixture(t, m.getModulePath(name), old)
	}
	result := ConfigureRepos([]string{"infra"}, AddOptions{Region: "default"})
	if result.Success {
		t.Fatal("inherited old bypass")
	}
	result = ConfigureRepos([]string{"infra", "pigsty"}, AddOptions{Region: "default"})
	if !result.Success {
		t.Fatal(result)
	}
	for _, name := range []string{"infra", "pigsty"} {
		body, err := os.ReadFile(m.getModulePath(name))
		if err != nil || !strings.Contains(string(body), "signed-by=") || strings.Contains(string(body), "trusted=yes") {
			t.Fatalf("migration: %s, %v", body, err)
		}
	}
}

func TestAPTTrustUnrelatedAndDisabledSources(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	fixtures := map[string]string{
		"quoted.list":    `deb [arch="amd64 arm64" comment="spaced # value"] https://unrelated.example/apt stable main` + "\n",
		"old.list.save":  "deb [trusted=yes] https://repo.pigsty.io/apt/infra/ generic main\n",
		"different.list": "deb [trusted=yes] https://repo.pigsty.io/apt/infra/ another main\n",
	}
	for _, value := range []string{"no", "false", "0", "OFF", "disable", "without", "00", "-0", "0x0"} {
		fixtures["disabled.sources"] += "Enabled: " + value + "\nTypes: deb\nURIs: https://repo.pigsty.io/apt/infra/\nSuites: generic\nComponents: main\nTrusted: yes\n\n"
	}
	for name, body := range fixtures {
		writeRollbackFixture(t, filepath.Join(m.RepoDir, name), body)
	}
	if result := ConfigureRepos([]string{"infra"}, AddOptions{Region: "default"}); !result.Success {
		t.Fatal(result)
	}
	for name, body := range fixtures {
		assertRollbackFixture(t, filepath.Join(m.RepoDir, name), body)
	}
}

func TestAPTTrustDistributionArchive(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	root := filepath.Dir(m.RepoDir)
	source := filepath.Join(root, "sources.list")
	r := m.Map["base"]
	gpg := r.Meta["signed-by"]
	pgp := strings.TrimSuffix(gpg, ".gpg") + ".pgp"
	if err := os.Rename(gpg, pgp); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pgp, gpg); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ options, want string }{
		{"", ""}, {"[signed-by=" + gpg + "] ", gpg}, {"[signed-by=" + pgp + "] ", pgp},
	} {
		m = freshAPTManager(t, m)
		entry := "deb " + tc.options + "http://deb.debian.org/debian bookworm main\n"
		writeRollbackFixture(t, source, entry)
		result := ConfigureRepos([]string{"node"}, AddOptions{Region: "default"})
		if !result.Success {
			t.Fatal(result)
		}
		content, err := os.ReadFile(m.getModulePath("node"))
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parseAPTList(string(content))
		if err != nil || len(parsed) < 2 || parsed[0].trust["signed-by"] != tc.want || parsed[1].trust["signed-by"] != pgp {
			t.Fatalf("unexpected archive policy: %s, %v", content, err)
		}
		assertRollbackFixture(t, source, entry)
	}
	for _, options := range []string{"trusted=yes", "allow-insecure=yes", "signed-by=/etc/vendor.asc", "signed-by=" + gpg + " trusted=yes"} {
		writeRollbackFixture(t, source, "deb ["+options+"] http://deb.debian.org/debian bookworm main\n")
		if result := ConfigureRepos([]string{"node"}, AddOptions{Region: "default"}); result.Success {
			t.Fatalf("accepted conflicting distribution policy %q", options)
		}
	}
	m.Map["base"].BaseURL["china"] = "https://private.example/debian bookworm main"
	writeRollbackFixture(t, source, "deb https://private.example/debian bookworm main\n")
	if result := ConfigureRepos([]string{"node"}, AddOptions{Region: "china"}); result.Success {
		t.Fatal("adopted global trust for a custom mirror")
	}
	if err := os.Remove(gpg); err != nil {
		t.Fatal(err)
	}
	writeRollbackFixture(t, gpg, "independent archive keyring")
	m = freshAPTManager(t, m)
	if got := m.Map["base"].Meta["signed-by"]; got != gpg {
		t.Fatalf("selected unrelated keyring %s instead of %s", got, gpg)
	}
	writeRollbackFixture(t, source, "deb [signed-by="+pgp+"] http://deb.debian.org/debian bookworm main\n")
	if result := ConfigureRepos([]string{"node"}, AddOptions{Region: "default"}); result.Success {
		t.Fatal("accepted distinct distribution keyrings with similar filenames")
	}
}

func TestAPTTrustSameReleaseWithDifferentRequestedKeys(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	original := m.Map["pigsty-infra"]
	other := *original
	other.Name = "other"
	other.Meta = maps.Clone(original.Meta)
	other.Meta["signed-by"] = "/custom/key.asc"
	m.Map["other"] = &other
	m.Module["other"] = []string{"other"}
	if result := ConfigureRepos([]string{"infra", "other"}, AddOptions{Region: "default", Remove: true}); result.Success || !strings.Contains(result.Message, "conflicting APT trust") {
		t.Fatal(result)
	}
}

// Set PIG_APT_TEST_IMAGE to an existing Debian/Ubuntu Docker image on hosts
// without apt-get. The container has no network, a read-only root and fixture
// mount, and a private /tmp; it runs only the real APT source parser.
func runAPTParser(t *testing.T, root string) ([]byte, error) {
	t.Helper()
	fixtureRoot := root
	var prefix []string
	command := "apt-get"
	if image := os.Getenv("PIG_APT_TEST_IMAGE"); image != "" {
		command = "docker"
		fixtureRoot = "/fixtures"
		prefix = []string{"run", "--rm", "--network", "none", "--read-only", "--tmpfs", "/tmp:rw,nosuid,nodev", "--mount", "type=bind,src=" + root + ",dst=/fixtures,readonly", "--entrypoint", "apt-get", image}
	} else if _, err := exec.LookPath(command); err != nil {
		t.Skip("real APT parser unavailable; set PIG_APT_TEST_IMAGE to an existing Docker image")
	}
	args := append(prefix, "indextargets", "-o", "Dir::Etc::sourcelist="+fixtureRoot+"/sources.list", "-o", "Dir::Etc::sourceparts="+fixtureRoot+"/sources.list.d", "-o", "Dir::Etc::main=/dev/null", "-o", "Dir::Etc::parts=-", "-o", "Dir::State="+fixtureRoot+"/state", "-o", "Dir::Cache="+fixtureRoot+"/cache", "-o", "Debug::NoLocking=1")
	return exec.Command(command, args...).CombinedOutput()
}

func TestAPTParserTrustAfterBoot(t *testing.T) {
	for _, code := range []string{"d12", "u24"} {
		t.Run(code, func(t *testing.T) {
			m := setupAPTTrustTest(t, code)
			root := filepath.Dir(m.RepoDir)
			result := ConfigureRepos([]string{"all"}, AddOptions{Region: "default"})
			if !result.Success {
				t.Fatal(result)
			}
			m = freshAPTManager(t, m)
			for _, name := range m.Module["pigsty"] {
				m.Map[name].Meta["trusted"] = "yes"
			}
			// Reproduce the old writer before invoking the corrected workflow.
			if err := m.AddModule("pigsty"); err != nil {
				t.Fatal(err)
			}
			out, err := runAPTParser(t, root)
			if err == nil || !strings.Contains(string(out), "Conflicting values set for option Trusted") {
				t.Fatalf("original conflict not reproduced: %v\n%s", err, out)
			}
			if err := os.Remove(m.getModulePath("pigsty")); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				m = freshAPTManager(t, m)
				result = ConfigureRepos([]string{"pigsty"}, AddOptions{Region: "default"})
				if !result.Success {
					t.Fatal(result)
				}
				out, err = runAPTParser(t, root)
				if err != nil {
					t.Fatalf("APT parser failed after add %d: %v\n%s", i+1, err, out)
				}
			}
		})
	}
}

func TestAPTParserRetainedDeb822AndRootList(t *testing.T) {
	m := setupAPTTrustTest(t, "u24")
	root := filepath.Dir(m.RepoDir)
	key := m.Map["pigsty-infra"].Meta["signed-by"]
	mainSource := "deb-src [arch=arm64 signed-by=" + key + "] https://repo.pigsty.io/apt/infra generic other\n"
	deb822 := "Types: deb\nURIs: https://repo.pigsty.io/apt/infra/\nSuites: generic\nComponents: main\nSigned-By: " + key + "\n"
	writeRollbackFixture(t, filepath.Join(root, "sources.list"), mainSource)
	writeRollbackFixture(t, filepath.Join(m.RepoDir, "custom.sources"), deb822)
	result := ConfigureRepos([]string{"infra"}, AddOptions{Region: "default"})
	if !result.Success {
		t.Fatal(result)
	}
	if out, err := runAPTParser(t, root); err != nil {
		t.Fatalf("APT parser rejected inherited Deb822/root policy: %v\n%s", err, out)
	}
	assertRollbackFixture(t, filepath.Join(root, "sources.list"), mainSource)
	assertRollbackFixture(t, filepath.Join(m.RepoDir, "custom.sources"), deb822)
}

func TestAPTSignedByFingerprintsAndSubkeyQualifiers(t *testing.T) {
	const (
		pgdgFpr    = "B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8"
		grafanaSub = "b53ae77badb630a683046005963fa27710458545!"
		otherFpr   = "9592A7BC7A682E7333376E09E7935D8DB9BD8B20"
	)

	m := setupAPTTrustTest(t, "d13")
	root := filepath.Dir(m.RepoDir)
	keyring := filepath.Join(t.TempDir(), "review.asc")
	writeRollbackFixture(t, keyring, "armored public key")

	catalog := `- {name: audit-pgdg, module: audit, releases: [13], arch: [aarch64], baseurl: {default: 'http://apt.postgresql.org/pub/repos/apt/ trixie-pgdg main'}, meta: {signed-by: '` + keyring + `, ` + pgdgFpr + `'}}
- {name: audit-grafana, module: audit, releases: [13], arch: [aarch64], baseurl: {default: 'https://apt.grafana.com stable main'}, meta: {signed-by: '` + keyring + ` ` + grafanaSub + `'}}
- {name: fpr-only, module: fpronly, releases: [13], arch: [aarch64], baseurl: {default: 'https://fpr.example.org/deb stable main'}, meta: {signed-by: '` + pgdgFpr + `!'}}`
	writeRollbackFixture(t, filepath.Join(config.ConfigDir, "repo.yml"), catalog)
	m = freshAPTManager(t, m)

	info := GetRepoInfo([]string{"audit"})
	if !info.Success {
		t.Fatal(info)
	}
	previews := info.Data.(*RepoInfoData).Repos
	if len(previews) != 2 {
		t.Fatalf("expected both repository previews, got %d", len(previews))
	}

	// Matching retained Deb822 source with lowercase fingerprint should reconcile cleanly.
	retainedGrafana := "Types: deb\nURIs: https://apt.grafana.com/\nSuites: stable\nComponents: beta\nSigned-By: " + keyring + "\n " + grafanaSub + "\n"
	writeRollbackFixture(t, filepath.Join(m.RepoDir, "grafana-extra.sources"), retainedGrafana)

	res := ConfigureRepos([]string{"audit", "fpronly"}, AddOptions{Region: "default"})
	if !res.Success {
		t.Fatalf("ConfigureRepos rejected valid APT fingerprints: %+v", res)
	}

	auditBody, err := os.ReadFile(m.getModulePath("audit"))
	if err != nil {
		t.Fatal(err)
	}
	for _, preview := range previews {
		if preview.Content == "" || !strings.Contains(string(auditBody), preview.Content+"\n") {
			t.Errorf("repository %s preview differs from its written definition:\n%s\n%s", preview.Name, preview.Content, auditBody)
		}
	}
	for _, want := range []string{
		"signed-by=" + keyring + "," + pgdgFpr,
		"signed-by=" + keyring + "," + strings.ToUpper(grafanaSub),
	} {
		if !strings.Contains(string(auditBody), want) {
			t.Fatalf("generated audit.list missing %q:\n%s", want, auditBody)
		}
	}
	fprBody, err := os.ReadFile(m.getModulePath("fpronly"))
	if err != nil || !strings.Contains(string(fprBody), "signed-by="+pgdgFpr+"!") {
		t.Fatalf("generated fpronly.list missing exact fingerprint:\n%s (%v)", fprBody, err)
	}

	// Conflicting fingerprint in retained source must fail closed without dropping fingerprint scope.
	conflictPath := filepath.Join(m.RepoDir, "pgdg-conflict.list")
	writeRollbackFixture(t, conflictPath, "deb [signed-by="+keyring+","+otherFpr+"] http://apt.postgresql.org/pub/repos/apt/ trixie-pgdg 18\n")
	m = freshAPTManager(t, m)
	if conflict := ConfigureRepos([]string{"audit"}, AddOptions{Region: "default"}); conflict.Success || !strings.Contains(conflict.Message, conflictPath) {
		t.Fatalf("expected fingerprint mismatch conflict, got: %+v", conflict)
	}
	// APT treats Signed-By as an ordered sequence, even for the same keys.
	writeRollbackFixture(t, conflictPath, "deb [signed-by="+pgdgFpr+","+keyring+"] http://apt.postgresql.org/pub/repos/apt/ trixie-pgdg 19\n")
	m = freshAPTManager(t, m)
	conflict := ConfigureRepos([]string{"audit"}, AddOptions{Region: "default"})
	if conflict.Success || !strings.Contains(conflict.Message, conflictPath) {
		t.Fatalf("accepted a reordered Signed-By from a retained source: %+v", conflict)
	}
	assertRollbackFixture(t, m.getModulePath("audit"), string(auditBody))
	if err := os.Remove(conflictPath); err != nil {
		t.Fatal(err)
	}

	// Missing keyring file alongside a valid fingerprint must still fail closed.
	missingKey := filepath.Join(t.TempDir(), "absent.asc")
	badFileCatalog := `- {name: missing-file, module: badfile, releases: [13], arch: [aarch64], baseurl: {default: 'https://missing.example.org/deb stable main'}, meta: {signed-by: '` + missingKey + `,` + pgdgFpr + `'}}`
	writeRollbackFixture(t, filepath.Join(config.ConfigDir, "repo.yml"), badFileCatalog)
	m = freshAPTManager(t, m)
	if bad := ConfigureRepos([]string{"badfile"}, AddOptions{Region: "default"}); bad.Success {
		t.Fatalf("expected missing keyring file to fail even with valid fingerprint: %+v", bad)
	}

	// Malformed fingerprints (short key ID, 0x prefix, relative file, trailing comma) must fail closed.
	for _, invalid := range []string{
		"ACCC4CF8",
		"7FCC7D46ACCC4CF8",
		"0x" + pgdgFpr,
		"relative/review.asc",
		keyring + ",",
	} {
		badCatalog := `- {name: bad-ref, module: badref, releases: [13], arch: [aarch64], baseurl: {default: 'https://bad.example.org/deb stable main'}, meta: {signed-by: '` + invalid + `'}}`
		writeRollbackFixture(t, filepath.Join(config.ConfigDir, "repo.yml"), badCatalog)
		m = freshAPTManager(t, m)
		if bad := ConfigureRepos([]string{"badref"}, AddOptions{Region: "default"}); bad.Success {
			t.Fatalf("accepted invalid signed-by reference %q", invalid)
		}
	}

	// Exercise real APT parser when available.
	if out, err := runAPTParser(t, root); err != nil {
		t.Fatalf("real APT parser rejected generated fingerprint sources: %v\n%s", err, out)
	}
}
