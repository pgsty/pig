package repo

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func withELConfig(t *testing.T, major int, version, versionFull string) {
	t.Helper()
	originalOSType := config.OSType
	originalOSCode := config.OSCode
	originalOSArch := config.OSArch
	originalOSMajor := config.OSMajor
	originalOSVersion := config.OSVersion
	originalOSVersionFull := config.OSVersionFull
	t.Cleanup(func() {
		config.OSType = originalOSType
		config.OSCode = originalOSCode
		config.OSArch = originalOSArch
		config.OSMajor = originalOSMajor
		config.OSVersion = originalOSVersion
		config.OSVersionFull = originalOSVersionFull
	})
	config.OSType = config.DistroEL
	config.OSCode = "el" + version
	config.OSArch = "x86_64"
	config.OSMajor = major
	config.OSVersion = version
	config.OSVersionFull = versionFull
}

func newELManager(major string) *Manager {
	return &Manager{
		OsDistroCode: "el" + major,
		OsType:       config.DistroEL,
		OsArch:       "x86_64",
	}
}

func TestNewManagerUsesDNFForEL(t *testing.T) {
	for _, version := range []string{"8", "9", "10"} {
		t.Run("el"+version, func(t *testing.T) {
			withELConfig(t, GetMajorVersionFromCode("el"+version), version, version+".0")
			m, err := NewManager()
			if err != nil {
				t.Fatalf("NewManager returned error: %v", err)
			}
			if want := []string{"dnf", "makecache"}; !reflect.DeepEqual(m.UpdateCmd, want) {
				t.Fatalf("EL%s update command = %v, want %v", version, m.UpdateCmd, want)
			}
		})
	}
}

func TestNewManagerKeepsYumForEL7Maintenance(t *testing.T) {
	withELConfig(t, 7, "7", "7.9")
	m, err := NewManager()
	if err != nil {
		t.Fatalf("NewManager returned error: %v", err)
	}
	if want := []string{"yum", "makecache"}; !reflect.DeepEqual(m.UpdateCmd, want) {
		t.Fatalf("EL7 update command = %v, want %v", m.UpdateCmd, want)
	}
}

func TestNewManagerUsesNativeAPTUpdate(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroDEB, "d13", "aarch64")
	if want := []string{"apt-get", "update"}; !slices.Equal(m.UpdateCmd, want) {
		t.Fatalf("APT update command = %v, want %v", m.UpdateCmd, want)
	}
}

func TestELRepoModuleHotfixesAreOptIn(t *testing.T) {
	withELConfig(t, 9, "9", "9.6")
	m := newELManager("9")
	data := []byte(`
- name: appstream
  description: EL AppStream
  module: node
  releases: [8, 9, 10]
  arch: [x86_64, aarch64]
  baseurl: { default: "https://example.com/appstream" }
- name: custom-hotfix
  description: Custom Hotfix
  module: extra
  releases: [8, 9, 10]
  arch: [x86_64, aarch64]
  baseurl: { default: "https://example.com/hotfix" }
  meta: { module_hotfixes: "1" }
`)

	if err := m.LoadData(data); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}
	appstream := m.Map["appstream"]
	if appstream == nil {
		t.Fatal("appstream repository not loaded")
	}
	if _, ok := appstream.Meta["module_hotfixes"]; ok {
		t.Fatalf("appstream unexpectedly enables module_hotfixes: %#v", appstream.Meta)
	}
	if strings.Contains(appstream.Content(), "module_hotfixes=") {
		t.Fatalf("appstream content unexpectedly disables native module filtering:\n%s", appstream.Content())
	}

	hotfix := m.Map["custom-hotfix"]
	if hotfix == nil {
		t.Fatal("custom hotfix repository not loaded")
	}
	if got := hotfix.Meta["module_hotfixes"]; got != "1" {
		t.Fatalf("custom hotfix module_hotfixes = %q, want 1", got)
	}
	if !strings.Contains(hotfix.Content(), "module_hotfixes=1") {
		t.Fatalf("custom hotfix content missing explicit opt-in:\n%s", hotfix.Content())
	}
}

