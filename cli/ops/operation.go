package ops

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"strings"
	"time"

	"pig/internal/output"
	"pig/internal/utils"
	inv "pig/inventory"
)

type step struct {
	view                    taskView
	pgRemoveVersion         int
	play, tags, skip, check string
	businessRows            []string
	direct                  targets
	delegates               []string
	vars                    map[string]any
}
type operation struct {
	Request
	x           *index
	selected    targets
	declaration *declaration
	steps       []*step
	risks       []string
	notices     []string
	confirm     bool
	after       []output.NextAction
	identities  map[string]string
	probeTarget func(context.Context, *target, map[string]any) (evidence, *failure)
}
type receipt struct {
	stopped   string
	notices   []string
	Module    string          `json:"module" yaml:"module"`
	Action    string          `json:"action" yaml:"action"`
	Inventory inventoryResult `json:"inventory" yaml:"inventory"`
	Runtime   string          `json:"runtime" yaml:"runtime"`
	Targets   []Item          `json:"targets" yaml:"targets"`
	Steps     []stepResult    `json:"steps" yaml:"steps"`
	Notes     []string        `json:"notes,omitempty" yaml:"notes,omitempty"`
	Checks    []output.Check  `json:"checks" yaml:"checks"`
}
type inventoryResult struct {
	State  string `json:"state" yaml:"state"`
	Change string `json:"change" yaml:"change"`
}
type stepResult struct {
	verifying bool
	Name      string   `json:"name" yaml:"name"`
	State     string   `json:"state" yaml:"state"`
	Started   bool     `json:"started" yaml:"started"`
	Hosts     []string `json:"hosts,omitempty" yaml:"hosts,omitempty"`
	Delegates []string `json:"delegates,omitempty" yaml:"delegates,omitempty"`
}

func (r *receipt) Text() string {
	var lines []string
	if r.stopped != "" {
		lines = append(lines, r.stopped)
	}
	switch r.Inventory.State {
	case "written":
		if r.stopped != "" {
			lines = append(lines, "Inventory saved ("+r.Inventory.Change+").")
		}
	case "unknown":
		lines = append(lines, "Inventory write uncertain. Inspect the file before retrying.")
	}
	if r.stopped != "" && r.Runtime == "not_run" {
		lines = append(lines, "No runtime changes started.")
	}
	for _, note := range r.notices {
		lines = append(lines, "  · "+note)
	}
	return strings.Join(lines, "\n")
}

// Keep policy exceptions visible after execution without repeating the
// entire pre-change risk assessment. Structured receipts retain all notes.
func (o *operation) notice(note string) {
	o.risks = append(o.risks, note)
	o.notices = append(o.notices, note)
}

func (o *operation) add(play, tags string, ts targets, check string) *step {
	s := &step{play: play + ".yml", tags: tags, direct: ts, vars: map[string]any{}, check: check}
	o.steps = append(o.steps, s)
	return s
}

func (s *step) delegate(hosts ...string) {
	for _, h := range hosts {
		if !slices.Contains(s.delegates, h) {
			s.delegates = append(s.delegates, h)
		}
	}
}

func (s *step) args(forks int) []string {
	a := []string{s.play, "-l", strings.Join(s.direct.hosts(), ",")}
	if s.tags != "" {
		a = append(a, "-t", s.tags)
	}
	if s.skip != "" {
		a = append(a, "--skip-tags", s.skip)
	}
	if len(s.vars) > 0 {
		b, _ := json.Marshal(s.vars)
		a = append(a, "-e", string(b))
	}
	if forks > 0 {
		a = append(a, "-f", fmt.Sprint(forks))
	}
	return a
}

func (o *operation) follow(action, sel, reason string) output.NextAction {
	args := []string{"pig", o.Module, action}
	if o.Name != "" {
		args = append(args, o.Name)
	}
	args = append(args, "-l", sel, "-i", o.File)
	if o.Home != "" {
		args = append(args, "-H", o.Home)
	}
	if o.Format != "" {
		args = append(args, "-o", o.Format)
	}
	return output.NextAction{Command: utils.ShellQuoteArgs(args), Reason: reason}
}

