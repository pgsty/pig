package sty

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"pig/internal/output"
)

func TestTemplateCatalogIsLocalAndUsesRenderer(t *testing.T) {
	home := t.TempDir()
	if r := Templates(home, "infra", "17"); r.ExitCode() != 2 || !strings.Contains(r.Message, "template --pg 17") {
		t.Fatal(r.Text())
	}
	r := Templates(home, "trio", "17")
	if !r.Success || r.Data.(*TemplateData).Source != "examples" || r.Data.(*TemplateData).Templates[0].IPSlots != 3 {
		t.Fatal(r.Text())
	}
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatal("catalog changed project")
	}
	for name, body := range setupProjectFiles() {
		setupFile(t, filepath.Join(home, name), body)
	}
	for _, name := range []string{"slim", "infra", "rich", "supabase", "vibe", "pg19"} {
		source := setupTemplate
		if name == "pg19" {
			source = strings.Replace(source, "pg_version: 18", "pg_version: 19", 1)
		}
		setupFile(t, filepath.Join(home, "conf", name+".yml"), source+"    # PRIVATE_SENTINEL 10.10.10.11: {}\n")
	}
	setupFile(t, filepath.Join(home, "conf", "bad.yml"), "all: [PRIVATE_SENTINEL")
	setupFile(t, filepath.Join(home, "outside.yml"), "PRIVATE_SENTINEL")
	if err := os.Symlink("../outside.yml", filepath.Join(home, "conf/escape.yml")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("meta.yml", filepath.Join(home, "conf/alias.yml")); err != nil {
		t.Fatal(err)
	}
	r = Templates(home, "", "")
	b, _ := json.Marshal(r)
	if !r.Success || r.Data.(*TemplateData).Skipped != 2 || len(r.Data.(*TemplateData).Templates) != 9 || strings.Contains(string(b), "PRIVATE_SENTINEL") {
		t.Fatal(r.Text())
	}
	for _, tc := range []struct {
		name, pg, play string
		slots          int
	}{
		{"trio", "17", "deploy.yml", 3}, {"./conf/slim.yml", "", "slim.yml", 1}, {"infra", "", "infra.yml", 1}, {"alias", "", "deploy.yml", 1}, {"supabase", "19", "deploy.yml", 1}, {"vibe", "", "deploy.yml", 1},
	} {
		r := Templates(home, tc.name, tc.pg)
		if !r.Success {
			t.Fatal(r.Text())
		}
		item := r.Data.(*TemplateData).Templates[0]
		if item.Playbook != tc.play || item.IPSlots != tc.slots || item.Hosts != tc.slots || tc.pg != "" && !slices.Contains(item.SupportedPG, item.PGVersion) {
			t.Fatal(r.Text())
		}
	}
	for _, tc := range [][2]string{{"escape", ""}, {"rich", "20"}, {"pg19", "17"}, {"not-there", ""}, {"infra", "17"}, {"../meta", ""}, {"bad", ""}, {"meta", "abc"}} {
		if result := Templates(home, tc[0], tc[1]); result.Success || strings.Contains(result.Text(), "PRIVATE_SENTINEL") {
			t.Fatal(result.Text())
		}
	}
	if r = Templates(home, "", "19"); !r.Success || !strings.Contains(r.Text(), "rich") || !strings.Contains(r.Text(), "pg19") {
		t.Fatal(r.Text())
	}
}

func TestRichTemplateDistinguishesExamplesFromInstalledDefaults(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		source string
		want   int
	}{{"examples", 19}, {"project", 18}, {"project", 19}} {
		if tc.source == "project" {
			setupFile(t, filepath.Join(home, "conf", "rich.yml"), strings.Replace(setupTemplate, "pg_version: 18", "pg_version: "+strconv.Itoa(tc.want), 1))
		}
		r := Templates(home, "rich", "")
		if !r.Success {
			t.Fatal(r.Text())
		}
		data := r.Data.(*TemplateData)
		item := data.Templates[0]
		if data.Source != tc.source || item.PGVersion != tc.want || !slices.Equal(item.SupportedPG, []int{15, 16, 17, 18, 19}) {
			t.Fatalf("%s catalog: %s", tc.source, r.Text())
		}
	}
}

func TestStarterTemplateVersionLimits(t *testing.T) {
	for _, tc := range []struct {
		mode string
		want int
	}{
		{"meta", 19}, {"vibe", 18}, {"infra", 0},
	} {
		items := starterCatalog(tc.mode, 0)
		if len(items) != 1 || items[0].PGVersion != tc.want ||
			slices.Contains(items[0].SupportedPG, 19) != (tc.want == 19) ||
			(len(starterCatalog(tc.mode, 19)) != 0) != (tc.want == 19) {
			t.Errorf("%s advertised inconsistent PG versions: %+v", tc.mode, items)
		}
	}
}

