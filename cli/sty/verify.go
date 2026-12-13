package sty

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"pig/internal/config"
	"pig/internal/output"
	"pig/internal/utils"
	"pig/inventory"
)

// VerifyData describes a single bounded observation, not deployment history.
type VerifyData struct {
	Kind      string         `json:"kind" yaml:"kind"`
	Inventory string         `json:"inventory,omitempty" yaml:"inventory,omitempty"`
	Status    string         `json:"status" yaml:"status"`
	Reason    string         `json:"reason,omitempty" yaml:"reason,omitempty"`
	Passed    int            `json:"passed" yaml:"passed"`
	Failed    int            `json:"failed" yaml:"failed"`
	Unknown   int            `json:"unknown" yaml:"unknown"`
	Checks    []ServiceCheck `json:"checks" yaml:"checks"`
}

type ServiceCheck struct {
	Host              string `json:"host" yaml:"host"`
	Service           string `json:"service" yaml:"service"`
	Method            string `json:"method" yaml:"method"`
	Status            string `json:"status" yaml:"status"`
	Role              string `json:"role,omitempty" yaml:"role,omitempty"`
	Detail            string `json:"detail,omitempty" yaml:"detail,omitempty"`
	port              uint16
	cluster           string
	expectLeader, tls bool
}

func (d *VerifyData) Text() string {
	return d.table(output.IsColorEnabled())
}

// A service can be disabled on just one node. Omit wholly disabled columns
// and leave a dash where a service does not apply to an individual host.
func (d *VerifyData) table(color bool) string {
	var hosts, services, issues []string
	states := make(map[string]map[string]string)
	for _, c := range d.Checks {
		if c.Status == "disabled" {
			continue
		}
		if states[c.Host] == nil {
			hosts = append(hosts, c.Host)
			states[c.Host] = make(map[string]string)
		}
		if !slices.Contains(services, c.Service) {
			services = append(services, c.Service)
		}
		cell := "ok"
		if c.Role != "" {
			cell = c.Role
		}
		if c.Status != "passed" {
			cell = c.Status
			issues = append(issues, fmt.Sprintf("  %s  %s  %s  %s", c.Status, c.Host, c.Service, c.Detail))
		}
		states[c.Host][c.Service] = cell
	}
	if len(hosts) == 0 {
		return ""
	}
	slices.SortFunc(hosts, func(a, b string) int {
		one, _ := netip.ParseAddr(a)
		two, _ := netip.ParseAddr(b)
		return one.Compare(two)
	})
	var rows [][]string
	for _, host := range hosts {
		row := []string{host}
		for _, service := range services {
			cell := states[host][service]
			if cell == "" {
				cell = "-"
			}
			row = append(row, cell)
		}
		rows = append(rows, row)
	}
	table := output.RenderTable(append([]string{"IP"}, services...), rows)
	if color {
		// Color the fixed status tokens after measuring column widths.
		table = strings.NewReplacer(
			" ok", " \x1b[32mok\x1b[0m",
			" failed", " \x1b[31mfailed\x1b[0m",
			" unknown", " \x1b[33munknown\x1b[0m",
			" primary", " \x1b[33mprimary\x1b[0m",
			" replica", " \x1b[32mreplica\x1b[0m",
		).Replace(table)
	}
	lines := []string{strings.TrimSuffix(table, "\n")}
	lines = append(lines, issues[:min(len(issues), 8)]...)
	if len(issues) > 8 {
		lines = append(lines, fmt.Sprintf("Showing 8 of %d issues. Use -o json for all checks.", len(issues)))
	}
	return strings.Join(lines, "\n")
}

// A deployment can only probe literal hosts that returned a successful
// task. Missing observations must not quietly drop a member from a cluster.
type serviceScope struct {
	playbook string
	reached  map[string]bool
	revision string
}

func (s serviceScope) selectChecks(checks []ServiceCheck) []ServiceCheck {
	if s.playbook == "" {
		return checks
	}
	selected := checks[:0]
	for _, c := range checks {
		infra := c.Service == "grafana" || c.Service == "vmetrics"
		if s.playbook == "infra.yml" && !infra && c.Service != "inventory" {
			continue
		}
		if s.playbook == "slim.yml" && (infra || c.Service == "vault" || c.Service == "minio") {
			continue
		}
		if !s.reached[c.Host] && c.Status == "" {
			c.Status, c.Detail = "unknown", "no successful task observed for this host"
		}
		selected = append(selected, c)
	}
	return selected
}

// Verify never calls Ansible, SSH, SQL, or an inventory script. A successful
// check means only that the stated protocol or health observation passed.
func Verify(ctx context.Context, home, path string) *output.Result {
	return (serviceScope{}).verify(ctx, home, path)
}