func (o *operation) retry() output.NextAction {
	return o.follow(strings.Replace(o.Action, "add-", "set-", 1), o.Selector, "Review actual state before applying the saved declaration")
}

func (r Request) resolve(x *index) (targets, *failure) {
	expr := r.Selector
	if expr == "" {
		return nil, param("an explicit scope is required")
	}
	if r.business() || r.exactCluster() {

		if f := r.validateCluster(x, expr); f != nil {
			return nil, f
		}
	}
	if strings.HasPrefix(r.Action, "del") {
		for _, p := range strings.FieldsFunc(expr, func(c rune) bool { return c == ',' || c == ':' }) {
			if strings.TrimLeft(p, "&!") == "all" {
				return nil, param("deletion requires an explicit restricted scope")
			}
		}
	}
	ts, f := x.selectTargets(r.Module, expr, true, false)
	if f != nil {
		return nil, f
	}
	first := ts[0]
	if r.singleInstance() {
		valid := expr == first.Instance || expr == "ins="+first.Instance
		if r.Module == "redis" {
			valid = valid || expr == fmt.Sprintf("%s:%d", first.IP, first.Port)
		} else {
			valid = valid || expr == first.IP || expr == "ip="+first.IP
		}
		if len(ts) != 1 || !valid {
			return nil, param("use a single exact instance or unique endpoint")
		}
	}
	if strings.HasSuffix(r.Action, "-node") && (expr != first.RedisNode && expr != "redis.node="+first.RedisNode && expr != first.IP || len(ts.hosts()) != 1) {
		return nil, param("use a single exact Redis node or IP")
	}
	return ts, nil
}

func (r Request) validateCluster(x *index, expr string) *failure {
	cls := strings.TrimPrefix(expr, "cls=")
	if !inv.ValidSummarySelector(cls) || cls == "all" || isIP(cls) {
		return param("expected one exact logical cluster name")
	}
	if len(x.cluster(r.Module, cls)) == 0 {
		if ts, _ := x.selectTargets(r.Module, cls, false, false); len(ts) > 0 {
			return param("expected a cluster, not an instance or group")
		}
		return missing("logical cluster not found")
	}

	return nil
}

func isIP(s string) bool { a, e := netip.ParseAddr(s); return e == nil && a.Is4() }

// RequiresConfirmation describes the unconditional gate used by help,
// plans and execution. Declarations and live checks may add further gates.
func RequiresConfirmation(module, action string) bool {
	if strings.HasPrefix(action, "del") {
		return true
	}
	switch module + " " + action {
	case "etcd set-conf", "etcd set-cert", "node set-ntp", "node set-repo",
		"node set-tune", "redis set-conf", "redis set-sentinel":
		return true
	}
	return false
}

func (r Request) build(x *index) (*operation, *failure) {
	ts, f := r.resolve(x)
	if f != nil {
		return nil, f
	}
	o := &operation{Request: r, x: x, selected: ts, confirm: RequiresConfirmation(r.Module, r.Action), identities: map[string]string{}}
	if r.business() {
		f = o.businessSteps()
	} else {
		f = o.topology()
	}
	if f != nil {
		return nil, f
	}
	if len(o.steps) == 0 && !r.Offline {
		return nil, badConfig("no enabled component in the selected scope")
	}
	for _, s := range o.steps {
		for _, h := range append(s.direct.hosts(), s.delegates...) {
			if h == "localhost" {
				continue
			}
			m := x.machines[h]
			if !isIP(h) || m == nil || m.str("ansible_host", h) != h || m.conflicts["ansible_host"] {
				return nil, badConfig("unresolved direct or delegated host")
			}
		}
	}
	return o, nil
}

