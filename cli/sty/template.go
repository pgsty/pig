package sty

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/pgver"
	"pig/inventory"
)

type TemplateData struct {
	Kind      string         `json:"kind" yaml:"kind"`
	Source    string         `json:"source" yaml:"source"`
	Home      string         `json:"home,omitempty" yaml:"home,omitempty"`
	Templates []TemplateInfo `json:"templates" yaml:"templates"`
	Skipped   int            `json:"skipped,omitempty" yaml:"skipped,omitempty"`
}

type TemplateInfo struct {
	Name        string   `json:"name" yaml:"name"`
	Hosts       int      `json:"hosts" yaml:"hosts"`
	IPSlots     int      `json:"ip_slots" yaml:"ip_slots"`
	PGVersion   int      `json:"pg_version,omitempty" yaml:"pg_version,omitempty"`
	Playbook    string   `json:"playbook" yaml:"playbook"`
	Purpose     string   `json:"purpose" yaml:"purpose"`
	SupportedPG []int    `json:"supported_pg,omitempty" yaml:"supported_pg,omitempty"`
	FollowUp    []string `json:"follow_up,omitempty" yaml:"follow_up,omitempty"`
	Warnings    []string `json:"warnings,omitempty" yaml:"warnings,omitempty"`
}

func (d *TemplateData) Text() string {
	var rows [][]string
	for _, t := range d.Templates {
		major := "-"
		if t.PGVersion > 0 {
			major = templateMajorLabel(t.PGVersion)
		}
		rows = append(rows, []string{t.Name, strconv.Itoa(t.Hosts), strconv.Itoa(t.IPSlots), major, t.Playbook, t.Purpose})
	}
	var lines []string
	if len(rows) > 0 {
		lines = append(lines, strings.TrimSuffix(output.RenderDescriptionTable([]string{"TEMPLATE", "HOSTS", "IP SLOTS", "PG", "PLAYBOOK", "USE"}, rows, output.TerminalWidth()), "\n"))
	}
	if len(d.Templates) == 1 {
		t := d.Templates[0]
		if len(t.SupportedPG) > 0 {
			majors := make([]string, 0, len(t.SupportedPG))
			for _, major := range t.SupportedPG {
				majors = append(majors, templateMajorLabel(major))
			}
			lines = append(lines, "Selectable PG majors: "+strings.Join(majors, ", "))
		}
		lines = append(lines, t.Warnings...)
		if len(t.FollowUp) > 0 {
			lines = append(lines, followUpHint(t.FollowUp))
		}
	}
	if d.Skipped > 0 {
		lines = append(lines, fmt.Sprintf("Unreadable or unsupported templates · %d skipped", d.Skipped))
	}
	return strings.Join(lines, "\n")
}

func templateMajorLabel(major int) string {
	if pgver.IsBeta(major) {
		return strconv.Itoa(major) + " (beta)"
	}
	return strconv.Itoa(major)
}

// A short orientation before the first setup. Never merge these examples into
// a local catalog, use them for generation, or infer a downloaded release.
var starterTemplates = []struct {
	name, purpose string
	hosts         int
}{
	{"meta", "Single-node PostgreSQL", 1},
	{"slim", "PostgreSQL without monitoring", 1},
	{"infra", "Monitoring only", 1},
	{"rich", "PostgreSQL with extensions", 1},
	{"ha/trio", "Three-node HA", 3},
	{"ha/full", "Dedicated control node and HA", 4},
	{"supabase", "Self-hosted Supabase", 1},
	{"vibe", "Development environment", 1},
}

func templatePlaybook(mode string) string {
	switch mode {
	case "slim", "infra":
		return mode + ".yml"
	default:
		return "deploy.yml"
	}
}

func recommendedPlaybook(home, mode string) string {
	name := templatePlaybook(mode)
	if home != "" && name == "deploy.yml" {
		if resolved, err := resolveDeployPlaybook(home, ""); err == nil {
			return resolved
		}
	}
	return name
}

func deployAction(mode, suffix string, preview bool) output.NextAction {
	command := "pig sty deploy"
	if play := templatePlaybook(mode); play != "deploy.yml" {
		command += " --playbook " + play
	}
	if preview || templateReview(mode) != "" {
		return output.NextAction{Command: command + suffix + " --plan", Reason: "review the deployment scope"}
	}
	return output.NextAction{Command: command + suffix, Reason: "deploy this inventory"}
}

