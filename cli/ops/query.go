package ops

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"pig/cli/sty"
	"pig/internal/output"
)

type Request struct {
	Module, Action, Home, File, Selector, Name, As, Only, Format           string
	Timeout                                                                time.Duration
	Explain, Plan, Yes, Offline, WithNode, KeepData, KeepBackup, Uninstall bool
	Forks                                                                  int
	Modules, Packages                                                      []string
	Fields                                                                 map[string]any
	Password                                                               Password
	Confirm                                                                func(string) bool
	Progress                                                               string
	Verbosity                                                              int
	Display                                                                io.Writer
	view                                                                   *sty.ModuleView
}

var modules = map[string]int{"pgsql": output.MODULE_PGSQL, "node": output.MODULE_NODE, "infra": output.MODULE_INFRA, "etcd": output.MODULE_ETCD, "redis": output.MODULE_REDIS}

func (r Request) error(f *failure) *output.Result {
	return output.Fail(modules[r.Module]+f.category+1, f.message)
}

func (r Request) Invalid(msg string) *output.Result { return r.error(param(msg)) }

type Observation struct {
	Time          string            `json:"time" yaml:"time"`
	Source        string            `json:"source" yaml:"source"`
	Status        string            `json:"status" yaml:"status"`
	Role          string            `json:"role,omitempty" yaml:"role,omitempty"`
	Reason        string            `json:"reason,omitempty" yaml:"reason,omitempty"`
	Components    map[string]string `json:"components,omitempty" yaml:"components,omitempty"`
	MemberID      string            `json:"member_id,omitempty" yaml:"member_id,omitempty"`
	ClusterID     string            `json:"cluster_id,omitempty" yaml:"cluster_id,omitempty"`
	Leader        string            `json:"leader,omitempty" yaml:"leader,omitempty"`
	HealthyVoters int               `json:"healthy_voters,omitempty" yaml:"healthy_voters,omitempty"`
	Quorum        int               `json:"quorum,omitempty" yaml:"quorum,omitempty"`
}
type queryData struct {
	Module string `json:"module" yaml:"module"`
	Action string `json:"action" yaml:"action"`
	Items  []Item `json:"items" yaml:"items"`
}

// Keep identity and health in fixed order across modules. Only show a
// column when it distinguishes at least one row in this particular result.
func (d queryData) Text() string {
	if len(d.Items) == 0 {
		return ""
	}
	headers := []string{"Cluster", "Instance", "Node", "Host", "IP", "Port", "Processes", "Mode", "Declared", "Live", "Status", "Observed", "Details"}
	if d.Module == "redis" && d.Items[0].Count > 0 {
		headers[1] = "Redis node"
	}
	showNode := slices.ContainsFunc(d.Items, func(t Item) bool { return t.Node != "" && t.Node != t.Instance })
	rows := make([][]string, len(d.Items))
	first, last, source := d.times()
	for i, t := range d.Items {
		rows[i] = t.cells(showNode, first != last)
	}
	for col := len(headers) - 1; col >= 0; col-- {
		if slices.ContainsFunc(rows, func(row []string) bool { return row[col] != "" }) {
			continue
		}
		headers = slices.Delete(headers, col, col+1)
		for i, row := range rows {
			rows[i] = slices.Delete(row, col, col+1)
		}
	}
	table := strings.TrimRight(output.RenderTable(headers, rows), " \n")
	if source != "" {
		table += "\nObserved via " + source
		if first == last {
			table += "  " + first
		}
	}
	return table
}

func (d queryData) times() (first, last, source string) {
	for _, t := range d.Items {
		if o := t.Observation; o != nil {
			source = o.Source
			if first == "" || o.Time < first {
				first = o.Time
			}
			last = max(last, o.Time)
		}
	}
	return
}

func (t Item) cells(showNode, showTime bool) []string {
	node, host := t.Node, t.Host
	if !showNode {
		node = ""
	}
	if host == t.IP {
		host = ""
	}
	name := t.Instance
	if name == "" {
		name = t.RedisNode
	}
	var live, status, observed string
	if o := t.Observation; o != nil {
		live, status = o.Role, o.Status
		if showTime {
			observed = o.Time
		}
	}
	return []string{t.Cluster, name, node, host, t.IP, positive(t.Port), positive(t.Count), t.Mode, t.Role, live, status, observed, t.details()}
}

func positive(n int) string {
	if n > 0 {
		return strconv.Itoa(n)
	}
	return ""
}

func (t Item) details() string {
	var details []string
	if t.Conflict {
		details = append(details, "ambiguous or incomplete")
	}
	if o := t.Observation; o != nil {
		if o.Reason != "" {
			details = append(details, o.Reason)
		}
		for _, k := range slices.Sorted(maps.Keys(o.Components)) {
			details = append(details, k+"="+o.Components[k])
		}
		if o.MemberID != "" {
			details = append(details, fmt.Sprintf("voters %d/%d required  cluster=%s  member=%s  leader=%s", o.HealthyVoters, o.Quorum, o.ClusterID, o.MemberID, o.Leader))
		}
	} else {
		if len(t.Modules) > 0 {
			details = append(details, strings.Join(t.Modules, ", "))
		}
		if len(t.Explain) > 0 {
			details = append(details, strings.Join(slices.Compact(slices.Clone(t.Explain)), ", "))
		}
	}
	return strings.Join(details, "  ·  ")
}