func (o *operation) businessSteps() *failure {
	d, f := o.Request.declaration(o.x, o.selected)
	if f != nil {
		return f
	}
	o.declaration = d
	if d.change != "none" {
		if _, f = d.candidate(o.x, ""); f != nil {
			return f
		}
	}
	o.businessRisks(d)
	if o.Offline {
		return nil
	}
	if f := primary(o.selected); f != nil {
		return f
	}
	kind, key := "db", "dbname"
	if d.key == "pg_users" {
		kind, key = "user", "username"
	}
	remove := strings.HasPrefix(o.Action, "del-")
	check := "verify " + kind + " and requested attributes on the writable primary"
	if remove {
		check = "verify " + kind + " removal on the writable primary"
	}
	s := o.add("pgsql-"+kind, "", o.selected, check)
	s.vars[key] = o.Name
	if kind == "db" && d.fields["register_datasource"] != false {
		s.delegate(o.x.groups["infra"]...)
		if len(s.delegates) > 0 {
			s.check += ", Grafana registrations"
		}
	}
	pool := d.pool() && slices.ContainsFunc(o.selected, func(t *target) bool { return t.machine.enabled("pgbouncer_enabled", true) })
	if pool {
		o.risks = append(o.risks, "Reload enabled pools on all members, review aggregate pool files")
		s.check += ", PgBouncer"
	} else if d.pool() {
		o.notice("PgBouncer disabled on all members, skipped")
	}
	s.businessRows = businessRows(kind, remove, pool, len(s.delegates) > 0, d.fields["baseline"] != nil)
	if !remove && kind == "db" && d.fields["extensions"] != nil {
		o.risks = append(o.risks, "Apply declared database extensions. Required OS packages must be installed first")
	}
	return nil
}

func (d *declaration) pool() bool {
	return d.fields["pgbouncer"] == true || d.key == "pg_databases" && d.fields["pgbouncer"] != false
}

func primary(ts targets) *failure {
	n := 0
	for _, t := range ts {
		if t.Role == "primary" {
			n++
		}
	}
	if n != 1 {
		return badConfig("expected exactly one declared primary")
	}
	return nil
}

func (o *operation) plan() *output.Plan {
	p := &output.Plan{API: output.APIVersion, Command: "pig " + o.Module + " " + o.Action, Boundary: "pigsty", Expected: "Verify each requested change independently", Risks: o.risks, NextActions: o.after, Actions: []output.Action{}, Preconditions: []output.Check{{Name: "static identity and scope", Status: "passed"}}}
	if o.confirm {
		p.Confirmation = "required before changes"
	}
	if o.Offline {
		p.Boundary = "inventory-only"
		p.Expected = "Declaration saved. Runtime unchanged."
		if o.declaration.change == "none" {
			p.Expected = "Already marked absent. Runtime unchanged."
		}
		p.NextActions = []output.NextAction{o.retry()}
	}
	p.Affects = append(p.Affects, output.Resource{Type: "inventory", Name: o.File, Impact: "read"})
	if o.Home != "" {
		p.Affects = append(p.Affects, output.Resource{Type: "project", Name: o.Home})
	}
	if d := o.declaration; d != nil {
		p.Affects = append(p.Affects, output.Resource{Type: d.key, Name: o.Name, Impact: d.change, Detail: o.selected[0].Cluster})
		if d.change != "none" {
			keys := []string{"state"}
			if d.change == "insert" {
				keys = slices.Sorted(maps.Keys(d.fields))
				if o.Password.Source != "" {
					keys = append(keys, "password")
				}
			}
			p.Affects[0].Impact = d.change
			p.Affects[0].Detail = d.path.String()
			p.Actions = append(p.Actions, output.Action{Step: 1, Description: d.change + " " + o.Name + " in " + d.key + " (" + strings.Join(keys, ", ") + ")"})
		}
	}
	for _, t := range o.selected {
		p.Affects = append(p.Affects, output.Resource{Type: "target", Name: t.Host, Impact: o.Action, Detail: t.Instance})
	}
	if !o.Offline {
		p.Preconditions = append(p.Preconditions, output.Check{Name: "effective inventory, playbook compatibility, exact host limits, live identity, protection and availability", Status: "pending"})
	}
	for _, s := range o.steps {
		description := strings.Join(s.args(o.Forks), " ")
		if o.Plan && o.Display != nil {
			description = o.describe(s)
		}
		p.Actions = append(p.Actions, output.Action{Step: len(p.Actions) + 1, Description: description})
		for _, h := range s.delegates {
			p.Affects = append(p.Affects, output.Resource{Type: "delegate", Name: h, Impact: s.play, Detail: s.tags})
		}
		p.Verifications = append(p.Verifications, output.Check{Name: s.check, Status: "pending"})
	}
	return p
}

