package ops

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestEtcdQuorum(t *testing.T) {
	x := fixture(t, lab)
	r := Request{Module: "etcd", Action: "set-conf", Selector: "etcd", Yes: true, File: x.doc.Name()}
	o, f := r.build(x)
	if f != nil || len(o.steps) != 3 {
		t.Fatal(f)
	}
	ts := o.selected
	ev := evidence{Observation: Observation{MemberID: "2", Leader: "2", ClusterID: "cluster"}}
	for i, n := range ts {
		ev.Members = append(ev.Members, member{fmt.Sprint(i + 1), n.Instance, "https://" + n.Host + ":2380", false, true})
	}
	if f := o.quorum(ev, ts[0], false, false); f != nil {
		t.Fatal(f)
	}
	ev.Members[2].Healthy = false
	if o.quorum(ev, ts[0], false, false) == nil {
		t.Fatal("two healthy voters cannot restart one")
	}
	ev.Members[2].Healthy = true
	ev.Members[2].Learner = true
	if o.quorum(ev, ts[0], false, false) == nil {
		t.Fatal("unexpected learner")
	}
	ev.Members[2].Learner = false
	ev.Members[2].ID = "new"
	if o.quorum(ev, ts[0], false, false) == nil {
		t.Fatal("same peer changed ID")
	}
	ev.Members[2].ID = "3"
	r.Action = "del-ins"
	r.Selector = "etcd-1"
	o, f = r.build(x)
	if f != nil || len(o.steps) != 2 || o.steps[0].tags != "etcd_leave" {
		t.Fatal(f)
	}
	if o.quorum(ev, ts[0], true, true) == nil {
		t.Fatal("still present")
	}
	ev.Members = ev.Members[1:]
	if f := o.quorum(ev, ts[0], true, true); f != nil {
		t.Fatal(f)
	}
	b := &recorder{failAt: -1}
	_, res := r.run(t.Context(), b)
	if res.Success || len(b.steps) != 1 {
		t.Fatal("cleanup after failed leave")
	}
	r.Action = "add-ins"
	o, f = r.build(x)
	if f != nil || o.steps[0].vars["etcd_init"] != "existing" {
		t.Fatal(f)
	}
	if f := o.quorum(ev, o.selected[0], false, false); f != nil {
		t.Fatal(f)
	}
	r.Action = "del-cls"
	r.Selector = "etcd"
	o, _ = r.build(x)
	if o.etcdCheck(t.Context(), o.steps[0], false) == nil {
		t.Fatal("dependent PG")
	}
	r.Action = "set-cert"
	r.Forks = 2
	if _, f := r.build(x); f == nil {
		t.Fatal("parallel")
	}
}
func TestRedisPairs(t *testing.T) {
	x := fixture(t, lab)
	r := Request{Module: "redis", Action: "set-conf", Selector: "redis-test-1-6379,redis-test-2-6380", File: x.doc.Name(), Yes: true}
	b := &recorder{}
	_, res := r.run(t.Context(), b)
	if !res.Success || len(b.steps) != 2 {
		t.Fatal(res)
	}
	for i, s := range b.steps {
		if s.vars["redis_port"] != 6379+i || len(s.direct) != 1 || s.direct[0].Host != fmt.Sprintf("10.10.10.%d", 12+i) {
			t.Fatal(s)
		}
	}
	for _, tc := range []struct {
		action, sel string
		valid       bool
	}{
		{"del-ins", "10.10.10.12", false}, {"del-ins", "10.10.10.12:6379", true}, {"del-node", "redis-test-1-6379", false}, {"del-node", "redis-test-1", true},
		{"del-ins", "redis-test-1-6379,redis-test-2-6380", false}, {"set-exporter", "redis-test-1-6379", false}, {"set-monitor", "redis-test-1", true}, {"set-sentinel", "redis-test", false}, {"add-node", "10.10.10.12", true},
	} {
		r.Action, r.Selector = tc.action, tc.sel
		o, f := r.build(x)
		if tc.valid != (f == nil) {
			t.Fatal(tc, f)
		}
		if f == nil && r.Action == "del-ins" && o.steps[0].vars["redis_rm_pkg"] != false {
			t.Fatal("shared package removal")
		}
	}
	for _, mode := range []string{"cluster", "sentinel"} {
		body := strings.Replace(lab, "redis_cluster: redis-test", "redis_cluster: redis-test, redis_mode: "+mode+", redis_sentinel_monitor: [{name: example, host: 192.0.2.3}]", 1)
		x := fixture(t, body)
		r.Action = "add-cls"
		r.Selector = "redis-test"
		if _, f := r.build(x); f != nil {
			t.Fatal(mode, f)
		}
		r.Action = "set-sentinel"
		if _, f := r.build(x); (f == nil) != (mode == "sentinel") {
			t.Fatal(mode)
		}
		if mode == "cluster" {
			r.Action = "del-node"
			r.Selector = "redis-test-1"
			if _, f := r.build(x); f == nil {
				t.Fatal("native cluster shrink")
			}
		}
	}
}

func TestRedisReadinessAfterRestart(t *testing.T) {
	x := fixture(t, lab)
	o, f := (Request{Module: "redis", Action: "set-conf", Selector: "redis-test-1-6379"}).build(x)
	if f != nil {
		t.Fatal(f)
	}
	s := o.steps[0]
	calls := 0
	o.probeTarget = func(ctx context.Context, target *target, params map[string]any) (evidence, *failure) {
		calls++
		if target.Port != 6379 || params["redis_action"] != "set-conf" {
			t.Fatal("probe changed target")
		}
		return evidence{Exists: true, Ready: calls == 2, Verified: calls == 2}, nil
	}
	if f := o.redisCheck(t.Context(), s, false); f == nil || calls != 1 {
		t.Fatal("preflight must fail immediately", f, calls)
	}
	calls = 0
	if f := o.redisCheck(t.Context(), s, true); f != nil || calls != 2 {
		t.Fatal("expected one follow-up observation", f, calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if f := o.redisCheck(ctx, s, true); f == nil || calls != 3 {
		t.Fatal("ignored cancellation", f, calls)
	}
	o.probeTarget = func(context.Context, *target, map[string]any) (evidence, *failure) {
		calls++
		return evidence{Exists: true}, failed("inconclusive observation")
	}
	if f := o.redisCheck(t.Context(), s, true); f == nil || calls != 4 {
		t.Fatal("retried failed observation", f, calls)
	}
}
