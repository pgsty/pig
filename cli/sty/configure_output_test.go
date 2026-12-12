package sty

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pig/internal/output"
)

func TestConfigureProtectsExistingRevision(t *testing.T) {
	home := t.TempDir()
	restore := savePreflightHooks()
	t.Cleanup(restore)
	t.Setenv("PATH", t.TempDir())
	probes := 0
	regionDetectFn = func() string { probes++; return "default" }
	template := filepath.Join(home, "conf/slim.yml")
	setupFile(t, filepath.Join(home, "slim.yml"), "---\n")
	setupFile(t, template, setupTemplate+"    # 10.10.10.11: {}\n")
	for _, name := range []string{"pigsty.yml", "my candidate.yml"} {
		path := filepath.Join(home, name)
		setupFile(t, path, "local changes")
		opts := ConfigureOptions{PigstyHome: home, Mode: "slim", PrimaryIP: "192.0.2.1,192.0.2.2", Generate: true, NonInteractive: true, DisablePreflight: true, OutputFile: name}
		before := probes
		if r := ConfigureNative(opts); r.ExitCode() != 7 || setupRead(t, path) != "local changes" || probes != before {
			t.Fatal(r.Text())
		}
		opts.Force = true
		r := ConfigureNative(opts)
		if !r.Success || !strings.Contains(r.Text(), "1 of 2 IPs") || !strings.Contains(r.Text(), "--playbook slim.yml -H ") || !strings.Contains(r.Text(), " --plan") || probes != before+1 {
			t.Fatal(r.Text())
		}
		if name != "pigsty.yml" && (!strings.Contains(r.Text(), "pig inv diff '") || !strings.Contains(r.Text(), "-i '")) {
			t.Fatal(r.Text())
		}
		if data := r.Data.(*ConfigureData); data.HostCount != 1 || data.BoundIPs != 1 || data.Draft {
			t.Fatal(data)
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Fatal("output not private")
		}
	}
	for _, existed := range []bool{false, true} {
		dir := t.TempDir()
		path := filepath.Join(dir, "target.yml")
		if existed {
			setupFile(t, path, "old")
		}
		target, fail := prepareConfigureOutput(ConfigureOptions{Force: true}, template, path)
		if fail != nil {
			t.Fatal(fail)
		}
		setupFile(t, path, "concurrent change")
		if fail = target.publish([]byte("replacement")); fail == nil || fail.Code != output.CodeStyConfigureConflict || setupRead(t, path) != "concurrent change" {
			t.Fatal("lost concurrent edit", fail)
		}
		if items, _ := os.ReadDir(dir); len(items) != 1 {
			t.Fatal("staged secret retained")
		}
	}
	alias := filepath.Join(home, "link")
	if err := os.Symlink(filepath.Join(home, "pigsty.yml"), alias); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{template, alias, home} {
		if _, fail := prepareConfigureOutput(ConfigureOptions{Force: true}, template, path); fail == nil {
			t.Fatal("unsafe output", path)
		}
	}
}

func TestBootHonorsSelectedHome(t *testing.T) {
	setupBootTest(t)
	bootVerifyAnsible = func(context.Context) error { return nil }
	bootEnsurePigsty = func(context.Context, string) (pigstyInitOutcome, error) {
		t.Fatal("unexpected default initialization")
		return pigstyInitOutcome{}, nil
	}
	home := filepath.Join(t.TempDir(), "custom home")
	for _, next := range []string{"pig sty init", "pig sty conf -g", "pig inv summary"} {
		switch next {
		case "pig sty conf -g":
			setupFile(t, filepath.Join(home, "ansible.cfg"), "")
		case "pig inv summary":
			setupFile(t, filepath.Join(home, "pigsty.yml"), setupTemplate)
		}
		r := BootstrapNative(t.Context(), NativeBootstrapOptions{ProjectHome: home})
		if !r.Success || len(r.NextActions) != 1 || r.NextActions[0].Command != next+" -H '"+home+"'" || r.Data.(*BootData).PigstyHome != home {
			t.Fatalf("%+v %s", r, r.Text())
		}
	}
	if _, err := InitTarget(home, filepath.Join(home, "other")); err == nil {
		t.Fatal("conflicting home selectors accepted")
	}
	if got := InitNextActions(home)[0].Command; got != "pig sty boot -H '"+home+"'" {
		t.Fatal(got)
	}
}

func TestCandidateActionsKeepBothPaths(t *testing.T) {
	dir := t.TempDir()
	active := filepath.Join(dir, "active file.yml")
	candidate := filepath.Join(dir, "candidate.yml")
	setupFile(t, active, setupTemplate)
	d := ConfigureData{home: dir, defaultOutputPath: filepath.Join(dir, "pigsty.yml"), activeInventoryPath: active, OutputPath: candidate, Draft: true}
	actions := d.nextActions()
	if len(actions) != 2 || !actions[0].Required || actions[0].Command != "pig inv edit -H "+dir+" -i "+candidate ||
		actions[1].Command != "pig inv diff "+candidate+" -H "+dir+" -i '"+active+"'" {
		t.Fatal(actions)
	}
	if err := os.Chmod(active, 0700); err != nil {
		t.Fatal(err)
	}
	if actions := d.nextActions(); len(actions) != 1 || strings.Contains(actions[0].Command, "diff") {
		t.Fatal(actions)
	}
}

func TestConfigureCountsHostBindingsAcrossGaps(t *testing.T) {
	home := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	template := strings.Replace(setupTemplate, "10.10.10.10: {}", "10.10.10.10: {}\n        # 10.10.10.11: {}\n        10.10.10.12: {}", 1)
	setupFile(t, filepath.Join(home, "conf", "meta.yml"), template)
	r := ConfigureNative(ConfigureOptions{PigstyHome: home, Mode: "meta", Region: "default", Generate: true,
		PrimaryIP: "192.0.2.10,192.0.2.11,192.0.2.12", DisablePreflight: true, NonInteractive: true})
	if !r.Success {
		t.Fatal(r.Text())
	}
	d := r.Data.(*ConfigureData)
	if len(d.IPReplacements) != 3 || d.HostCount != 2 || d.BoundIPs != 2 || !strings.Contains(r.Text(), "2 of 3 IPs") || !strings.Contains(r.Text(), "--plan") {
		t.Fatal(r.Text())
	}
	if item, fail := inspectTemplate(home, "meta", 0, false); fail != nil || item.IPSlots != 1 || item.Hosts != 2 {
		t.Fatal(item, fail)
	}
}