type backend interface {
	prepare(context.Context, *operation, *step) *failure
	preflight(context.Context, *operation, *step) (bool, *failure)
	apply(context.Context, *operation, *step) *failure
	verify(context.Context, *operation, *step) *failure
}

func (r Request) Run(ctx context.Context) (*output.Plan, *output.Result) { return r.run(ctx, live{}) }

func (r Request) run(ctx context.Context, b backend) (*output.Plan, *output.Result) {
	if r.Plan && r.Yes || r.Verbosity < -3 || r.Verbosity > 4 || r.Forks < 0 || r.Offline && r.Forks != 0 {
		return nil, r.Invalid("incompatible confirmation, verbosity or forks options")
	}
	x, f := readIndex(r.File)
	if f != nil {
		return nil, r.error(f)
	}
	o, f := r.build(x)
	if f != nil {
		return nil, r.error(f)
	}
	if r.Plan {
		return o.plan(), nil
	}
	return nil, o.execute(ctx, b)
}

func (o *operation) execute(ctx context.Context, b backend) *output.Result {
	rec := &receipt{Module: o.Module, Action: o.Action, Runtime: "not_run", notices: o.notices, Targets: o.selected.display(""), Inventory: inventoryResult{"unchanged", "none"}, Steps: []stepResult{}}

	d := o.declaration
	if d != nil && d.change != "none" {
		rec.Inventory.Change = d.change
		rec.Steps = append(rec.Steps, stepResult{Name: "inventory", State: "pending"})
	}
	start := len(rec.Steps)
	for _, s := range o.steps {
		rec.Steps = append(rec.Steps, stepResult{Name: strings.Join(s.args(o.Forks), " "), Hosts: s.direct.hosts(), Delegates: s.delegates, State: "pending"})
	}

	if !o.Offline && (!o.confirm || o.Yes || o.Confirm != nil) {
		o.view = o.startView(o.steps[0], 1)
	}
	takeover, f := o.authorize(ctx, b)
	rec.Notes = o.risks
	if f != nil {
		o.view.Finish(false)
		rec.stopped = "Stopped before changes · " + o.Module + " " + o.Action + "  /  " + o.subject()
		return o.stop(rec, f)
	}
	if start > 0 {
		if f = o.saveDeclaration(ctx, b, rec, takeover); f != nil {
			o.view.Finish(false)
			rec.stopped = "Stopped while saving or checking the declaration for " + o.Name
			return o.stop(rec, f)
		}
		o.view.InventorySaved()
	}

	if o.Offline {
		rec.Checks = []output.Check{{Name: "runtime", Status: "not_run"}}
		msg := "Declaration saved. Runtime unchanged."
		if start == 0 {
			msg = "Already marked absent. Runtime unchanged."
		}
		return output.OK(msg, rec).WithNextActions(o.retry())
	}
	return o.runSteps(ctx, b, rec, start, takeover)
}

