package sty

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"

	"go.yaml.in/yaml/v4"
)

// Only the three installation entry points are selectable. An old project's
// install.yml is a fallback for an omitted selection, never a user path.
func ValidDeployPlaybook(name string) bool {
	switch name {
	case "", "deploy.yml", "slim.yml", "infra.yml":
		return true
	}
	return false
}

func resolveDeployPlaybook(home, selection string) (string, error) {
	if !ValidDeployPlaybook(selection) {
		return "", commandFailedf(output.CodeStyDeployInvalidArgs, "choose deploy.yml, slim.yml or infra.yml")
	}
	names := []string{selection}
	if selection == "" {
		names = []string{"deploy.yml", "install.yml"}
	}
	for _, name := range names {
		path := filepath.Join(home, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !regularFileExists(path) {
			return "", fmt.Errorf("%s must be a regular playbook file", name)
		}
		return name, nil
	}
	return "", fmt.Errorf("missing %s in the selected project", strings.Join(names, " or "))
}

func (opts DeployOptions) inputs() (string, error) {
	if err := config.CheckProjectPaths(opts.PigstyHome, opts.PigstyConfig); err != nil {
		return "", commandFailed(output.CodeStyDeployInvalidArgs, err)
	}
	if info, err := os.Stat(opts.PigstyHome); err != nil || !info.IsDir() {
		return "", commandFailedf(output.CodeStyDeployResourceMissing, "Pigsty project unavailable. Check -H or run pig sty setup")
	}
	if !regularFileExists(opts.PigstyConfig) {
		return "", commandFailedf(output.CodeStyDeployResourceMissing, "inventory unavailable. Check -i or run pig inv info")
	}
	play, err := resolveDeployPlaybook(opts.PigstyHome, opts.Playbook)
	return play, commandFailed(output.CodeStyDeployResourceMissing, err)
}

func (opts DeployOptions) arguments(play string) []string {
	args := []string{"-i", opts.PigstyConfig, play}
	if opts.Verbosity > 0 {
		args = append(args, "-"+strings.Repeat("v", opts.Verbosity))
	}
	return args
}

// Plan reads local declarations only. In particular, asking Ansible to list
// hosts or tasks could execute an inventory script or project plugin.
func (opts DeployOptions) Plan() (*output.Plan, *output.Result) {
	play, err := opts.inputs()
	if err != nil {
		return nil, output.Fail(output.StatusCodeOf(err, output.CodeStyDeployResourceMissing), err.Error())
	}
	args := append([]string{"ansible-playbook"}, opts.arguments(play)...)
	p := &output.Plan{
		ScopeFirst: true, API: output.APIVersion, Command: "pig sty deploy", Boundary: "Static preview. Ansible resolves hosts, roles and conditions at execution.", Confirmation: "invocation",
		Actions:  []output.Action{{Step: 1, CommandLine: true, Description: utils.ShellQuoteArgs(args)}},
		Affects:  []output.Resource{{Type: "project", Name: opts.PigstyHome, Impact: "working directory"}, {Type: "inventory", Name: opts.PigstyConfig, Impact: "input"}, {Type: "playbook", Name: play, Impact: "run once"}},
		Expected: "Deploy starts immediately when --plan is omitted.",
		Risks:    []string{"The playbook can change target hosts and the controller."},
	}
	if !opts.RawOutput() && !opts.NoStatus {
		p.Verifications = []output.Check{{Name: "service status", Status: "after success", Detail: "Check declared services on observed hosts from the controller. Use --no-status to skip."}}
	}
	if !opts.RawOutput() && !opts.Structured && opts.Verbosity >= deployHostTable && opts.Progress != "plain" && play != "slim.yml" {
		p.Risks = append(p.Risks, "The live board can sample repository size with read-only Ansible du commands on active infra hosts.")
	}
	if !opts.NoLog {
		p.Risks = append(p.Risks, "The private log in ~/.pig/logs/deploy/ may contain secrets. Use --no-log to disable it.")
	}
	info, err := os.Stat(opts.PigstyConfig)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 {
		p.Preconditions = []output.Check{{Name: "hosts", Status: "deferred", Detail: "inventory not executed"}}
		return p, nil
	}
	doc, err := inventory.Load(opts.PigstyConfig)
	if err != nil {
		p.Preconditions = []output.Check{{Name: "hosts", Status: "unknown", Detail: "cannot read static YAML. Check with pig inv validate"}}
		return p, nil
	}
	t := doc.Topology()
	if t.Draft() {
		p.Risks = append(p.Risks, "Review "+t.ReviewReason()+" before deployment.")
	}
	if inventory.HasErrors(doc.ValidateComplete()) {
		p.Risks = append(p.Risks, "Inventory validation found errors. Run pig inv validate.")
	}
	p.Affects = append(p.Affects, output.Resource{Type: "inventory hosts", Name: hostCount(len(t.Hosts)), Impact: hostPreview(t.Hosts)})
	p.Preconditions = []output.Check{playScope(filepath.Join(opts.PigstyHome, play), doc, t)}
	return p, nil
}

func hostPreview(hosts []string) string {
	if len(hosts) <= 4 {
		return strings.Join(hosts, ", ")
	}
	return fmt.Sprintf("%s +%d", strings.Join(hosts[:4], ", "), len(hosts)-4)
}

// Match only simple play selectors against direct static declarations.
// Imports, host patterns, nested group expansion and delegation belong to Ansible.
func playScope(path string, doc *inventory.Document, t inventory.Topology) output.Check {
	check := output.Check{Name: "direct play targets", Status: "deferred", Detail: "Ansible resolves the play selectors"}
	if !t.HostsResolved() {
		return check
	}
	body, err := os.ReadFile(path)
	var plays []struct {
		Hosts string `yaml:"hosts"`
	}
	if err != nil || yaml.Unmarshal(body, &plays) != nil || len(plays) == 0 {
		return check
	}
	var hosts []string
	local := false
	for _, play := range plays {
		switch play.Hosts {
		case "localhost":
			local = true
		case "all":
			hosts = t.Hosts
		case "infra", "etcd", "vault":
			if len(hosts) == len(t.Hosts) {
				continue
			}
			if doc.HasGroupChildren(play.Hosts) {
				return check
			}
			for _, g := range t.Groups {
				if g.Name != play.Hosts {
					continue
				}
				for _, m := range g.Members {
					if !slices.Contains(hosts, m.Host) {
						hosts = append(hosts, m.Host)
					}
				}
			}
		default:
			return check
		}
	}
	check.Status, check.Detail = hostCount(len(hosts)), hostPreview(hosts)
	if local {
		check.Status += " + localhost"
	}
	if len(hosts) == 0 {
		check.Detail = "No direct inventory members found. Review the playbook and inventory."
	}
	return check
}