func TestEL7DropsModuleHotfixesFromSharedRepo(t *testing.T) {
	withELConfig(t, 7, "7", "7.9")
	m := newELManager("7")
	data := []byte(`
- name: shared-hotfix
  description: Shared Hotfix
  module: extra
  releases: [7, 8, 9, 10]
  arch: [x86_64, aarch64]
  baseurl: { default: "https://example.com/$releasever/$basearch" }
  meta: { module_hotfixes: "1", priority: "11" }
`)

	if err := m.LoadData(data); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}
	repository := m.Map["shared-hotfix"]
	if repository == nil {
		t.Fatal("shared EL repository not loaded on EL7")
	}
	if _, ok := repository.Meta["module_hotfixes"]; ok {
		t.Fatalf("EL7 repository unexpectedly retains module_hotfixes: %#v", repository.Meta)
	}
	if got := repository.Meta["priority"]; got != "11" {
		t.Fatalf("EL7 repository priority = %q, want 11", got)
	}
	if strings.Contains(repository.Content(), "module_hotfixes=") {
		t.Fatalf("EL7 content unexpectedly renders module_hotfixes:\n%s", repository.Content())
	}
}

func TestEmbeddedELCatalogModuleHotfixPolicy(t *testing.T) {
	withELConfig(t, 9, "9", "9.6")
	m := newELManager("9")
	if err := m.LoadData(nil); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}

	for _, name := range []string{"baseos", "appstream", "extras", "crb", "epel"} {
		repository := m.Map[name]
		if repository == nil {
			t.Fatalf("system repository %s not loaded", name)
		}
		if _, ok := repository.Meta["module_hotfixes"]; ok {
			t.Errorf("system repository %s unexpectedly enables module_hotfixes", name)
		}
	}

	// nginx, percona, mysql and redis ship packages that AppStream also offers as
	// module streams, so they opt in like Pigsty's repo_upstream defaults do.
	for _, name := range []string{"pigsty-local", "pigsty-infra", "pigsty-pgsql", "pgdg-common", "pgdg18", "pgdg19", "pgdg20-beta", "nginx", "percona", "mysql", "redis"} {
		repository := m.Map[name]
		if repository == nil {
			t.Fatalf("hotfix repository %s not loaded", name)
		}
		if got := repository.Meta["module_hotfixes"]; got != "1" {
			t.Errorf("repository %s module_hotfixes = %q, want 1", name, got)
		}
	}
	if got, want := m.Module["pgdg"], []string{"pgdg-common", "pgdg19", "pgdg18", "pgdg17", "pgdg16", "pgdg15"}; !slices.Equal(got, want) {
		t.Fatalf("EL pgdg module = %v, want %v", got, want)
	}
	if got, want := m.Module["beta"], []string{"pgdg20-beta"}; !slices.Equal(got, want) {
		t.Fatalf("EL9 beta module = %v, want %v", got, want)
	}
}

// The embedded EL options follow Pigsty's production repo_upstream defaults.
func TestEmbeddedELCatalogFollowsPigstyRepoOptions(t *testing.T) {
	withELConfig(t, 9, "9", "9.6")
	m := newELManager("9")
	if err := m.LoadData(nil); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}

	appstream := m.Map["appstream"]
	if appstream == nil {
		t.Fatal("appstream repository not loaded")
	}
	// AppStream must not shadow the PGDG server and libpq packages.
	if !strings.Contains(appstream.Content(), "\nexcludepkgs=postgresql* libpq*\n") {
		t.Fatalf("appstream content missing PostgreSQL exclusion:\n%s", appstream.Content())
	}

	if epel := m.Map["epel"]; epel == nil || !strings.Contains(epel.Content(), "\nexcludepkgs=pgbouncer\n") {
		t.Fatal("EPEL must yield pgbouncer to the PostgreSQL repositories")
	}

	docker := m.Map["docker-ce"]
	if docker == nil {
		t.Fatal("docker-ce repository not loaded")
	}
	if got, ok := docker.Meta["priority"]; ok {
		t.Fatalf("docker-ce priority = %q, want unset", got)
	}
	if got := docker.Meta["skip_if_unavailable"]; got != "1" {
		t.Fatalf("docker-ce skip_if_unavailable = %q, want 1", got)
	}
}

