package repo

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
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
	origManager, origRun, origImport := newAddRepoManager, runAddRepoCommand, importRPMKeys
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch, config.ConfigDir = origType, origCode, origArch, origDir
		newAddRepoManager, runAddRepoCommand, importRPMKeys = origManager, origRun, origImport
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
	importRPMKeys = func([]string) error { t.Fatal("unexpected global RPM import"); return nil }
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
		var imported []string
		importRPMKeys = func(args []string) error {
			imported = args
			_, err := os.Stat(key)
			return err
		}
		opts := AddOptions{Region: "default"}
		if result := ConfigureRepos([]string{"private"}, opts); result.Success {
			t.Fatal("accepted absent key")
		}
		writeRollbackFixture(t, key, "administrator key")
		if result := ConfigureRepos([]string{"private"}, opts); !result.Success {
			t.Fatal(result)
		}
		if typ == config.DistroEL && !slices.Equal(imported, []string{"rpm", "--import", "--", key}) {
			t.Fatalf("import: %v", imported)
		}
		assertRollbackFixture(t, key, "administrator key")
	}
}