type observationFunc func(context.Context, *target) (Observation, *failure)

func (r Request) query(ctx context.Context, ts targets, observe observationFunc) *output.Result {
	data := queryData{r.Module, r.Action, ts.display(r.As)}
	message := fmt.Sprintf("%d %s targets", len(data.Items), r.Module)
	if len(data.Items) == 1 {
		message = strings.TrimSuffix(message, "s")
	}
	result := output.OK(message, data)
	if r.Action == "list" || len(ts) == 0 {
		return result
	}
	failures := make([]*failure, len(ts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4)
	for i, t := range ts {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			c, cancel := context.WithTimeout(ctx, r.Timeout)
			defer cancel()
			var o Observation
			if t.Conflict || t.IP == "" || t.IP != t.Host {
				failures[i] = badConfig("unresolved host identity")
			} else {
				o, failures[i] = observe(c, t)
			}
			o.Time = time.Now().UTC().Format(time.RFC3339)
			o.Source = "ansible/" + r.Module
			if failures[i] != nil {
				o.Status = "unknown"
				o.Reason = failures[i].message
			} else if o.Role != "" && (r.Module == "pgsql" && (o.Role == "primary") != (t.Role == "primary") || r.Module == "etcd" && o.Role != t.Role) {
				o.Status = "drift"
				o.Reason = "observed role differs from declaration"
				failures[i] = conflict(o.Reason)
			} else if o.Status != "healthy" && o.Status != "disabled" {
				if o.Reason == "" {
					o.Reason = "service health or readiness check failed"
				}
				failures[i] = conflict("observed unhealthy or incomplete targets")
			}
			data.Items[i].Observation = &o
		})
	}
	wg.Wait()
	for _, f := range failures {
		if f != nil {
			result = r.error(f)
			result.Data = data
			break
		}
	}
	return result
}

func (r Request) Query(ctx context.Context) *output.Result {
	if r.Action == "status" && r.Timeout <= 0 {
		return r.Invalid("timeout must be positive")
	}
	if r.As != "" && (r.Action != "list" || r.Module != "redis" || !slices.Contains([]string{"cls", "node", "ins"}, r.As)) {
		return r.Invalid("use --as cls, node or ins")
	}
	x, f := readIndex(r.File)
	if f != nil {
		return r.error(f)
	}
	ts, f := x.selectTargets(r.Module, r.Selector, false, r.Explain)
	if f != nil {
		return r.error(f)
	}
	return r.query(ctx, ts, func(ctx context.Context, t *target) (Observation, *failure) {
		ev, f := r.probe(ctx, x, t, nil)
		return ev.Observation, f
	})
}

func (r Request) Complete(prefix string, limit bool) []string {
	x, f := readIndex(r.File)
	if f != nil {
		return nil
	}
	var out []string
	add := func(s string) {
		if s != "" && strings.HasPrefix(s, prefix) {
			out = append(out, s)
		}
	}
	for _, t := range x.objects[r.Module] {

		r.suggest(t, limit, add)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (r Request) suggest(t *target, limit bool, add func(string)) {
	switch {
	case r.business() && !limit:
		if r.Selector != "" && strings.TrimPrefix(r.Selector, "cls=") != t.Cluster {
			return
		}
		if v := t.machine.fields[r.listKey()]; v != nil {
			for i := range v.Sequence {
				n, _ := v.Sequence[i].LookupKey("name")
				add(label(n))
			}
		}
	case r.business() || r.exactCluster():
		add(t.Cluster)
	case strings.HasSuffix(r.Action, "-node"):
		add(t.RedisNode)
		add(t.IP)
	case r.singleInstance():
		add(t.Instance)
		if t.Port > 0 {
			add(fmt.Sprintf("%s:%d", t.IP, t.Port))
		} else {
			add(t.IP)
		}
	default:
		t.identities(func(k, s string) {
			if s == "" {
				return
			}
			if k != "role" && k != "port" {
				add(s)
			}
			if allowedField(r.Module, k) {
				add(k + "=" + s)
			}
		})
	}

}

func (r Request) business() bool {
	return strings.HasSuffix(r.Action, "-user") || strings.HasSuffix(r.Action, "-db")
}

func (r Request) listKey() string {
	if strings.HasSuffix(r.Action, "-user") {
		return "pg_users"
	}
	return "pg_databases"
}

func (r Request) exactCluster() bool {
	return strings.HasSuffix(r.Action, "-cls") || r.Action == "set-ssh" || r.Action == "set-sentinel"
}

func (r Request) singleInstance() bool {
	return r.Module == "infra" && r.Action == "del" || r.Module != "pgsql" && strings.HasSuffix(r.Action, "-ins")
}
