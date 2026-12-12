package pgbackrest

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestLsResultBackupEmbedsNativePgBackRestJSON(t *testing.T) {
	configPath := writePgBackRestConfig(t, `
[global]
repo1-path=/backup

[pg-meta]
pg1-path=/pg/data
pg1-port=5432
`)
	installFakePgBackRest(t, samplePgBackRestInfoJSON)
	withDirectDBSU(t, "testuser")

	result := LsResult(&Config{ConfigPath: configPath, DbSU: "testuser"}, &LsOptions{Type: "backup"})
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if !result.Success {
		t.Fatalf("expected success result, got %v", result)
	}

	out, err := result.JSON()
	if err != nil {
		t.Fatalf("result JSON failed: %v", err)
	}
	if strings.Contains(string(out), "captured_output") {
		t.Fatalf("pb list structured output should not expose captured_output: %s", out)
	}

	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal result json failed: %v", err)
	}
	data := decoded["data"].(map[string]any)
	if data["type"] != "backup" {
		t.Fatalf("data.type = %v, want backup", data["type"])
	}
	backups, ok := data["backups"].([]any)
	if !ok {
		t.Fatalf("data.backups should be native array, got %T", data["backups"])
	}
	if len(backups) != 1 {
		t.Fatalf("backup stanza count = %d, want 1", len(backups))
	}
	first := backups[0].(map[string]any)
	if first["name"] != "pg-meta" {
		t.Fatalf("backup stanza name = %v, want pg-meta", first["name"])
	}
}

func TestLsResultRepoParsesConfigWithoutSecrets(t *testing.T) {
	configPath := writePgBackRestConfig(t, `
[global]
repo1-type=s3
repo1-s3-bucket=pgsql
repo1-s3-endpoint=sss.pigsty
repo1-s3-key=AKIA...
repo1-s3-key-secret=super-secret
repo2-path=/backup

[pg-meta]
pg1-path=/pg/data
`)

	result := LsResult(&Config{ConfigPath: configPath, DbSU: "testuser"}, &LsOptions{Type: "repo"})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got %v", result)
	}
	out, err := result.JSON()
	if err != nil {
		t.Fatalf("result JSON failed: %v", err)
	}
	if strings.Contains(string(out), "super-secret") || strings.Contains(string(out), "AKIA") {
		t.Fatalf("repo list should not leak credential fields: %s", out)
	}

	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal result json failed: %v", err)
	}
	data := decoded["data"].(map[string]any)
	repos, ok := data["repositories"].([]any)
	if !ok {
		t.Fatalf("data.repositories should be array, got %T", data["repositories"])
	}
	if len(repos) != 2 {
		t.Fatalf("repo count = %d, want 2", len(repos))
	}
	repo1 := repos[0].(map[string]any)
	if repo1["name"] != "repo1" || repo1["type"] != "s3" {
		t.Fatalf("repo1 parsed incorrectly: %v", repo1)
	}
	if repo1["bucket"] != "pgsql" || repo1["endpoint"] != "sss.pigsty" || repo1["uri"] != "s3://pgsql" {
		t.Fatalf("repo1 location fields parsed incorrectly: %v", repo1)
	}
	repo2 := repos[1].(map[string]any)
	if repo2["type"] != "posix" || repo2["path"] != "/backup" {
		t.Fatalf("repo2 parsed incorrectly: %v", repo2)
	}
}

func TestLsResultStanzaParsesConfig(t *testing.T) {
	configPath := writePgBackRestConfig(t, `
[global]
repo1-path=/backup

[pg-meta]
pg1-path=/pg/data
pg1-port=5432

[pg-test]
pg1-path=/data/test
`)

	result := LsResult(&Config{ConfigPath: configPath, DbSU: "testuser"}, &LsOptions{Type: "stanza"})
	if result == nil || !result.Success {
		t.Fatalf("expected success result, got %v", result)
	}
	out, err := result.JSON()
	if err != nil {
		t.Fatalf("result JSON failed: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(out, &decoded); err != nil {
		t.Fatalf("unmarshal result json failed: %v", err)
	}
	data := decoded["data"].(map[string]any)
	stanzas, ok := data["stanzas"].([]any)
	if !ok {
		t.Fatalf("data.stanzas should be array, got %T", data["stanzas"])
	}
	if len(stanzas) != 2 {
		t.Fatalf("stanza count = %d, want 2", len(stanzas))
	}
	first := stanzas[0].(map[string]any)
	if first["name"] != "pg-meta" || first["pg_path"] != "/pg/data" || first["pg_port"] != "5432" {
		t.Fatalf("first stanza parsed incorrectly: %v", first)
	}
	second := stanzas[1].(map[string]any)
	if second["name"] != "pg-test" || second["pg_path"] != "/data/test" || second["pg_port"] != "5432" {
		t.Fatalf("second stanza parsed incorrectly: %v", second)
	}
}

func TestNormalizeLsTypeRejectsUndeclaredSynonyms(t *testing.T) {
	for _, listType := range []string{"", "backup", "repo", "stanza"} {
		if _, err := normalizeLsType(&LsOptions{Type: listType}); err != nil {
			t.Fatalf("normalizeLsType(%q) should be accepted: %v", listType, err)
		}
	}
	for _, listType := range []string{"cluster", "cls"} {
		if _, err := normalizeLsType(&LsOptions{Type: listType}); err == nil {
			t.Fatalf("normalizeLsType(%q) should reject non-contract synonym", listType)
		}
	}
}

func writePgBackRestConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "pgbackrest.conf")
	if err := os.WriteFile(path, []byte(strings.TrimSpace(content)+"\n"), 0o644); err != nil {
		t.Fatalf("write config failed: %v", err)
	}
	return path
}