func (s serviceScope) verify(ctx context.Context, home, path string) *output.Result {
	if err := config.CheckProjectPaths(home, path); err != nil {
		return output.Fail(output.CodeStyVerifyInvalidArgs, err.Error())
	}
	doc, err := inventory.Load(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return output.Fail(output.CodeInventoryNotFound, "inventory unavailable. Check -i or run pig inv info")
	case errors.Is(err, inventory.ErrExecutableSource), errors.Is(err, inventory.ErrNotRegularFile):
		return output.Fail(output.CodeStyVerifyInvalidArgs, "service checks require a static YAML inventory. Check pig inv info")
	case err != nil || inventory.HasErrors(doc.ValidateComplete()):
		return output.Fail(output.CodeStyInventoryInvalid, "check the static inventory with pig inv validate before verifying services")
	case s.playbook != "" && s.revision != doc.Revision():
		return output.Fail(output.CodeStyInventoryInvalid, "inventory changed during deployment. Review it before running pig sty status")
	}
	t := doc.Topology()
	// Real labs use the template addresses. Sample credentials are never
	// used by these probes. Leave those readiness checks to pig sty check.
	if len(t.Hosts) == 0 || t.Review.UnresolvedHosts > 0 {
		return output.Fail(output.CodeInventoryDraft, "service checks require at least one host and literal IPv4 host keys. Check pig inv desc")
	}
	d := &VerifyData{Kind: "pig.sty.verify/v1", Inventory: path, Checks: s.selectChecks(probeTargets(doc, t))}
	if d.Checks == nil {
		d.Checks = []ServiceCheck{}
	}
	d.run(ctx, home)
	return d.result()
}

func (d *VerifyData) run(parent context.Context, home string) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	roots := projectCA(home)
	var wg sync.WaitGroup
	slots := make(chan struct{}, 8)
	for i := range d.Checks {
		c := &d.Checks[i]
		if c.Status != "" {
			continue
		}
		slots <- struct{}{}
		wg.Go(func() {
			defer func() { <-slots }()
			c.probe(ctx, roots)
		})
	}
	wg.Wait()
	d.checkLeaders()
}

// A switchover does not invalidate the inventory. Compare the number of
// leaders within each declared cluster, never the original primary's address.
func (d *VerifyData) checkLeaders() {
	type clusterState struct {
		leaders              int
		expected, incomplete bool
	}
	clusters := make(map[string]*clusterState)
	for _, c := range d.Checks {
		if c.Service != "patroni" || c.cluster == "" {
			continue
		}
		state := clusters[c.cluster]
		if state == nil {
			state = &clusterState{}
			clusters[c.cluster] = state
		}
		state.expected = state.expected || c.expectLeader
		state.incomplete = state.incomplete || c.Status != "passed"
		if c.Role == "primary" || c.Role == "standby_leader" {
			state.leaders++
		}
	}
	for i := range d.Checks {
		c := &d.Checks[i]
		state := clusters[c.cluster]
		if state == nil || state.incomplete {
			continue
		}
		if state.leaders > 1 || state.expected && state.leaders == 0 {
			c.Status, c.Detail = "failed", "expected one Patroni leader in this cluster"
		}
	}
}

func (d *VerifyData) result() *output.Result {
	for _, c := range d.Checks {
		switch c.Status {
		case "passed":
			d.Passed++
		case "failed":
			d.Failed++
		case "unknown":
			d.Unknown++
		}
	}
	switch {
	case d.Failed > 0:
		d.Status = "failed"
		return output.Fail(output.CodeStyVerifyFailed, fmt.Sprintf("Service checks · %d passed · %d failed · %d unknown", d.Passed, d.Failed, d.Unknown)).WithData(d)
	case d.Unknown > 0:
		d.Status = "unknown"
		return output.Fail(output.CodeStyVerifyIncomplete, fmt.Sprintf("Service checks incomplete · %d passed · %d unknown", d.Passed, d.Unknown)).WithData(d)
	case d.Passed == 0:
		d.Status = "unknown"
		d.Reason = "No enabled service checks. Review declarations with pig inv desc"
		return output.Fail(output.CodeStyVerifyIncomplete, d.Reason).WithData(d)
	}
	d.Status = "passed"
	return output.OK(fmt.Sprintf("Service checks · %d passed", d.Passed), d)
}

// VerifyAction keeps custom project and inventory selectors, and never
// suggests executing a dynamic inventory as if it were a static source.
func (opts DeployOptions) VerifyAction() []output.NextAction {
	info, err := os.Stat(opts.PigstyConfig)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 || config.CheckProjectPaths(opts.PigstyHome, opts.PigstyConfig) != nil {
		return nil
	}
	suffix := homeSelector(opts.PigstyHome, opts.ExplicitHome)
	if opts.ExplicitInventory {
		suffix += " -i " + utils.ShellQuoteArg(opts.PigstyConfig)
	}
	return []output.NextAction{{Command: "pig sty status" + suffix, Reason: "check the services declared in the inventory"}}
}
