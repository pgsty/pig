package do

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
)

// Removal holds exactly the Ansible invocations approved by the operator.
// Ansible owns pattern expansion and effective variables, including safeguards.
type Removal struct {
	command, inventory, binary string
	request                    string
	calls                      [][]string
	Risk                       string
}

// Keep normal host/group patterns, intersections and exclusions. Never let
// --limit load an @file or an empty pattern, or echo a connection string.
var removalSelector = regexp.MustCompile(`^[A-Za-z0-9_.*?:!&\[\]~^$()+|\\-]+$`)

func PrepareRemoval(name string, args []string, uninstall bool) (*Removal, error) {
	r := &Removal{command: "pig do " + name, inventory: config.PigstyConfig, binary: "ansible-playbook"}
	if err := config.CheckProjectPaths(config.PigstyHome, r.inventory); err != nil {
		return nil, err
	}
	for _, arg := range args {
		for _, part := range strings.Split(arg, ",") {
			if !removalSelector.MatchString(part) || strings.HasPrefix(part, "-") {
				return nil, errors.New("use a non-empty host or group pattern, cluster name, IP or port")
			}
		}
	}
	var err error
	switch name {
	case "pgsql-rm":
		r.Risk = "Pigsty removes data by default. Removing a primary can also delete its backups."
		r.calls, err = BuildPgsqlRmCommands(args, uninstall)
	case "redis-rm":
		r.Risk = "Pigsty defaults remove Redis data."
		r.calls, err = BuildRedisRmCommands(args, uninstall)
	case "node-rm":
		r.Risk = "Removes node services and may delete monitoring data."
		r.calls, err = BuildNodeRmCommands(args)
	case "pgmon-rm":
		r.Risk = "Deletes the monitoring target on infra hosts."
		r.binary = "ansible"
		r.calls, err = buildPgmonRmCommands(args)
	default:
		return nil, errors.New("unknown removal operation")
	}
	if err != nil {
		return nil, err
	}
	r.request = r.command + " " + utils.ShellQuoteArgs(args)
	if uninstall {
		r.request += " --uninstall"
	}
	return r, nil
}

func (r *Removal) Plan() *output.Plan {
	p := &output.Plan{API: output.APIVersion, Command: r.command, Confirmation: "required",
		Boundary: "Ansible resolves the selected hosts and removal settings at execution",
		Risks:    []string{r.Risk}}
	if config.PigstyHome == "" || r.inventory == "" || !config.PigstyInventorySource.Exists {
		p.Preconditions = []output.Check{{Name: "Pigsty project and inventory", Status: "missing", Detail: "select with -H and -i"}}
	}
	if config.PigstyHome != "" {
		p.Affects = append(p.Affects, output.Resource{Type: "project", Name: config.PigstyHome})
	}
	if r.inventory != "" {
		p.Affects = append(p.Affects, output.Resource{Type: "inventory", Name: r.inventory})
	}
	for i, args := range r.calls {
		p.Actions = append(p.Actions, output.Action{Step: i + 1, Description: utils.ShellQuoteArgs(ansibleCommand(r.binary, r.inventory, args))})
	}
	return p
}

// Keep the operator's selection legible even for several Redis ports.
// The plan lists the full Ansible invocations.
func (r *Removal) Confirmation() (warning, action string) {
	warning = r.Risk
	if config.PigstyHome != "" && filepath.Dir(r.inventory) != config.PigstyHome {
		warning += "\n  Project    " + config.PigstyHome
	}
	if r.inventory != "" {
		warning += "\n  Inventory  " + r.inventory
	}
	return warning, r.request
}

func (r *Removal) Execute() error {
	if r.binary == "ansible" {
		return RunAnsible(r.inventory, r.calls[0])
	}
	return RunPlaybooks(r.inventory, r.calls)
}
