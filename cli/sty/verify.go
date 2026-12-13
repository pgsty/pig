package sty

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	Inventory string         `json:"inventory" yaml:"inventory"`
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
	type counts struct {
		ok, total int
		method    string
	}
	services := map[string]*counts{}
	var order, issues, leaders []string
	for _, c := range d.Checks {
		if c.Status == "disabled" {
			continue
		}
		if services[c.Service] == nil {
			order = append(order, c.Service)
			services[c.Service] = &counts{method: c.Method}
		}
		row := services[c.Service]
		row.total++
		if c.Status == "passed" {
			row.ok++
			if c.Role == "primary" || c.Role == "standby_leader" {
				leaders = append(leaders, c.Host+" "+c.Role)
			}
		} else if len(issues) < 8 {
			issues = append(issues, fmt.Sprintf("  %s  %s  %s  %s", c.Status, c.Host, c.Service, c.Detail))
		}
	}
	var rows [][]string
	for _, name := range order {
		row := services[name]
		rows = append(rows, []string{name, row.method, fmt.Sprintf("%d/%d", row.ok, row.total)})
	}
	var lines []string
	if len(rows) > 0 {
		lines = append(lines, strings.TrimSuffix(output.RenderTable([]string{"SERVICE", "CHECK", "PASSED"}, rows), "\n"))
	}
	if len(leaders) > 0 && len(leaders) <= 4 {
		lines = append(lines, "  Patroni · "+strings.Join(leaders, ", "))
	}
	lines = append(lines, issues...)
	if total := d.Unknown + d.Failed; total > len(issues) {
		lines = append(lines, fmt.Sprintf("Showing %d of %d issues. Use -o json for all checks.", len(issues), total))
	}
	return strings.Join(lines, "\n")
}

// Verify never calls Ansible, SSH, SQL, or an inventory script. A successful
// check means only that the stated protocol or health observation passed.
func Verify(ctx context.Context, home, path string) *output.Result {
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
	}
	t := doc.Topology()
	if t.Draft() {
		return output.Fail(output.CodeInventoryDraft, "review "+t.ReviewReason()+" before probing services")
	}
	d := &VerifyData{Kind: "pig.sty.verify/v1", Inventory: path, Checks: probeTargets(doc, t)}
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
		return output.Fail(output.CodeStyVerifyFailed, fmt.Sprintf("Service checks · %d failed · %d unknown", d.Failed, d.Unknown)).WithData(d)
	case d.Unknown > 0 || d.Passed == 0:
		return output.Fail(output.CodeStyVerifyIncomplete, "No complete verification. Review service declarations with pig inv desc").WithData(d)
	}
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