func TestEmbeddedELRepositoryPriorities(t *testing.T) {
	for _, version := range []string{"8", "9", "10"} {
		for _, arch := range []string{"x86_64", "aarch64"} {
			t.Run("el"+version+"/"+arch, func(t *testing.T) {
				withELConfig(t, GetMajorVersionFromCode("el"+version), version, version+".0")
				config.OSArch = arch
				m := newELManager(version)
				m.OsArch = arch
				if err := m.LoadData(nil); err != nil {
					t.Fatal(err)
				}
				want := map[string]string{"pigsty-local": "1", "pigsty-pgsql": "10", "pigsty-infra": "20"}
				for _, name := range m.Module["pgdg"] {
					want[name] = "40"
				}
				for _, r := range m.List {
					if got := r.Meta["priority"]; got != want[r.Name] {
						t.Errorf("%s priority = %q, want %q", r.Name, got, want[r.Name])
					}
				}
			})
		}
	}
}

func TestEmbeddedEL8CatalogOmitsPGDG19(t *testing.T) {
	withELConfig(t, 8, "8", "8.10")
	m := newELManager("8")
	if err := m.LoadData(nil); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}
	if m.Map["pgdg19"] != nil || m.Map["pgdg20-beta"] != nil {
		t.Fatalf("EL8 unexpectedly loaded pgdg19/pgdg20-beta: pgdg19=%+v pgdg20-beta=%+v", m.Map["pgdg19"], m.Map["pgdg20-beta"])
	}
	if len(m.Module["beta"]) != 0 {
		t.Fatalf("EL8 beta module = %v, want empty", m.Module["beta"])
	}
	if m.Map["pgdg18"] == nil {
		t.Fatal("EL8 missing pgdg18")
	}
	if got, want := m.Module["pgdg"], []string{"pgdg-common", "pgdg18", "pgdg17", "pgdg16", "pgdg15"}; !slices.Equal(got, want) {
		t.Fatalf("EL8 pgdg module = %v, want %v", got, want)
	}
	if slices.Contains(m.Module["pgsql"], "pgdg19") || slices.Contains(m.Module["all"], "pgdg19") {
		t.Fatalf("EL8 modules unexpectedly advertise pgdg19: pgsql=%v all=%v", m.Module["pgsql"], m.Module["all"])
	}
	if !slices.Contains(m.Module["node"], "powertools") || slices.Contains(m.Module["node"], "crb") || slices.Contains(m.Module["node"], "security") {
		t.Fatalf("EL8 node module contains wrong platform repos: %v", m.Module["node"])
	}
}