func installFakePgBackRest(t *testing.T, stdout string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "pgbackrest")
	script := "#!/bin/sh\ncat <<'JSON'\n" + stdout + "\nJSON\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake pgbackrest failed: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func withDirectDBSU(t *testing.T, user string) {
	t.Helper()
	orig := config.CurrentUser
	config.CurrentUser = user
	t.Cleanup(func() { config.CurrentUser = orig })
}

func TestStanzaListingAndTargetSelection(t *testing.T) {
	cfg := &Config{ConfigPath: writePgBackRestConfig(t, `[global]
repo1-path=/backup
[two]
pg1-path=/first
pg2-path=/second
[one]
[two]
pg1-path=/third
`)}
	names, err := ListStanzaNames(cfg.ConfigPath, cfg.DbSU)
	if err != nil || !slices.Equal(names, []string{"two", "one", "two"}) {
		t.Fatalf("stanza names = %v, %v", names, err)
	}
	rows, err := loadStanzaList(cfg)
	want := []StanzaListItem{
		{Name: "two", PGPath: "/first", PGPort: "5432"},
		{Name: "one", PGPort: "5432"},
		{Name: "two", PGPath: "/third", PGPort: "5432"},
	}
	if err != nil || !slices.Equal(rows, want) {
		t.Fatalf("listed stanzas = %+v, %v", rows, err)
	}
	effective, err := GetEffectiveConfig(cfg)
	if err != nil || effective.Stanza != "two" {
		t.Fatalf("automatic stanza = %+v, %v", effective, err)
	}
	if target := GetPgPathFromConfig(cfg.ConfigPath, effective.Stanza, cfg.DbSU); target != "/first" {
		t.Fatalf("restore target path = %q", target)
	}
	cfg.ConfigPath = writePgBackRestConfig(t, "[global]\nrepo1-path=/backup")
	if rows, err := loadRepoList(cfg); err != nil || len(rows) != 1 {
		t.Fatalf("repository list without stanza = %+v, %v", rows, err)
	}
	if _, err := GetEffectiveConfig(cfg); !errors.Is(err, ErrStanzaNotFound) {
		t.Fatalf("operation with missing stanza = %v", err)
	}
}

func TestConfigReadAsDBSUPreservesNativePath(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(target, "child"), filepath.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}
	path := dir + "/current/../pgbackrest.conf"
	if err := os.WriteFile(path, []byte("[selected]"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); !os.IsPermission(err) {
		t.Skip("permission fallback requires an unprivileged filesystem user")
	}
	withDirectDBSU(t, "fixture-caller")
	t.Setenv("PIG_TEST_NATIVE_PATH", path)
	sudo := `#!/bin/sh
if [ "$1" = "-n" ]; then shift; fi
[ "$#" = 6 ] && [ "$1" = "-H" ] && [ "$2" = "-u" ] && [ "$3" = "fixture-dbsu" ] &&
  [ "$4" = "--" ] && [ "$5" = "cat" ] && [ "$6" = "$PIG_TEST_NATIVE_PATH" ] || exit 1
printf '[selected]\npg1-path=/fixture/data\n'
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(sudo), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if got := GetPgPathFromConfig(path, "selected", "fixture-dbsu"); got != "/fixture/data" {
		t.Fatalf("target from native config path = %q", got)
	}
}

func TestStanzaListMatchesFirstRestorePathAndItsPort(t *testing.T) {
	for _, tc := range []struct{ config, path, port string }{
		{"pg2-port=5402\npg1-path=/one\npg2-path=/two\npg1-port=5401\n", "/one", "5401"},
		{"pg2-port=5402\npg2-path=/two\npg1-path=/one\npg1-port=5401\n", "/two", "5402"},
		{"pg-path=/legacy\npg1-port=5401\n", "/legacy", "5401"},
		{"pg2-path=/two\npg1-port=5401\n", "/two", "5432"},
	} {
		cfg := &Config{ConfigPath: writePgBackRestConfig(t, "[demo]\n"+tc.config), Stanza: "demo"}
		rows, err := loadStanzaList(cfg)
		if err != nil || len(rows) != 1 || rows[0].PGPath != tc.path || rows[0].PGPort != tc.port {
			t.Fatalf("config %q: rows=%+v, err=%v", tc.config, rows, err)
		}
		opts := &RestoreOptions{Default: true}
		if plan := BuildRestorePlan(cfg, opts); plan.Affects[0].Name != tc.path {
			t.Fatalf("config %q: plan=%+v", tc.config, plan.Affects)
		}
		if args := buildRestoreArgs(cfg, opts, ""); !slices.Contains(args, "--pg1-path="+tc.path) {
			t.Fatalf("config %q: args=%q", tc.config, args)
		}
	}
}