// Describe separate work without turning template comments into executable
// commands. Some projects need host limits or preparation outside deploy.yml.
func templateReview(mode string) string {
	switch mode {
	case "app/insforge":
		return "Review the extension prerequisites in conf/app/insforge.yml before deployment."
	case "demo/mysql":
		return "Review preflight steps and cluster limits in conf/demo/mysql.yml."
	case "ha/simu":
		return "Review per-group installation steps in conf/ha/simu.yml."
	}
	return ""
}

func followUpHint(plays []string) string {
	return "Separate playbooks · " + strings.Join(plays, ", ")
}

func templateFollowUp(mode string, doc *inventory.Document) []string {
	switch mode {
	case "supabase", "app/supa", "fork/mongo":
		return []string{"docker.yml", "app.yml"}
	case "vibe":
		return []string{"juice.yml", "vibe.yml"}
	case "demo/kafka", "demo/mysql", "demo/redis":
		return []string{strings.TrimPrefix(mode, "demo/") + ".yml"}
	case "ha/simu":
		return []string{"redis.yml"}
	}
	if strings.HasPrefix(mode, "app/") && doc != nil && len(doc.PathsByKey("apps")) > 0 {
		return []string{"docker.yml", "app.yml"}
	}
	return nil
}

func templatePurpose(name string, t inventory.Topology) string {
	for _, item := range starterTemplates {
		if item.name == name {
			return item.purpose
		}
	}
	var modules []string
	for _, g := range t.Groups {
		for _, m := range g.Modules {
			if !slices.Contains(modules, m) {
				modules = append(modules, m)
			}
		}
	}
	return strings.Join(modules, ", ")
}

func templateInfo(home, name string, doc *inventory.Document) TemplateInfo {
	info := TemplateInfo{Name: name, Playbook: recommendedPlaybook(home, name), FollowUp: templateFollowUp(name, doc)}
	if note := templateReview(name); note != "" {
		info.Warnings = []string{note}
	}
	return info
}

func starterCatalog(name string, pg int) []TemplateInfo {
	items := []TemplateInfo{}
	for _, item := range starterTemplates {
		if name != "" && name != item.name && name != filepath.Base(item.name) {
			continue
		}
		if validateTemplateMajor(item.name, pg) != nil {
			continue
		}
		major := pg
		if major == 0 && item.name != "infra" {
			major = pgver.DefaultMajor
			if item.name == "vibe" {
				major = min(major, 18)
			}
		}
		info := templateInfo("", item.name, nil)
		info.Hosts, info.IPSlots = item.hosts, item.hosts
		info.PGVersion, info.Purpose = major, item.purpose
		if name != "" && item.name != "infra" {
			for _, v := range pgver.InstallableAsc() {
				if validateTemplateMajor(item.name, v) == nil {
					info.SupportedPG = append(info.SupportedPG, v)
				}
			}
		}
		items = append(items, info)
	}
	return items
}

// TemplateNames uses the same local catalog and PG filter as sty template.
func TemplateNames(home, version, prefix string) []string {
	result := Templates(home, "", version)
	if !result.Success {
		return nil
	}
	var names []string
	for _, item := range result.Data.(*TemplateData).Templates {
		if strings.HasPrefix(item.Name, prefix) {
			names = append(names, item.Name)
		}
	}
	return names
}

