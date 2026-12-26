package sty

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"pig/cli/get"
	invcli "pig/cli/inventory"
	"pig/cli/license"
	"pig/internal/config"
	"pig/internal/output"
)

const setupTemplate = `all:
  children:
    nodes:
      hosts:
        10.10.10.10: {}
  vars:
    admin_ip: 10.10.10.10
    pg_version: 18
    pg_admin_password: DBUser.DBA
    region: default
    domain: i.pigsty
`

func setupFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func setupRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func setupProjectFiles() map[string]string {
	return map[string]string{
		"ansible.cfg":               "[defaults]\ninventory = pigsty.yml\n",
		"deploy.yml":                "---\n",
		"roles/test/tasks/main.yml": "---\n",
		"bootstrap":                 "PIGSTY_VERSION=v4.7.0\n",
		"conf/meta.yml":             setupTemplate,
		"conf/ha/trio.yml":          strings.Replace(setupTemplate, "10.10.10.10: {}", "10.10.10.10: {}\n        10.10.10.11: {}\n        10.10.10.12: {}", 1),
	}
}

func setupArchive(t *testing.T, overrides map[string]string) []byte {
	t.Helper()
	files := map[string][]byte{"pigsty/pigsty.yml": []byte("release sample must never become live")}
	for name, body := range setupProjectFiles() {
		files["pigsty/"+name] = []byte(body)
	}
	for name, body := range overrides {
		files["pigsty/"+name] = []byte(body)
	}
	return createSymlinkTarball(t, "pigsty/conf/alias.yml", "meta.yml", files)
}

