package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"go.yaml.in/yaml/v4"
)

func TestSaveLicenseKeepsSupplementarySettingsOutOfPrimaryFile(t *testing.T) {
	oldHome, oldDir, oldFile := HomeDir, ConfigDir, ConfigFile
	oldPigstyHome, oldPigstyConfig, oldSource := PigstyHome, PigstyConfig, PigstyInventorySource
	t.Cleanup(func() {
		HomeDir, ConfigDir, ConfigFile = oldHome, oldDir, oldFile
		PigstyHome, PigstyConfig, PigstyInventorySource = oldPigstyHome, oldPigstyConfig, oldSource
		viper.Reset()
	})
	viper.Reset()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".pig")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	primary := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(primary, []byte("region: original\nLicense: old\ncustom: {CaseSensitive: keep}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	extra := filepath.Join(home, "extra.yml")
	const supplement = "region: temporary\nextra_only: ephemeral\n"
	if err := os.WriteFile(extra, []byte(supplement), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIGSTY_CONFIG", extra)
	if err := InitConfigWithOptions("", "", InitOptions{CreateConfig: true, SkipEnvironment: true}); err != nil {
		t.Fatal(err)
	}
	if got := viper.GetString("region"); got != "temporary" {
		t.Fatalf("supplementary region=%q", got)
	}
	if err := SaveLicense("new-token"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(primary)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := yaml.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	nested, ok := saved["custom"].(map[string]any)
	if len(saved) != 3 || saved["region"] != "original" || saved["License"] != "new-token" || !ok || nested["CaseSensitive"] != "keep" {
		t.Fatalf("unrelated primary settings changed: %v", saved)
	}
	if got, err := os.ReadFile(extra); err != nil || string(got) != supplement {
		t.Fatalf("supplement changed: %q %v", got, err)
	}
	info, err := os.Stat(primary)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("primary file mode: %v %v", info, err)
	}
	if GetLicense() != "new-token" || viper.GetString("region") != "temporary" {
		t.Fatal("unexpected effective configuration after saving")
	}
	// A subsequent invalid on-disk configuration must survive a failed save.
	const broken = "custom: [\n"
	if err := os.WriteFile(primary, []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	if err := SaveLicense("unsaved"); err == nil {
		t.Fatal("expected an error for malformed primary config")
	}
	if got, err := os.ReadFile(primary); err != nil || string(got) != broken || GetLicense() != "new-token" {
		t.Fatalf("failed save changed file or effective license: %q %v", got, err)
	}
}

func TestConfigWithLicensePreservesExistingDocuments(t *testing.T) {
	for _, input := range []string{"", "# local settings", "---\n", "License: old\n---\nneighbor: keep\n"} {
		raw, err := configWithLicense([]byte(input), "test-token")
		if err != nil {
			t.Fatal(err)
		}
		var docs []map[string]string
		if err := yaml.Load(raw, &docs, yaml.WithAllDocuments()); err != nil {
			t.Fatal(err)
		}
		if len(docs) == 0 || docs[0]["license"] != "test-token" && docs[0]["License"] != "test-token" {
			t.Fatalf("updated license missing: %q", raw)
		}
		if strings.HasPrefix(input, "#") && !strings.Contains(string(raw), input) {
			t.Fatalf("lost config comment: %s", raw)
		}
		if strings.Contains(input, "neighbor") && (len(docs) != 2 || docs[1]["neighbor"] != "keep") {
			t.Fatalf("lost later document: %s", raw)
		}
	}
}

func TestInitConfigWithOptionsResetsViperBetweenHomes(t *testing.T) {
	oldHome, oldDir, oldFile := HomeDir, ConfigDir, ConfigFile
	oldPigstyHome, oldPigstyConfig, oldSource := PigstyHome, PigstyConfig, PigstyInventorySource
	t.Cleanup(func() {
		HomeDir, ConfigDir, ConfigFile = oldHome, oldDir, oldFile
		PigstyHome, PigstyConfig, PigstyInventorySource = oldPigstyHome, oldPigstyConfig, oldSource
		viper.Reset()
	})
	home1 := t.TempDir()
	if err := os.Mkdir(filepath.Join(home1, ".pig"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home1, ".pig", "config.yml"), []byte("license: home1-secret\nhome: "+filepath.Join(home1, "custom-pigsty")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home1)
	if err := InitConfigWithOptions("", "", InitOptions{CreateConfig: false, SkipEnvironment: true}); err != nil {
		t.Fatal(err)
	}
	if GetLicense() != "home1-secret" {
		t.Fatalf("home1 license = %q, want home1-secret", GetLicense())
	}

	home2 := t.TempDir()
	t.Setenv("HOME", home2)
	if err := InitConfigWithOptions("", "", InitOptions{CreateConfig: false, SkipEnvironment: true}); err != nil {
		t.Fatal(err)
	}
	if got := GetLicense(); got != "" {
		t.Fatalf("home2 leaked license = %q", got)
	}
	if got := PigstyHome; strings.HasPrefix(got, home1) {
		t.Fatalf("home2 leaked PigstyHome = %q", got)
	}
}