func (o *operation) runSteps(ctx context.Context, b backend, rec *receipt, start int, takeover bool) *output.Result {
	for i, s := range o.steps {
		state := &rec.Steps[start+i]

		if i > 0 {
			o.view = o.startView(s, i+1)
		}
		f := o.perform(ctx, b, s, state, i == 0 && takeover)
		if f == nil && i+1 < len(o.steps) {
			o.view.Advance()
		} else {
			o.view.Finish(f == nil)
		}
		o.view = nil
		if f != nil {
			rec.interrupt(s, state, f, i)
			rec.stopped = o.failureSummary(s, state, i)
			res := o.stop(rec, f)
			if o.Module == "pgsql" && o.Action == "add-ins" && s.tags == "pg_service" {
				scope := strings.Join(s.direct.hosts(), ",")
				if len(s.delegates) > 0 {
					scope = "cls=" + s.direct[0].Cluster
				}
				res.NextActions = []output.NextAction{o.follow("set-svc", scope, "Member joined. Refresh services only")}
			}
			return res
		}

		state.State = "done"
		rec.Runtime = "partial"
		rec.Checks = append(rec.Checks, output.Check{Name: s.check, Status: "passed"})
	}
	rec.Runtime = "verified"
	msg := "Requested changes verified"
	if o.Display != nil {
		msg = fmt.Sprintf("%s %s  /  %s  ·  verified", o.Module, o.Action, o.subject())
		if o.Verbosity == -2 && rec.Inventory.State == "written" {
			msg += "  ·  inventory saved"
		}
		if len(o.steps) > 1 {
			msg += fmt.Sprintf("  ·  %d steps", len(o.steps))
		}
	}
	return output.OK(msg, rec).WithNextActions(o.after...)
}

func (o *operation) stop(rec *receipt, f *failure) *output.Result {
	r := o.error(f)
	r.Data = rec
	if o.declaration != nil && (rec.Inventory.State == "written" || o.declaration.change == "none") {
		r.NextActions = []output.NextAction{o.retry()}
	}
	return r
}

func (o *operation) authorize(ctx context.Context, b backend) (bool, *failure) {
	denied := &failure{category: output.CAT_CONFIRM, message: "confirmation required, review --plan and pass --yes to confirm"}
	if o.confirm && !o.Yes && o.Confirm == nil {
		return false, denied
	}
	takeover := false
	if !o.Offline {
		for i, s := range o.steps {
			if f := b.prepare(ctx, o, s); f != nil {
				if len(o.steps) > 1 {
					f = &failure{category: f.category, message: fmt.Sprintf("preflight %d/%d (%s) · %s", i+1, len(o.steps), s.play, f.message)}
				}
				return false, f
			}
		}
		var f *failure
		takeover, f = b.preflight(ctx, o, o.steps[0])
		if f != nil {
			return false, f
		}
		if takeover {
			o.confirm = true
			o.risks = append(o.risks, "TAKEOVER: existing runtime object will receive declared attributes and credentials")
		}
	}
	if o.confirm && !o.Yes {
		approved := false
		if o.Confirm != nil {
			o.view.Prompt(func() { approved = o.Confirm(o.warning()) })
		}
		if !approved {
			return false, denied
		}
	}
	if ctx.Err() != nil {
		return false, conflict("operation interrupted before execution")
	}
	if !o.x.unchanged() {
		return false, conflict("inventory changed after selection")
	}

	return takeover, nil
}
func (o *operation) saveDeclaration(ctx context.Context, b backend, rec *receipt, takeover bool) *failure {
	d := o.declaration
	password := ""
	if o.Password.Source != "" {
		var f *failure
		o.view.Prompt(func() { password, f = o.Password.read() })
		if f != nil {
			return f
		}
	}
	candidate, f := d.candidate(o.x, password)
	if f != nil {
		return f
	}
	if !o.Offline {
		now, f := b.preflight(ctx, o, o.steps[0])
		if f != nil {
			return f
		}
		if takeover != now {
			return conflict("runtime object changed after confirmation")
		}
	}
	rec.Steps[0].Started = true
	if f = o.x.save(ctx, candidate); f != nil {
		rec.Steps[0].State = "failed"
		if f.category == output.CAT_OPERATION && !o.x.unchanged() {
			rec.Inventory.State, rec.Steps[0].State = "unknown", "unknown"
			if current, err := readIndex(o.File); err == nil && current.doc.Revision() == candidate.Revision() {
				rec.Inventory.State = "written"
			}
			return failed("inventory replacement or durability uncertain, inspect the file before retrying")
		}
		return f
	}
	rec.Inventory.State = "written"
	rec.Steps[0].State = "done"
	fresh, f := readIndex(o.File)
	if f != nil || fresh.doc.Revision() != candidate.Revision() {
		return conflict("saved inventory changed, review the new revision before retrying")
	}
	consume := o.Request
	consume.Action = strings.Replace(consume.Action, "add-", "set-", 1)
	consume.Password = Password{}
	consume.Fields = nil
	next, f := consume.build(fresh)
	if f != nil {
		return f
	}
	if !sameHosts(o.selected.hosts(), next.selected.hosts()) || next.declaration.change != "none" {
		return conflict("saved declaration no longer matches the confirmed operation")
	}
	o.x, o.selected, o.declaration, o.steps = fresh, next.selected, next.declaration, next.steps

	return nil
}
func (o *operation) perform(ctx context.Context, b backend, s *step, state *stepResult, takeover bool) *failure {
	if !o.x.unchanged() {
		return conflict("inventory revision changed before execution")
	}
	if f := b.prepare(ctx, o, s); f != nil {
		return f
	}
	now, f := b.preflight(ctx, o, s)
	if f != nil {
		return f
	}
	if takeover != now {
		return conflict("runtime object changed, reassess takeover")
	}
	if !o.x.unchanged() || ctx.Err() != nil {
		return conflict("operation interrupted or revision changed")
	}
	state.Started = true
	o.view.Applying()
	f = b.apply(ctx, o, s)
	if f == nil {
		state.verifying = true
		o.view.Verify(s.check)
		f = b.verify(ctx, o, s)
	}

	return f
}

