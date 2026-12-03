package repo

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
	"pig/internal/output"
)

func TestLocalRepoAdminIP(t *testing.T) {
	t.Setenv("admin_ip", "203.0.113.1")
	for _, tc := range []struct{ typ, code, line, trust string }{
		{config.DistroEL, "el9", "baseurl=http://HOST/pigsty", "gpgcheck=0"},
		{config.DistroDEB, "d12", "deb [trusted=yes] http://HOST/pigsty ./", "[trusted=yes]"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			m := setupAddKeyTest(t, tc.typ, tc.code, "aarch64")
			remote, loopback := "192.0.2.17", "127.0.0.1"
			for _, ip := range []*string{&remote, nil, &loopback} {
				result := ConfigureRepos([]string{"local"}, AddOptions{Region: "default", AdminIP: ip})
				if !result.Success {
					t.Fatal(result)
				}
				host := "127.0.0.1"
				if ip != nil {
					host = *ip
				}
				body, err := os.ReadFile(m.getModulePath("local"))
				if err != nil {
					t.Fatal(err)
				}
				want := strings.ReplaceAll(tc.line, "HOST", host)
				if !strings.Contains(string(body), want+"\n") || !strings.Contains(string(body), tc.trust) {
					t.Fatalf("want %q with %q in %q", want, tc.trust, body)
				}
			}
		})
	}
}

func TestInvalidRepoAdminIPBeforeReplacement(t *testing.T) {
	orig := newAddRepoManager
	t.Cleanup(func() { newAddRepoManager = orig })
	newAddRepoManager = func(...string) (*Manager, error) {
		t.Fatal("invalid address reached catalog or repository operations")
		return nil, nil
	}
	for _, value := range []string{"", "  ", "repo.example.org", "192.0.2.10:80", "::1", "::ffff:192.0.2.1", "192.0.2.1\nother"} {
		result := ConfigureRepos([]string{"local"}, AddOptions{AdminIP: &value, Remove: true, Update: true})
		if result.Code != output.CodeRepoInvalidArgs || result.Success {
			t.Fatalf("invalid admin IP %q: %+v", value, result)
		}
	}
}

func TestLocalReplacementRequiresFreshMetadata(t *testing.T) {
	for _, tool := range []string{"dnf", "yum"} {
		t.Run(tool, func(t *testing.T) {
			m, dir := setupAddRollbackTest(t)
			m.UpdateCmd = []string{tool, "makecache"}
			var refreshes [][]string
			runAddRepoCommand = func(args []string) error {
				if args[0] != tool {
					return runRepoTestCommand(args)
				}
				refreshes = append(refreshes, slices.Clone(args))
				if slices.Contains(args, "--setopt=pigsty-local.skip_if_unavailable=0") {
					return errors.New("repository unavailable")
				}
				return nil
			}
			original := filepath.Join(dir, "site.repo")
			writeRollbackFixture(t, original, "# existing source\n")
			res := ConfigureRepos([]string{"local"}, AddOptions{Region: "default", Remove: true, Update: true})
			if res.Code != output.CodeRepoCacheUpdateFailed || res.Success {
				t.Fatalf("unreachable sole repository: %+v, refreshes: %v", res, refreshes)
			}
			assertRollbackFixture(t, original, "# existing source\n")
			if _, err := os.Stat(m.getModulePath("local")); !os.IsNotExist(err) {
				t.Fatalf("failed replacement left a local source: %v", err)
			}
			if tool == "yum" {
				if len(refreshes) != 2 || !slices.Equal(refreshes[0], []string{"yum", "--disablerepo=*", "--enablerepo=pigsty-local", "clean", "metadata"}) {
					t.Fatalf("Yum must discard stale metadata for the local repo: %v", refreshes)
				}
			} else if len(refreshes) != 1 || !slices.Contains(refreshes[0], "--refresh") {
				t.Fatalf("DNF must revalidate cached metadata: %v", refreshes)
			}
			for _, tc := range []struct {
				modules []string
				replace bool
			}{{[]string{"local"}, false}, {[]string{"local", "node"}, true}} {
				refreshes = nil
				result := ConfigureRepos(tc.modules, AddOptions{Region: "default", Update: true, Remove: tc.replace})
				if !result.Success || len(refreshes) != 1 || !slices.Equal(refreshes[0], m.UpdateCmd) {
					t.Fatalf("modules %v replace=%v: %+v, refreshes: %v", tc.modules, tc.replace, result, refreshes)
				}
			}
		})
	}
}

func TestRepoAdminIPRetainedAPTTrust(t *testing.T) {
	m := setupAPTTrustTest(t, "d12")
	const legacy = "- {name: pigsty-local, module: local, releases: [12], arch: [aarch64], baseurl: {default: 'http://${admin_ip}/pigsty ./'}}"
	if err := m.LoadData([]byte(legacy)); err != nil {
		t.Fatal(err)
	}
	ip := "192.0.2.42"
	other := filepath.Join(m.RepoDir, "admin.list")
	const retained = "deb [trusted=no] http://192.0.2.42/pigsty ./\n"
	writeRollbackFixture(t, other, retained)
	result := ConfigureRepos([]string{"local"}, AddOptions{AdminIP: &ip, Region: "default"})
	if result.Success || !strings.Contains(result.Message, "APT trust conflict") {
		t.Fatalf("expected conflict for the rendered address: %+v", result)
	}
	assertRollbackFixture(t, other, retained)
	if _, err := os.Stat(m.getModulePath("local")); !os.IsNotExist(err) {
		t.Fatalf("conflict wrote local.list: %v", err)
	}
	if result := ConfigureRepos([]string{"local"}, AddOptions{Region: "europe"}); !result.Success {
		t.Fatal(result)
	}
	if got := m.Map["pigsty-local"].Meta["trusted"]; got != "yes" {
		t.Fatalf("legacy catalog inherited trusted=%q", got)
	}
}

func TestRepoAdminIPCustomURLs(t *testing.T) {
	m := setupAddKeyTest(t, config.DistroEL, "el9", "aarch64")
	const catalog = `- {name: pigsty-local, module: local, releases: [9], arch: [aarch64], baseurl: {default: 'file:///www/pigsty'}}
- {name: custom, module: local, releases: [9], arch: [aarch64], baseurl: {default: 'https://repo.example.org/$releasever', europe: 'http://${admin_ip}/mirror/$basearch'}, meta: {gpgcheck: 1}}
`
	if err := m.LoadData([]byte(catalog)); err != nil {
		t.Fatal(err)
	}
	ip := "198.51.100.17"
	for _, tc := range []struct{ region, expected string }{
		{"europe", "http://198.51.100.17/mirror/$basearch"},
		{"default", "https://repo.example.org/$releasever"},
	} {
		if result := ConfigureRepos([]string{"local"}, AddOptions{Region: tc.region, AdminIP: &ip}); !result.Success {
			t.Fatal(result)
		}
		body, err := os.ReadFile(m.getModulePath("local"))
		for _, want := range []string{"baseurl=file:///www/pigsty", "gpgcheck=0", "baseurl=" + tc.expected, "gpgcheck=1"} {
			if err != nil || !strings.Contains(string(body), want+"\n") {
				t.Fatalf("want %q in %q, err=%v", want, body, err)
			}
		}
	}
}
