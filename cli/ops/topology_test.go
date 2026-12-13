package ops

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestPostgresLifecycle(t *testing.T) {
	x := fixture(t, lab)
	r := request(x, "add-ins", "")
	r.Selector = "pg-test-3"
	r.WithNode = true
	b := &recorder{failAt: 3}
	_, result := r.run(t.Context(), b)
	if result.Success || len(b.steps) != 3 || b.steps[0].play != "node.yml" || len(b.steps[1].direct) != 1 || b.steps[2].tags != "pg_service" || !slices.Equal(b.steps[2].direct.hosts(), []string{"10.10.10.11", "10.10.10.12"}) || len(result.NextActions) != 1 || !strings.Contains(result.NextActions[0].Command, "set-svc") {
		t.Fatal(result)
	}
	r.Action = "del-ins"
	r.WithNode = false
	r.KeepData = true
	r.KeepBackup = true
	o, f := r.build(x)
	if f != nil {
		t.Fatal(f)
	}
	for _, k := range []string{"pg_rm_pkg", "pg_rm_data", "pg_rm_backup"} {
		if o.steps[0].vars[k] != false {
			t.Fatal(k)
		}
	}
	for _, sel := range []string{"pg-test", "pg-test-1", "pg-test-2,pg-meta-1", "all"} {
		r.Selector = sel
		if _, f := r.build(x); f == nil {
			t.Fatal(sel)
		}
	}
	r.Action = "del-cls"
	r.Selector = "pg-test"
	if _, f := r.build(fixture(t, strings.Replace(lab, "pg_users: []", "pg_safeguard: true", 1))); f == nil {
		t.Fatal("protection")
	}
}
func TestConfiguration(t *testing.T) {
	x := fixture(t, lab)
	for _, only := range []string{"postgres", "pgbouncer", ""} {
		r := request(x, "set-hba", "")
		r.Only = only
		r.Selector = "pg-test-2"
		o, f := r.build(x)
		if f != nil || len(o.steps[0].direct) != 1 || strings.Contains(o.steps[0].tags, "pgbouncer") != (only != "postgres") {
			t.Fatal(only, f)
		}
	}
	for _, provider := range []string{"infra", "broken"} {
		x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_service_provider: "+provider, 1))
		r := request(x, "set-svc", "")
		o, f := r.build(x)
		if (f == nil) != (provider == "infra") || f == nil && len(o.steps[0].delegates) != 2 {
			t.Fatal(f)
		}
		r.Selector = "pg-test-2"
		if _, f := r.build(x); f == nil {
			t.Fatal("subset")
		}
	}
	r := request(x, "set-ssh", "")
	r.Selector = "pg-test-1"
	if _, f := r.build(x); f == nil {
		t.Fatal("partial SSH")
	}
}
func TestMachines(t *testing.T) {
	x := fixture(t, lab)
	r := Request{Module: "node", Action: "add-pkg", File: x.doc.Name(), Selector: "pgsql.ins=pg-test-2,redis.ins=redis-test-1-*", Packages: []string{"jq", "htop"}}
	b := &recorder{}
	_, res := r.run(t.Context(), b)
	if !res.Success || len(b.steps[0].direct) != 1 || b.steps[0].vars["node_packages"].([]string)[1] != "htop" {
		t.Fatal(res)
	}
	r.Packages = []string{"-x"}
	if _, f := r.build(x); f == nil {
		t.Fatal("invalid package")
	}
	for _, mod := range []string{"node", "infra"} {
		r = Request{Module: mod, Selector: "infra-2", Action: "set-repo", Modules: []string{"node", "pgsql"}}
		if mod == "node" {
			r.Selector = "10.10.10.11"
		}
		o, f := r.build(x)
		if f != nil {
			t.Fatal(f)
		}
		if !strings.Contains(strings.Join(o.steps[0].args(0), " "), "node,pgsql") {
			t.Fatal(o)
		}
	}
	r.Action = "set-env"
	r.Only = "etcd"
	o, _ := r.build(x)
	if o.steps[0].tags != "env_etcd" {
		t.Fatal("wrong env")
	}
	r.Action = "del"
	r.Only = ""
	r.Selector = "infra"
	if _, f := r.build(x); f == nil {
		t.Fatal("bulk removal")
	}
}

type switched struct {
	recorder
	checks int
}

func (b *switched) preflight(context.Context, *operation, *step) (bool, *failure) {
	b.checks++
	if b.checks == 2 {
		return false, conflict("switched")
	}
	return false, nil
}
func TestRecheck(t *testing.T) {
	x := fixture(t, lab)
	r := request(x, "del-ins", "")
	r.Selector = "pg-test-3"
	b := &switched{}
	_, res := r.run(t.Context(), b)
	if res.ExitCode() != 9 || len(b.steps) != 0 {
		t.Fatal(res)
	}
}