func TestEmbeddedDEBCatalogModulesArePlatformFiltered(t *testing.T) {
	origType, origCode, origArch := config.OSType, config.OSCode, config.OSArch
	t.Cleanup(func() {
		config.OSType, config.OSCode, config.OSArch = origType, origCode, origArch
	})
	config.OSType, config.OSCode, config.OSArch = config.DistroDEB, "u24", "x86_64"
	m := &Manager{
		OsDistroCode: "u24",
		OsType:       config.DistroDEB,
		OsArch:       "x86_64",
	}
	if err := m.LoadData(nil); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}
	if got, want := m.Module["pgsql"], []string{"pigsty-pgsql", "pgdg"}; !slices.Equal(got, want) {
		t.Fatalf("Ubuntu 24 pgsql module = %v, want %v", got, want)
	}
	if got, want := m.Module["pgdg"], []string{"pgdg"}; !slices.Equal(got, want) {
		t.Fatalf("Ubuntu 24 pgdg module = %v, want %v", got, want)
	}
	if got, want := m.Module["beta"], []string{"pgdg-beta"}; !slices.Equal(got, want) {
		t.Fatalf("Ubuntu 24 beta module = %v, want %v", got, want)
	}
	if slices.Contains(m.Module["node"], "baseos") || slices.Contains(m.Module["node"], "crb") {
		t.Fatalf("Ubuntu 24 node module leaks EL repos: %v", m.Module["node"])
	}

	// Debian 11 omits pgdg-beta because bullseye-pgdg-testing/20 does not exist upstream.
	config.OSCode = "d11"
	d11 := &Manager{OsDistroCode: "d11", OsType: config.DistroDEB, OsArch: "x86_64"}
	if err := d11.LoadData(nil); err != nil {
		t.Fatalf("LoadData(d11) returned error: %v", err)
	}
	if pgdg := d11.Map["pgdg"]; pgdg == nil || pgdg.Key != "pgdg-apt" || !strings.Contains(pgdg.Content(), "https://apt-archive.postgresql.org/pub/repos/apt/ bullseye-pgdg main") {
		t.Fatal("Debian 11 needs the signed PGDG archive")
	}
	if len(d11.Module["beta"]) != 0 {
		t.Fatalf("Debian 11 beta module = %v, want empty", d11.Module["beta"])
	}
}

func TestEmbeddedEL7CatalogIsAvailableWithoutModuleHotfixes(t *testing.T) {
	withELConfig(t, 7, "7", "7.9")
	m := newELManager("7")
	if err := m.LoadData(nil); err != nil {
		t.Fatalf("LoadData returned error: %v", err)
	}

	if len(m.List) != 17 || len(m.Map) != 17 {
		t.Fatalf("EL7 repository count: list=%d map=%d, want 17", len(m.List), len(m.Map))
	}
	wantPriority := map[string]string{"pigsty-local": "1", "pigsty-pgsql": "11", "pigsty-infra": "12"}
	for _, repository := range m.List {
		if got := repository.Meta["priority"]; got != wantPriority[repository.Name] {
			t.Errorf("EL7 %s priority = %q, want %q", repository.Name, got, wantPriority[repository.Name])
		}
		if !slices.Contains(repository.Releases, 7) {
			t.Fatalf("non-EL7 repository loaded for EL7: %+v", repository)
		}
		if _, ok := repository.Meta["module_hotfixes"]; ok {
			t.Errorf("EL7 repository %s unexpectedly enables module_hotfixes", repository.Name)
		}
	}
	for _, name := range []string{"pigsty-local", "pigsty-infra", "pigsty-pgsql", "base", "epel", "pgdg-common", "pgdg15", "timescaledb", "grafana"} {
		if m.Map[name] == nil {
			t.Errorf("EL7 repository %s not loaded", name)
		}
	}
	for _, name := range []string{"mysql", "redis", "kubernetes"} {
		if m.Map[name] != nil {
			t.Errorf("removed optional EL7 repository %s unexpectedly loaded", name)
		}
	}
	if got, want := m.Module["pgdg"], []string{"pgdg-common", "pgdg15"}; !slices.Equal(got, want) {
		t.Fatalf("EL7 pgdg module = %v, want %v", got, want)
	}
	if got, want := m.Module["pgsql"], []string{"pigsty-pgsql", "pgdg-common", "pgdg15"}; !slices.Equal(got, want) {
		t.Fatalf("EL7 pgsql module = %v, want %v", got, want)
	}
	for _, mod := range []string{"mysql", "redis", "kube"} {
		if _, exists := m.Module[mod]; exists {
			t.Errorf("EL7 unexpectedly exposed unavailable module %s: %v", mod, m.Module[mod])
		}
	}
}