func TestSetupSuggestsOnlyTheSelectedInstallation(t *testing.T) {
	for _, mode := range []string{"slim", "infra", "supabase", "vibe"} {
		t.Run(mode, func(t *testing.T) {
			opts := setupFixture(t, true)
			setupFile(t, filepath.Join(opts.Init.TargetPath, "conf", mode+".yml"), setupTemplate)
			if mode == "slim" || mode == "infra" {
				if _, failure := PrepareSetup(opts, []string{mode, "192.0.2.1"}); failure == nil || failure.ExitCode() != 6 || !strings.Contains(failure.Message, mode+".yml") {
					t.Fatal("missing installation playbook", failure)
				}
				setupFile(t, filepath.Join(opts.Init.TargetPath, mode+".yml"), "---\n")
			}
			s := prepareFixture(t, opts, mode, "192.0.2.1")
			s.data.LocalReady = true
			action := s.nextActions()[1].Command
			if !strings.Contains(action, " -H ") || !strings.Contains(s.Plan().Expected, templatePlaybook(mode)) {
				t.Fatal(action)
			}
			if mode == "slim" || mode == "infra" {
				if !strings.Contains(action, "--playbook "+mode+".yml") {
					t.Fatal(action)
				}
			} else if strings.Contains(action, "--playbook") || len(s.data.FollowUp) != 2 {
				t.Fatal("unexpected automatic playbook", action)
			}
		})
	}
}

func TestTemplatePGSelectionMatchesDeclarations(t *testing.T) {
	home := t.TempDir()
	setupFile(t, filepath.Join(home, "conf", "demo", "redis.yml"), "all: {children: {redis: {hosts: {10.10.10.10: {}}}}}\n")
	setupFile(t, filepath.Join(home, "conf", "meta.yml"), setupTemplate)
	for _, name := range []string{"redis", "infra"} {
		if name == "infra" {
			setupFile(t, filepath.Join(home, "conf", name+".yml"), setupTemplate)
		}
		if r := Templates(home, name, "17"); r.ExitCode() != 2 {
			t.Fatal(r.Text())
		}
		if r := ConfigureNative(ConfigureOptions{PigstyHome: home, Mode: name, PGVersion: "17", NonInteractive: true}); r.ExitCode() != 2 {
			t.Fatal(r.Text())
		}
	}
	if r := Templates(home, "", "17"); !r.Success || len(r.Data.(*TemplateData).Templates) != 1 {
		t.Fatal(r.Text())
	}
	if r := Templates(home, "meta", "20"); !r.Success || !strings.Contains(r.Text(), "20 (beta)") {
		t.Fatal(r.Text())
	}
}

func TestTemplateGuidanceStaysSeparateFromDeployment(t *testing.T) {
	for _, tc := range []struct {
		mode    string
		apps    bool
		plays   string
		preview bool
	}{
		{"app/keycloak", true, "docker.yml app.yml", false},
		{"app/insforge", true, "docker.yml app.yml", true},
		{"app/custom", false, "", false},
		{"meta", true, "", false},
		{"fork/mongo", true, "docker.yml app.yml", false},
		{"demo/redis", false, "redis.yml", false},
		{"demo/mysql", false, "mysql.yml", true},
		{"demo/kafka", false, "kafka.yml", false},
		{"ha/simu", false, "redis.yml", true},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			opts := setupFixture(t, true)
			home := opts.Init.TargetPath
			source := setupTemplate + "    # ./PRIVATE_SENTINEL.yml\n"
			if tc.apps {
				source += "    apps: {demo: {}}\n"
			}
			setupFile(t, filepath.Join(home, "conf", tc.mode+".yml"), source)
			detail := Templates(home, tc.mode, "")
			if !detail.Success {
				t.Fatal(detail.Text())
			}
			item := detail.Data.(*TemplateData).Templates[0]
			if strings.Join(item.FollowUp, " ") != tc.plays || (len(item.Warnings) > 0) != tc.preview || strings.Contains(detail.Text(), "PRIVATE_SENTINEL") {
				t.Fatal(detail.Text())
			}
			s := prepareFixture(t, opts, tc.mode, "192.0.2.1")
			s.data.LocalReady = true
			opts.Conf.PigstyHome, opts.Conf.Mode = home, tc.mode
			opts.Conf.PrimaryIP, opts.Conf.Region, opts.Conf.Generate = "192.0.2.1", "default", true
			r := ConfigureNative(opts.Conf)
			if !r.Success {
				t.Fatal(r.Text())
			}
			d := r.Data.(*ConfigureData)
			if !slices.Equal(d.FollowUp, item.FollowUp) || !slices.Equal(s.data.FollowUp, item.FollowUp) {
				t.Fatal("inconsistent guidance")
			}
			for _, actions := range [][]output.NextAction{s.nextActions(), d.nextActions()} {
				command := actions[len(actions)-1].Command
				if !strings.HasPrefix(command, "pig sty deploy") || strings.HasSuffix(command, " --plan") != tc.preview || strings.Contains(command, "PRIVATE_SENTINEL") || strings.Contains(command, "--playbook") {
					t.Fatal(command)
				}
			}
			if tc.preview && (!strings.Contains(s.data.Text(), "conf/"+tc.mode+".yml") || !strings.Contains(d.Text(), "conf/"+tc.mode+".yml")) {
				t.Fatal("missing template-specific preparation steps")
			}
		})
	}
}

func TestTemplateDescribesInputsBeforeSetup(t *testing.T) {
	home := t.TempDir()
	source := strings.Replace(setupTemplate, "DBUser.DBA", "PRIVATE_SENTINEL", 1)
	source = strings.Replace(source, "10.10.10.10: {}", "10.10.10.10: {}\n        10.10.10.15: {}\n        10.10.10.16: {}", 1)
	writeConfigureTemplate(t, home, "review", source)
	result := Templates(home, "review", "")
	body, _ := json.Marshal(result)
	if !result.Success || !strings.Contains(result.Text(), "2 remaining example") || !strings.Contains(result.Text(), "--generate=false") || strings.Contains(string(body), "PRIVATE_SENTINEL") {
		t.Fatal(result.Text())
	}
}