func Templates(home, name, version string) *output.Result {
	if err := config.CheckProjectPaths(home); err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, err.Error())
	}
	pg, err := validatePGVersion(version)
	if err != nil {
		return output.Fail(output.CodeStyConfigureInvalidArgs, "use an installable PostgreSQL major for --pg")
	}
	if name != "" {
		if strings.TrimSpace(name) == "" || filepath.Clean(name) == "." {
			return output.Fail(output.CodeStyConfigureInvalidArgs, "expected a template name")
		}
		name, err = normalizeConfigureMode(name)
		if err != nil {
			return output.Fail(output.CodeStyConfigureInvalidArgs, "invalid template name")
		}
	}
	data := &TemplateData{Kind: "pig.sty.template/v1", Source: "project", Home: home, Templates: []TemplateInfo{}}
	info, err := os.Lstat(filepath.Join(home, "conf"))
	if home == "" || errors.Is(err, os.ErrNotExist) {
		data.Home, data.Source = "", "examples"
		data.Templates = starterCatalog(name, pg)
		if len(data.Templates) == 0 {
			if pg != 0 && name != "" && len(starterCatalog(name, 0)) > 0 {
				return unsupportedTemplateMajor(name, pg)
			}
			return output.Fail(output.CodeStyConfigureTemplateNotFound, "no matching built-in example. Use -H with an installed project for its full catalog")
		}
		return output.OK("Built-in examples · install Pigsty for the project catalog", data)
	}
	if err != nil || !info.IsDir() {
		return output.Fail(output.CodeStyConfigureResourceMissing, "expected a readable project conf/ directory")
	}
	if name != "" {
		item, failure := inspectTemplate(home, name, pg, true)
		if failure != nil {
			return failure
		}
		data.Templates = append(data.Templates, item)
	} else if err := data.scan(pg); err != nil {
		return output.Fail(output.CodeStyConfigureResourceMissing, "could not read the project template directory")
	}
	message := fmt.Sprintf("%d templates in %s", len(data.Templates), filepath.Join(home, "conf"))
	if len(data.Templates) == 1 {
		message = "Project template · " + filepath.Join(home, "conf", data.Templates[0].Name+".yml")
	}
	return output.OK(message, data)
}

func (d *TemplateData) scan(pg int) error {
	for _, subdir := range append([]string{""}, templateGroups...) {
		dir := filepath.Join(d.Home, "conf", subdir)
		info, err := os.Lstat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() {
			d.Skipped++
			continue
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if f.IsDir() || !strings.HasSuffix(f.Name(), ".yml") {
				continue
			}
			name := filepath.ToSlash(filepath.Join(subdir, strings.TrimSuffix(f.Name(), ".yml")))
			if normalized, err := normalizeConfigureMode(name); err != nil || name != normalized {
				d.Skipped++
				continue
			}
			item, failure := inspectTemplate(d.Home, name, pg, false)
			if failure != nil {
				if failure.Code != output.CodeStyConfigureInvalidArgs {
					d.Skipped++
				}
				continue
			}
			d.Templates = append(d.Templates, item)
		}
	}
	return nil
}

func unsupportedTemplateMajor(mode string, pg int) *output.Result {
	return output.Fail(output.CodeStyConfigureInvalidArgs, fmt.Sprintf("%s cannot select PostgreSQL %d. List alternatives with pig sty template --pg %d", mode, pg, pg))
}

func inspectTemplate(home, name string, pg int, detail bool) (TemplateInfo, *output.Result) {
	mode, path, err := resolveTemplatePath(home, name)
	if err != nil {
		return TemplateInfo{}, output.Fail(output.CodeStyConfigureTemplateNotFound, "template unavailable under conf/. List names with pig sty template")
	}
	doc, err := inventory.Load(path)
	if err != nil {
		return TemplateInfo{}, output.Fail(output.CodeStyInventoryInvalid, "could not parse the selected template")
	}
	prepared, err := preparePGTemplate(doc, mode, pg)
	if err != nil || pg != 0 && prepared.EffectivePGVersion != pg {
		if pg != 0 {
			return TemplateInfo{}, unsupportedTemplateMajor(mode, pg)
		}
		return TemplateInfo{}, output.Fail(output.StatusCodeOf(err, output.CodeStyInventoryInvalid), "could not prepare the selected template")
	}
	t := prepared.Document.Topology()
	major := prepared.EffectivePGVersion
	if !pgver.IsInstallable(major) {
		major = 0
	}
	play := templateInfo(home, mode, prepared.Document)
	play.Warnings = append(play.Warnings, prepared.Warnings...)
	play.Hosts, play.IPSlots = len(t.Hosts), templateHostSlots(mode, t)
	play.PGVersion, play.Purpose = major, templatePurpose(mode, t)
	if remaining := t.Review.ExampleHosts - play.IPSlots; remaining > 0 {
		play.Warnings = append(play.Warnings, fmt.Sprintf("After filling all IP slots, review %d remaining example host addresses.", remaining))
	}
	if doc.HasCustomTemplatePassword() {
		play.Warnings = append(play.Warnings, "Custom credentials. For setup, choose --generate or --generate=false.")
	}
	if detail {
		for _, v := range pgver.InstallableAsc() {
			if candidate, err := preparePGTemplate(doc, mode, v); err == nil && candidate.EffectivePGVersion == v {
				play.SupportedPG = append(play.SupportedPG, v)
			}
		}
	}
	return play, nil
}