// Exercise the real native controller and Inventory check coordinators with
// isolated tools. No system repositories, network or real SSH are involved.
func setupFixture(t *testing.T, existing bool) SetupOptions {
	t.Helper()
	setupBootTest(t)
	t.Cleanup(savePreflightHooks())
	base := t.TempDir()
	t.Setenv("PIGSTY_INVENTORY", "")
	t.Setenv("HOME", base)
	t.Setenv("PATH", filepath.Join(base, "bin"))
	oldHome, oldValid := config.HomeDir, license.Manager.Valid
	oldBoot, oldCheck, oldReexec := setupBootstrap, setupCheck, setupReexec
	t.Cleanup(func() {
		config.HomeDir, license.Manager.Valid = oldHome, oldValid
		setupBootstrap, setupCheck, setupReexec = oldBoot, oldCheck, oldReexec
	})
	config.HomeDir, license.Manager.Valid = base, false
	bootEnsurePigsty = func(context.Context, string) (pigstyInitOutcome, error) {
		t.Fatal("setup invoked implicit init")
		return pigstyInitOutcome{}, nil
	}
	bootVerifyAnsible = func(context.Context) error { return nil }
	setupBootstrap = func(ctx context.Context, region string, keep, nonInteractive bool, _ *setupView) *output.Result {
		return BootstrapNative(ctx, NativeBootstrapOptions{Region: region, Keep: keep, ControllerOnly: true})
	}
	networkProbe = func(get.ProbeOptions) get.Network {
		return get.Network{Region: "default"}
	}
	for name, script := range map[string]string{
		"ansible-playbook": `[ "$#" = 1 ] && [ "$1" = "--version" ] || exit 95
echo "ansible-playbook [core 2.17.1]"`,
		"ssh": `[ "$1" = "-V" ] || exit 96
echo "OpenSSH_9.0"`,
		"ansible-inventory": `[ "$1" = "-i" ] && [ "$3" = "--list" ] && [ -s "$2" ] || exit 97
echo "private-fixture-output"`,
	} {
		path := filepath.Join(base, "bin", name)
		setupFile(t, path, "#!/bin/sh\n"+script+"\n")
		if err := os.Chmod(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	home := filepath.Join(base, "custom home")
	if existing {
		for name, body := range setupProjectFiles() {
			setupFile(t, filepath.Join(home, name), body)
		}
	}
	locale := true
	return SetupOptions{Init: InitOptions{TargetPath: home, DownloadDir: filepath.Join(base, "downloads")},
		Conf: ConfigureOptions{LocaleAvailable: &locale, CPUCount: 4, NonInteractive: true, DisablePreflight: true}}
}

func prepareFixture(t *testing.T, opts SetupOptions, args ...string) *Setup {
	t.Helper()
	s, fail := PrepareSetup(opts, args)
	if fail != nil {
		t.Fatalf("prepare failed: %+v", fail)
	}
	return s
}

func TestSetupInstallRepeatAndProtect(t *testing.T) {
	opts := setupFixture(t, false)
	home := opts.Init.TargetPath
	archive := filepath.Join(opts.Init.DownloadDir, "pigsty-v4.7.0.tgz")
	setupFile(t, archive, string(setupArchive(t, nil)))
	opts.Init.Mirror, opts.Keep, opts.Init.Version = true, true, "4.7"
	opts.Conf.PGVersion = "17"
	opts.Conf.Domain = "example.org"
	probes := 0
	networkProbe = func(o get.ProbeOptions) get.Network {
		probes++
		if !o.ChinaMirror {
			t.Fatal("mirror lost")
		}
		return get.Network{Region: "default", Versions: []get.VersionInfo{{Version: "v4.7.0"}}}
	}
	s := prepareFixture(t, opts, "meta", "10.0.0.10")
	if p := s.Plan(); !strings.Contains(p.Text(), "deferred") || !strings.Contains(p.Text(), "keep existing") || probes != 0 {
		t.Fatalf("unexpected plan %+v", p)
	}
	if r := s.Execute(t.Context(), false); r.ExitCode() != 7 || probes != 0 || len(r.NextActions) != 0 {
		t.Fatalf("no confirmation: %+v", r)
	}
	r := s.Execute(t.Context(), true)
	if !r.Success || probes != 1 || !s.data.LocalReady || !s.data.Changed || s.data.Version != "v4.7.0" || s.data.PGVersion != "17" {
		t.Fatalf("setup = %+v %+v", r, s.data)
	}
	path := filepath.Join(home, "pigsty.yml")
	before := setupRead(t, path)
	for _, want := range []string{"10.0.0.10", "pg_version: 17", "region: china", "example.org"} {
		if !strings.Contains(before, want) {
			t.Errorf("missing replacement: %s", want)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 || strings.Contains(before, "DBUser.DBA") {
		t.Fatal("unprotected or unrendered inventory")
	}
	if _, err := os.Stat(filepath.Join(config.HomeDir, "pigsty")); !os.IsNotExist(err) {
		t.Fatal("implicit second project")
	}
	payload, _ := json.Marshal(r)
	for _, bad := range []string{"private-fixture-output", "DBUser.DBA", "example.org", "10.0.0.10", "pg_admin_password"} {
		if strings.Contains(string(payload), bad) {
			t.Errorf("unexpected disclosure %q", bad)
		}
	}
	opts.Conf.PGVersion, opts.Conf.Domain = "", ""
	s = prepareFixture(t, opts)
	r = s.Execute(t.Context(), true)
	if !r.Success || s.data.Changed || !s.data.LocalReady || setupRead(t, path) != before || probes != 1 ||
		len(r.NextActions) != 2 || !strings.HasPrefix(r.NextActions[1].Command, "pig sty deploy ") {
		t.Fatalf("unexpected rerun: %+v %+v", r, s.data)
	}
	if _, failure := PrepareSetup(opts, []string{"meta"}); failure == nil || failure.ExitCode() != 9 {
		t.Fatal("explicit generation over an existing inventory accepted")
	}
}

func TestSetupForceAndLocalArchive(t *testing.T) {
	opts := setupFixture(t, true)
	home := opts.Init.TargetPath
	files := map[string]string{
		"pigsty.yml":           setupTemplate,
		"ansible.cfg":          "[defaults]\ninventory = ./pigsty.yml\n# custom\n",
		"files/pki/ca/ca.key":  "existing PKI",
		"files/ssh/id_ed25519": "existing private key",
		"local.txt":            "user file",
	}
	for name, body := range files {
		setupFile(t, filepath.Join(home, name), body)
	}
	setupFile(t, filepath.Join(bootRepoDir, "pigsty-v4.7.0.tgz"), string(setupArchive(t, map[string]string{
		"files/pki/ca/ca.key": "replace", "files/ssh/id_ed25519": "replace", "roles/test/tasks/main.yml": "updated",
	})))
	opts.Init.Force, opts.Init.Mirror = true, true
	networkProbe = func(get.ProbeOptions) get.Network { return get.Network{Source: get.ViaNA} }
	s := prepareFixture(t, opts)
	if r := s.Execute(t.Context(), true); !r.Success || s.data.LocalReady || !s.data.Changed ||
		len(r.NextActions) != 1 || !r.NextActions[0].Required || !strings.HasPrefix(r.NextActions[0].Command, "pig inv edit ") ||
		strings.Contains(r.Text(), "pig sty deploy") || strings.Contains(r.Text(), "optional") {
		t.Fatalf("force: %+v %+v", r, s.data)
	}
	for name, want := range files {
		if setupRead(t, filepath.Join(home, name)) != want {
			t.Errorf("overwrote %s", name)
		}
	}
	if setupRead(t, filepath.Join(home, "roles/test/tasks/main.yml")) != "updated" {
		t.Fatal("source not updated")
	}
	setupFile(t, filepath.Join(home, ".git", "HEAD"), "ref: refs/heads/main")
	if _, failure := PrepareSetup(opts, nil); failure == nil || failure.ExitCode() != 9 {
		t.Fatal("force on Git checkout accepted")
	}
	opts.Init.Force = false
	prepareFixture(t, opts)
}

func TestSetupTemplateAndAddressRules(t *testing.T) {
	opts := setupFixture(t, true)
	for _, args := range [][]string{
		{"../meta"}, {"10.0.0.1"}, {"meta", ""}, {"meta", "10.0.0.1,"}, {"meta", "10.0.0.1", "10.0.0.1"},
		{"meta", "bad"}, {"meta", "10.0.0.1,10.0.0.2"}, {"trio", "10.10.10.11"}, {"meta", "::ffff:10.0.0.1"},
		{"meta", "10.0.0.1,10.0.0.2,10.0.0.3,10.0.0.4,10.0.0.5,10.0.0.6,10.0.0.7,10.0.0.8,10.0.0.9,10.0.0.10,10.0.0.11"},
	} {
		if _, failure := PrepareSetup(opts, args); failure == nil || failure.ExitCode() != 2 {
			t.Errorf("accepted %v: %+v", args, failure)
		}
	}
	s := prepareFixture(t, opts, "trio", "10.0.0.10,10.0.0.11", "10.0.0.12")
	if s.data.Mode != "ha/trio" || len(s.ips) != 3 {
		t.Fatalf("resolution: %+v", s.data)
	}
	setupFile(t, filepath.Join(opts.Init.TargetPath, "conf/trio.yml"), setupTemplate)
	if prepareFixture(t, opts, "trio").data.Mode != "trio" {
		t.Fatal("root precedence")
	}
	if prepareFixture(t, opts, "./conf/ha/trio.yml").data.Mode != "ha/trio" {
		t.Fatal("explicit group ignored")
	}
	opts.Conf.Skip = true
	if _, failure := PrepareSetup(opts, []string{"meta", "10.0.0.10"}); failure == nil {
		t.Fatal("skip with IP accepted")
	}
	s = prepareFixture(t, opts)
	if r := s.Execute(t.Context(), true); !r.Success || s.data.LocalReady || !s.data.Changed {
		t.Fatalf("draft: %+v %+v", r, s.data)
	}
}

func TestSetupReleasePKIDirectories(t *testing.T) {
	opts := setupFixture(t, true)
	root := filepath.Join(opts.Init.TargetPath, "files", "pki")
	for _, dir := range []string{"ca", "pgsql", "etcd"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	setupFile(t, filepath.Join(root, ".gitkeep"), "")
	s := prepareFixture(t, opts)
	if err := os.Symlink("ca", filepath.Join(root, "README.md")); err != nil {
		t.Fatal(err)
	}
	if _, failure := PrepareSetup(opts, nil); failure == nil || failure.ExitCode() != 9 {
		t.Fatalf("accepted link in PKI: %+v", failure)
	}
	if err := os.Remove(filepath.Join(root, "README.md")); err != nil {
		t.Fatal(err)
	}
	setupFile(t, filepath.Join(root, "ca", "ca.key"), "preserve")
	if r := s.Execute(t.Context(), true); r.ExitCode() != 9 {
		t.Fatalf("accepted new key after preview: %+v", r)
	}
}

func TestSetupProtectsConfigurationSources(t *testing.T) {
	for _, test := range []struct {
		name, path, body string
		code             int
	}{
		{"alternate", "ansible.cfg", "[defaults]\ninventory=custom.yml\n", 9},
		{"ambiguous", "ansible.cfg", "[defaults]\ninventory=pigsty.yml\ninventory=custom.yml\n", 9},
		{"dynamic", "ansible.cfg", "[defaults]\ninventory=inventory.sh\n", 9},
		{"orphan PKI", "files/pki/ca.key", "preserve", 9},
		{"nested PKI", "files/pki/ca/ca.key", "preserve", 9},
		{"invalid existing", "pigsty.yml", "bad: [", 8},
		{"private template", "conf/meta.yml", strings.ReplaceAll(setupTemplate, "DBUser.DBA", "sentinel-private"), 9},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts := setupFixture(t, true)
			path := filepath.Join(opts.Init.TargetPath, test.path)
			setupFile(t, path, test.body)
			_, failure := PrepareSetup(opts, nil)
			if failure == nil || failure.ExitCode() != test.code || setupRead(t, path) != test.body {
				t.Fatalf("guard: %+v", failure)
			}
			raw, _ := json.Marshal(failure)
			if strings.Contains(string(raw), "sentinel-private") {
				t.Fatal("secret disclosed")
			}
		})
	}
}

func TestSetupStopsBeforePublication(t *testing.T) {
	for _, mode := range []string{"template", "bootstrap", "verify", "concurrent", "force"} {
		t.Run(mode, func(t *testing.T) {
			opts := setupFixture(t, mode == "concurrent" || mode == "force")
			home := opts.Init.TargetPath
			opts.Init.Force = mode == "force"
			setupFile(t, filepath.Join(bootRepoDir, "pigsty-v4.7.0.tgz"), string(setupArchive(t, nil)))
			var args = []string{"meta", "10.0.0.10"}
			if mode == "template" {
				args[0] = "absent"
			}
			s := prepareFixture(t, opts, args...)
			setupBootstrap = func(context.Context, string, bool, bool, *setupView) *output.Result {
				if mode == "template" {
					t.Fatal("boot before template checks")
				}
				if mode == "bootstrap" {
					return output.Fail(output.CodeStyBootstrapFailed, "private").WithData(&BootData{Changed: true, RepositoryRollback: "restored"})
				}
				return output.OK("ok", &BootData{Changed: true})
			}
			setupCheck = func(o invcli.CheckOptions) *output.Result {
				switch mode {
				case "concurrent":
					setupFile(t, s.data.Inventory, "created by user")
				case "force":
					setupFile(t, filepath.Join(home, "roles/test/tasks/main.yml"), "edited during setup")
				default:
					return output.Fail(output.CodeInventoryCheckValidationFailed, "private")
				}
				return output.OK("ok", nil)
			}
			r := s.Execute(t.Context(), true)
			if r.Success || s.data.LocalReady || strings.Contains(r.Message, "private") {
				t.Fatalf("failure: %+v", r)
			}
			if mode == "bootstrap" && (!s.data.Changed || s.data.RepositoryRollback != "restored") {
				t.Fatal("partial changes missing")
			}
			if mode == "concurrent" {
				if setupRead(t, s.data.Inventory) != "created by user" {
					t.Fatal("overwrote inventory")
				}
			} else if mode == "force" {
				if setupRead(t, filepath.Join(home, "roles/test/tasks/main.yml")) != "edited during setup" {
					t.Fatal("lost concurrent edit")
				}
			} else if _, err := os.Stat(home); !os.IsNotExist(err) {
				t.Fatal("failed install published Home")
			}
			if tmp, _ := filepath.Glob(filepath.Join(filepath.Dir(home), ".*.install-*")); len(tmp) != 0 {
				t.Fatal("leaked staging directory")
			}
		})
	}
}

func TestSetupOnlyElevatesBootstrap(t *testing.T) {
	setupFixture(t, false)
	bootEUID = func() int { return 501 }
	setupReexec = func(args []string, _ io.Writer, capture, nonInteractive bool) ReexecOutcome {
		if !reflect.DeepEqual(args, []string{"sty", SetupBootWorkerCommand, "--region", "china", "-o", "json", "--keep"}) || !capture || !nonInteractive {
			t.Fatalf("worker: %v", args)
		}
		body, _ := json.Marshal(output.OK("ok", &BootData{Kind: BootResultKind, Changed: true}))
		return ReexecOutcome{Output: body, Started: true}
	}
	if r := bootstrapController(t.Context(), "china", true, true, nil); !r.Success || !r.Data.(*BootData).Changed {
		t.Fatalf("child response: %+v", r)
	}
	setupReexec = func([]string, io.Writer, bool, bool) ReexecOutcome { return ReexecOutcome{Err: errors.New("denied")} }
	if r := bootstrapController(t.Context(), "china", false, true, nil); r.ExitCode() != 3 {
		t.Fatalf("denied: %+v", r)
	}
}

func TestSetupDefaultsAndNonInteractiveSelection(t *testing.T) {
	opts := setupFixture(t, true)
	goosFn = func() string { return "linux" }
	errWriter = io.Discard
	localIPv4CandidatesFn = func() []localIPv4Candidate { return []localIPv4Candidate{{IP: "10.20.0.1"}, {IP: "10.20.0.2"}} }
	boot := setupBootstrap
	setupBootstrap = func(context.Context, string, bool, bool, *setupView) *output.Result {
		t.Fatal("ambiguous address reached bootstrap")
		return nil
	}
	s := prepareFixture(t, opts)
	if r := s.Execute(t.Context(), true); r.ExitCode() != 2 {
		t.Fatalf("ambiguous IP: %+v", r)
	}
	localIPv4CandidatesFn = func() []localIPv4Candidate { return nil }
	s = prepareFixture(t, opts)
	if r := s.Execute(t.Context(), true); r.ExitCode() != 2 {
		t.Fatalf("missing IP: %+v", r)
	}
	setupBootstrap = boot
	localIPv4CandidatesFn = func() []localIPv4Candidate { return []localIPv4Candidate{{IP: "10.10.10.50"}} }
	s = prepareFixture(t, opts)
	r := s.Execute(t.Context(), true)
	if !r.Success || !s.data.LocalReady || s.data.Mode != "meta" || !strings.Contains(setupRead(t, s.data.Inventory), "10.10.10.50") {
		t.Fatalf("automatic configuration: %+v %+v", r, s.data)
	}
}

func TestSetupCredentialChoices(t *testing.T) {
	for _, generate := range []bool{true, false} {
		t.Run(map[bool]string{true: "rotate", false: "preserve"}[generate], func(t *testing.T) {
			opts := setupFixture(t, true)
			setupFile(t, filepath.Join(opts.Init.TargetPath, "conf/meta.yml"), strings.ReplaceAll(setupTemplate, "DBUser.DBA", "private-sentinel"))
			opts.GenerateSet, opts.Conf.Generate = true, generate
			s := prepareFixture(t, opts, "meta", "10.10.0.1")
			r := s.Execute(t.Context(), true)
			b, _ := json.Marshal(r)
			if !r.Success || strings.Contains(string(b), "private-sentinel") || strings.Contains(setupRead(t, s.data.Inventory), "private-sentinel") == generate {
				t.Fatalf("credential choice ignored: %+v", r)
			}
			if _, fail := PrepareSetup(opts, nil); fail == nil || fail.ExitCode() != 9 {
				t.Fatal("explicit --generate on reuse")
			}
		})
	}
}

func TestSetupPreflightGuards(t *testing.T) {
	opts := setupFixture(t, true)
	home := opts.Init.TargetPath
	for _, name := range []string{"pigsty.yml", "conf/escape.yml"} {
		outside := filepath.Join(config.HomeDir, "outside.yml")
		setupFile(t, outside, setupTemplate)
		link := filepath.Join(home, name)
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		var args []string
		if name != "pigsty.yml" {
			args = []string{"escape"}
		}
		if _, failure := PrepareSetup(opts, args); failure == nil || failure.ExitCode() != 9 {
			t.Fatalf("accepted link: %s", name)
		}
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
	}
	opts.Init.Version = "4.6"
	if _, failure := PrepareSetup(opts, nil); failure == nil || failure.ExitCode() != 9 {
		t.Fatalf("version conflict: %+v", failure)
	}
	opts.Init.Version = "4.7.0"
	prepareFixture(t, opts)
	license.Manager.Valid = true
	opts.Init.Force = true
	networkProbe = func(get.ProbeOptions) get.Network { t.Fatal("network before EULA"); return get.Network{} }
	if r := prepareFixture(t, opts).Execute(t.Context(), true); r.Code != output.CodeStyInitEULARequired {
		t.Fatalf("Pro confirmation: %+v", r)
	}
}

func TestSetupAnsibleRejectionAndDependency(t *testing.T) {
	for _, name := range []string{"missing", "rejected"} {
		t.Run(name, func(t *testing.T) {
			opts := setupFixture(t, true)
			tool := filepath.Join(config.HomeDir, "bin", "ansible-inventory")
			if name == "missing" {
				if err := os.Remove(tool); err != nil {
					t.Fatal(err)
				}
			} else {
				setupFile(t, tool, "#!/bin/sh\necho 'private-diagnostic' >&2\nexit 1\n")
			}
			s := prepareFixture(t, opts, "meta", "10.0.0.10")
			r := s.Execute(t.Context(), true)
			b, _ := json.Marshal(r)
			if r.Success || strings.Contains(string(b), "private-diagnostic") || (name == "missing" && r.ExitCode() != 4) {
				t.Fatalf("ansible %s: %+v", name, r)
			}
			if _, err := os.Stat(s.data.Inventory); !os.IsNotExist(err) {
				t.Fatal("unverified inventory was published")
			}
			if matches, _ := filepath.Glob(filepath.Join(s.data.Home, ".pigsty-*")); len(matches) > 0 {
				t.Fatal("temporary credential file leaked")
			}
		})
	}
}

func TestSetupRechecksSelectedTemplate(t *testing.T) {
	opts := setupFixture(t, true)
	s := prepareFixture(t, opts, "trio", "10.0.0.10,10.0.0.11,10.0.0.12")
	setupFile(t, filepath.Join(s.data.Home, "conf", "trio.yml"), setupTemplate)
	networkProbe = func(get.ProbeOptions) get.Network {
		t.Fatal("network probe after project changed")
		return get.Network{}
	}
	if r := s.Execute(t.Context(), true); r.ExitCode() != 9 {
		t.Fatalf("changed template precedence: %+v", r)
	}
	s = prepareFixture(t, opts, "meta", "10.0.0.10")
	setupFile(t, filepath.Join(s.data.Home, "conf", "meta.yml"), setupTemplate+"# changed\n")
	if r := s.Execute(t.Context(), true); r.ExitCode() != 9 {
		t.Fatalf("changed template: %+v", r)
	}
}

func TestSetupBindsDeclaredHostsOnly(t *testing.T) {
	for _, tc := range []struct {
		name, extra      string
		ips              []string
		hosts, remaining int
	}{
		{"one", "\n        # 10.10.10.11: {}\n        # 10.10.10.12: {}", []string{"192.0.2.1", "192.0.2.2"}, 1, -1},
		{"partial", "\n        10.10.10.11: {}\n        10.10.10.12: {}", []string{"192.0.2.1"}, 3, 2},
		{"citus", "\n        10.10.10.21: {}\n        10.10.10.22: {}", []string{"192.0.2.1"}, 3, 2},
		{"full", "\n        10.10.10.11: {}\n        10.10.10.12: {}", []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"}, 3, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := setupFixture(t, true)
			home := opts.Init.TargetPath
			opts.Init.Mirror = true
			networkProbe = func(get.ProbeOptions) get.Network { return get.Network{} }
			setupFile(t, filepath.Join(home, "conf/test.yml"), strings.Replace(setupTemplate, "10.10.10.10: {}", "10.10.10.10: {}"+tc.extra, 1))
			s, failure := PrepareSetup(opts, append([]string{"test"}, tc.ips...))
			if tc.remaining < 0 {
				if failure == nil || failure.ExitCode() != 2 || !strings.Contains(failure.Message, "accepts 1") {
					t.Fatalf("extra IP accepted: %v", failure)
				}
				return
			}
			if failure != nil {
				t.Fatal(failure)
			}
			plan := s.Plan().Text()
			draft := tc.remaining != 0
			if !strings.Contains(plan, hostCount(tc.hosts)) || draft != strings.Contains(plan, "2 example host addresses") {
				t.Fatal(plan)
			}
			if r := s.Execute(t.Context(), true); !r.Success || s.data.LocalReady == draft || s.data.Hosts != tc.hosts || strings.Contains(r.Text(), "pig sty deploy") == draft {
				t.Fatalf("unexpected result: %s", r.Text())
			}
			r := invcli.Check(invcli.CheckOptions{Home: home, Path: s.data.Inventory, Profiles: []string{"ansible"}})
			if draft != (r.Code == output.CodeInventoryDraft) || r.Data.(*invcli.CheckData).Ready != s.data.LocalReady {
				t.Fatalf("check: %s", r.Text())
			}
		})
	}
}

func TestSetupVerificationHintNeverCopiesRawFindings(t *testing.T) {
	for _, tc := range []struct{ path, code, want string }{
		{"ansible-playbook", "CHECK_TOOL_VERSION_TIMEOUT", "ansible-playbook --version timed out"},
		{"ssh", "CHECK_TOOL_VERSION_FAILED", "ssh -V failed"},
		{"PRIVATE_SENTINEL", "CHECK_TOOL_MISSING", "local verification failed"},
		{"PRIVATE_SENTINEL", "CHECK_ANSIBLE_TIMEOUT", "ansible-inventory timed out"},
	} {
		r := output.Fail(output.CodeInventoryCheckProbeFailed, "PRIVATE_SENTINEL")
		r.Data = &invcli.CheckData{Findings: []invcli.Finding{{Path: tc.path, Code: tc.code, ResultCode: r.Code, Message: "PRIVATE_SENTINEL"}}}
		if msg := setupCheckHint(r); !strings.Contains(msg, tc.want) || strings.Contains(msg, "PRIVATE_SENTINEL") {
			t.Fatal(msg)
		}
	}
}

func TestProjectMajorAcrossTemplateSetupAndConfigure(t *testing.T) {
	for _, tc := range []struct {
		name, pin, requested, want string
	}{
		{"pg18-template", "18", "", "18"},
		{"pg19-template", "19", "", "19"},
		{"unpinned-template", "", "", ""},
		{"explicit-override", "19", "18", "18"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := setupFixture(t, true)
			home := opts.Init.TargetPath
			decl := "    pg_packages: [pgsql-main]\n"
			if tc.pin != "" {
				decl += "    pg_version: " + tc.pin + "\n"
			}
			setupFile(t, filepath.Join(home, "conf/meta.yml"), strings.Replace(setupTemplate, "    pg_version: 18\n", decl, 1))
			opts.Conf.PGVersion = tc.requested
			s := prepareFixture(t, opts)
			_, action := s.Confirmation()
			if s.data.PGVersion != tc.want || tc.want != "" && (!strings.Contains(action, "PG "+tc.want) || !strings.Contains(s.configurationPlan(), "PG "+tc.want)) {
				t.Fatalf("setup selected %q, action %q, want %q", s.data.PGVersion, action, tc.want)
			}
			list := Templates(home, "meta", tc.requested)
			if !list.Success || formatOptionalPGVersion(list.Data.(*TemplateData).Templates[0].PGVersion) != tc.want {
				t.Fatalf("unexpected template major for %s", tc.name)
			}
			conf := opts.Conf
			conf.PigstyHome, conf.OutputFile = home, filepath.Join(t.TempDir(), "candidate.yml")
			conf.Mode, conf.Region, conf.Skip = "meta", "default", true
			r := ConfigureNative(conf)
			if !r.Success || r.Data.(*ConfigureData).EffectivePGVersion != tc.want {
				t.Fatalf("configure major mismatch, code %d", r.Code)
			}
			body := setupRead(t, conf.OutputFile)
			if tc.want == "" && strings.Contains(body, "pg_version:") || tc.want != "" && !strings.Contains(body, "pg_version: "+tc.want) {
				t.Fatalf("unexpected rendered major for %s", tc.name)
			}
		})
	}
}

func TestSetupPreservesExistingInventory(t *testing.T) {
	opts := setupFixture(t, true)
	home := opts.Init.TargetPath
	setupFile(t, filepath.Join(home, "conf/meta.yml"), strings.Replace(setupTemplate, "pg_version: 18", "pg_version: 19", 1))
	path := filepath.Join(home, "pigsty.yml")
	setupFile(t, path, setupTemplate)
	s := prepareFixture(t, opts)
	if !s.reuse || s.data.PGVersion != "" || !s.Execute(t.Context(), true).Success || setupRead(t, path) != setupTemplate {
		t.Fatal("setup did not preserve the PG 18 inventory")
	}
	opts.Conf.PGVersion = "19"
	if _, fail := PrepareSetup(opts, nil); fail == nil || fail.ExitCode() != 9 || setupRead(t, path) != setupTemplate {
		t.Fatal("setup accepted a version change on an existing inventory")
	}
}