func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, 30*time.Second)
}

func (o *operation) failureSummary(s *step, state *stepResult, i int) string {
	phase := "preflight"
	if state.Started {
		phase = "execution"
	}
	if state.verifying {
		phase = "verification"
	}
	text := fmt.Sprintf("Stopped during %s · %s\n  %s", phase, o.stepTitle(s, i+1), s.scope())
	if i > 0 {
		text += fmt.Sprintf("\n%d of %d steps verified.", i, len(o.steps))
	}
	if state.Started {
		text += "\nCheck live state before retrying."
	}
	return text
}

func (rec *receipt) interrupt(s *step, state *stepResult, f *failure, i int) {
	if state.Started {
		state.State = "failed"
		rec.Runtime = "failed"
		if f.unobserved || f.category == output.CAT_NETWORK || f.category == output.CAT_INTERNAL {
			state.State = "unknown"
			rec.Runtime = "unknown"
		}
		if i > 0 {
			rec.Runtime = "partial"
		}
		rec.Checks = append(rec.Checks, output.Check{Name: s.check, Status: state.State})

	}
}

func (o *operation) businessRisks(d *declaration) {
	if o.Password.Plaintext {
		o.confirm = true
		o.risks = append(o.risks, "Plaintext password stored on disk and potentially in version history")
	}
	if o.Password.Source != "" && !o.Password.Plaintext {
		o.risks = append(o.risks, "Inventory stores a salted SCRAM-SHA-256 verifier")
	}
	if o.Password.Source == "argument" {
		o.risks = append(o.risks, "Command line passwords may be visible in process listings and shell history")
	}
	if strings.HasPrefix(o.Action, "del-") {
		o.risks = append(o.risks, "Deletion retains the absent entry and its credentials, may terminate sessions or affect dependencies")
	}
	if d.change == "insert" {
		o.risks = append(o.risks, "An existing unmanaged object requires confirmation before takeover")
	}
	for _, k := range []string{"createdb", "createrole", "superuser", "replication", "bypassrls", "login", "inherit"} {
		if d.fields[k] == true {
			o.confirm = true
			o.risks = append(o.risks, "Review explicit role privileges")
			break
		}
	}
	if template, ok := d.fields["template"].(string); ok && template != "template0" && template != "template1" {
		o.confirm = true
		o.risks = append(o.risks, "Creating a database from a custom template may terminate template sessions")
	}
	if d.fields["expire_in"] != nil {
		o.notice("Reapplying relative expiry may extend access")
	}
	if roles := d.fields["roles"]; roles != nil {
		encoded, _ := json.Marshal(roles)
		if !o.Offline || strings.Contains(string(encoded), "admin") || strings.Contains(string(encoded), "pg_") {
			o.confirm = true
			o.risks = append(o.risks, "Review role memberships and inherited privileges")
		}
	}
}
