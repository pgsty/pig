package ops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pig/internal/output"
)

func TestPasswordSources(t *testing.T) {
	const secret = "  arbitrary'身  "
	for _, v := range []string{secret, "different", "cancel"} {
		n := 0
		password := Password{Source: "prompt", Plaintext: true, prompt: func() ([]byte, error) {
			n++
			if n == 1 {
				return []byte(secret), nil
			}
			if v == "cancel" {
				return nil, errors.New("cancelled")
			}
			return []byte(v), nil
		}}
		value, f := password.read()
		if n != 2 || (f == nil) != (v == secret) || f == nil && value != secret {
			t.Fatal("prompt state")
		}
	}
	t.Setenv("OPS_SECRET", secret)
	d := t.TempDir()
	path := filepath.Join(d, "secret")
	if err := os.WriteFile(path, []byte(secret+"\r\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, p := range []Password{{Source: "env", Value: "OPS_SECRET"}, {Source: "file", Value: path}, {Source: "stdin", stdin: strings.NewReader(secret + "\n")}} {
		p.Plaintext = true
		if got, f := p.read(); f != nil || got != secret {
			t.Fatal("source altered whitespace")
		}
	}
	for _, bad := range []string{"", "\n", "a\n\n", "one\rtwo", "x\x00", "SCRAM-SHA-256$existing", "md5" + strings.Repeat("0", 32)} {
		if _, f := (Password{Source: "stdin", stdin: strings.NewReader(bad)}).read(); f == nil {
			t.Fatal("invalid secret accepted")
		}
	}
	for _, k := range []string{"prompt", "stdin", "file", "env", "argument"} {
		x := fixture(t, lab)
		r := request(x, "add-user", "alice")
		r.Plan, r.Yes = true, false
		r.Password = Password{Source: k, Value: "MISSING_OPS_INPUT", prompt: func() ([]byte, error) { t.Fatal("read password during plan"); return nil, nil }, stdin: unreadable{t}}
		b := &recorder{}
		p, res := r.run(t.Context(), b)
		if res != nil || p == nil || len(b.calls) != 0 || !x.unchanged() {
			t.Fatal(k, res)
		}
	}
}

type unreadable struct{ t *testing.T }

func (u unreadable) Read([]byte) (int, error) { u.t.Fatal("read stdin during plan"); return 0, nil }

func TestRevisionBarriers(t *testing.T) {
	for _, mode := range []string{"rewrite", "replace", "link", "after-save"} {
		x := fixture(t, lab)
		r := request(x, "add-user", "alice")
		b := &recorder{}
		calls := 0
		b.onPrepare = func() {
			calls++
			if (mode == "after-save") != (calls == 2) {
				return
			}
			other := r.File + ".external"
			if err := os.WriteFile(other, []byte(lab+"# external\n"), 0600); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "replace":
				if err := os.Rename(other, r.File); err != nil {
					t.Fatal(err)
				}
			case "link":
				if err := os.Rename(r.File, r.File+".old"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(other, r.File); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.WriteFile(r.File, []byte(lab+"# external\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
		}
		_, res := r.run(t.Context(), b)
		body, _ := os.ReadFile(r.File)
		if res.Success || string(body) != lab+"# external\n" || len(b.steps) != 0 || (res.Data.(*receipt).Inventory.State == "written") != (mode == "after-save") {
			t.Fatal(mode, res)
		}
	}
}

func TestEffectiveScope(t *testing.T) {
	x := fixture(t, strings.Replace(lab, "10.10.10.13: {etcd_seq:", "10.10.10.19: {etcd_seq:", 1))
	if x.groups["etcd"][0] != "10.10.10.19" {
		t.Fatal("lost declaration order")
	}
	raw, _ := json.Marshal(map[string]any{"etcd": map[string]any{"hosts": []string{"10.10.10.14", "10.10.10.15", "10.10.10.19"}}})
	if x.compareGroups(raw) == nil {
		t.Fatal("changed delegate")
	}
	hosts := []string{"192.0.2.1"}
	for _, v := range []string{"hosts (1):\nother", "hosts (2):\n192.0.2.1\nother", "hosts (1):\n192.0.2.2", "hosts (1):", "hosts (0):"} {
		if matchHosts([]byte(v), hosts) == nil {
			t.Fatal(v)
		}
	}
	if matchHosts([]byte("hosts (0):\ntasks:\nhosts (1):\n192.0.2.1"), hosts) != nil {
		t.Fatal("controller CA play should have no hosts")
	}
	for _, key := range []string{"admin", "inherit", "set"} {
		body := strings.Replace(lab, "pg_users: []", "pg_users: [{name: alice, roles: [{name: member, "+key+": false}]}]", 1)
		x := fixture(t, body)
		if _, f := request(x, "set-user", "alice").build(x); f == nil {
			t.Fatal("unsafe grant option")
		}
	}
}

// Exercise the production guards and postconditions while recording the only
// step that would mutate a target.
type scenario struct {
	live
	observe func(context.Context, *target, map[string]any) (evidence, *failure)
	steps   []*step
}

func (b *scenario) prepare(_ context.Context, o *operation, _ *step) *failure {
	o.probeTarget = b.observe
	return nil
}
func (b *scenario) apply(_ context.Context, _ *operation, s *step) *failure {
	b.steps = append(b.steps, s)
	return nil
}
func healthy(t *target) evidence {
	return evidence{Observation: Observation{Role: t.Role, Status: "healthy"}, Exists: true, Ready: true, Verified: true}
}

func TestLivePGGuards(t *testing.T) {
	for _, action := range []string{"add-cls", "add-ins", "del-ins"} {
		x := fixture(t, lab)
		r := request(x, action, "")
		if action != "add-cls" {
			r.Selector = "pg-test-3"
		}
		r.WithNode = action == "add-cls"
		for _, reject := range []bool{false, true} {
			b := &scenario{}
			b.observe = func(_ context.Context, t *target, p map[string]any) (evidence, *failure) {
				ev := healthy(t)
				if p["empty"] == true {
					ev.Exists = reject && t.seq == 3
				}
				if reject && action == "del-ins" && t.seq == 3 {
					ev.Role = "primary"
				}
				return ev, nil
			}
			_, res := r.run(t.Context(), b)
			if res.Success == reject || reject && len(b.steps) > 0 {
				t.Fatal(action, reject, res)
			}
		}
	}
}

func TestLiveBusinessPostconditions(t *testing.T) {
	for _, kind := range []string{"user", "db"} {
		for _, outcome := range []string{"ok", "stale", "lost", "probe-exit", "delegate"} {
			if kind == "user" && outcome == "delegate" {
				continue
			}
			x := fixture(t, strings.NewReplacer("pg_users: []", "pg_users: [{name: alice, pgbouncer: true}]", "pg_databases: []", "pg_databases: [{name: alice}]").Replace(lab))
			r := request(x, "del-"+kind, "alice")
			b := &scenario{}
			b.observe = func(_ context.Context, t *target, p map[string]any) (evidence, *failure) {
				ev := healthy(t)
				if p["after"] == true {
					ev.Exists = false
					if outcome == "probe-exit" {
						return evidence{}, failed("read-only playbook exited 2")
					}
					if outcome == "lost" {
						return evidence{}, &failure{category: output.CAT_NETWORK, message: "timed out"}
					}
					if outcome == "stale" && t.seq == 2 {
						ev.Verified = false
					}
				}
				if p["datasources"] != nil && outcome == "delegate" {
					ev.Verified = false
				}
				return ev, nil
			}
			_, res := r.run(t.Context(), b)
			body, _ := os.ReadFile(r.File)
			if res.Success != (outcome == "ok") || len(b.steps) != 1 || !strings.Contains(string(body), "absent") {
				t.Fatal(kind, outcome, res)
			}
			if !res.Success && (len(res.NextActions) != 1 || !strings.Contains(res.NextActions[0].Command, "del-"+kind)) {
				t.Fatal("retry")
			}
			if !res.Success {
				want := "failed"
				if outcome == "lost" || outcome == "probe-exit" {
					want = "unknown"
				}
				rec := res.Data.(*receipt)
				if rec.Inventory.State != "written" || rec.Runtime != want || rec.Steps[len(rec.Steps)-1].State != want || rec.Checks[len(rec.Checks)-1].Status != want {
					t.Fatal(kind, outcome, rec)
				}
				if strings.Contains(res.NextActions[0].Command, " -y") || strings.Contains(res.NextActions[0].Command, "--yes") {
					t.Fatal("retry must ask again")
				}
			}
		}
	}
}

func TestLiveRedisGuards(t *testing.T) {
	for _, stale := range []bool{true, false} {
		x := fixture(t, lab)
		r := Request{Module: "redis", Action: "del-ins", Selector: "10.10.10.12:6379", Yes: true, File: x.doc.Name()}
		b := &scenario{}
		checked := 0
		b.observe = func(_ context.Context, tgt *target, p map[string]any) (evidence, *failure) {
			ev := healthy(tgt)
			if tgt.Port == 6381 && stale {
				ev.Ready = false
			}
			if p["monitor"] != nil {
				checked++
				if !slices.Equal(p["ports"].([]int), []int{6380, 6381}) {
					t.Fatal("old target was registered")
				}
			}
			return ev, nil
		}
		_, res := r.run(t.Context(), b)
		if res.Success == stale || stale && len(b.steps) > 0 || !stale && checked != 2 {
			t.Fatal(stale, res)
		}
	}
}

func TestLiveEtcdTransitions(t *testing.T) {
	for _, action := range []string{"set-cert", "del-ins", "add-ins", "add-cls"} {
		for _, fail := range []bool{false, true} {
			x := fixture(t, lab)
			r := Request{Module: "etcd", Action: action, Selector: "etcd", Yes: true, File: x.doc.Name()}
			if strings.HasSuffix(action, "-ins") {
				r.Selector = "etcd-3"
			}
			b := &scenario{}
			b.observe = func(_ context.Context, tgt *target, p map[string]any) (evidence, *failure) {
				ev := healthy(tgt)
				if p["empty"] == true {
					ev.Exists = fail && action == "add-cls"
					return ev, nil
				}
				if p["removed"] == true {
					return ev, nil
				}
				ev.ClusterID, ev.MemberID, ev.Leader = "001", fmt.Sprint(tgt.seq), "1"
				for _, n := range x.objects["etcd"] {
					if n.seq == 3 && (action == "add-ins" && len(b.steps) == 0 || action == "del-ins" && len(b.steps) > 0 && !fail) {
						continue
					}
					ok := !(action == "set-cert" && len(b.steps) > 0 && n.seq == 1 && fail)
					id := fmt.Sprint(n.seq)
					if action == "add-ins" && len(b.steps) > 0 && fail && n.seq == 2 {
						id = "other"
					}
					ev.Members = append(ev.Members, member{id, n.Instance, "https://" + n.IP + ":2380", false, ok})
				}
				return ev, nil
			}
			_, res := r.run(t.Context(), b)
			if fail == res.Success || fail && len(b.steps) > 1 {
				t.Fatal(action, fail, res)
			}
		}
	}
}

func TestMachinePreconditions(t *testing.T) {
	x := fixture(t, lab)
	for _, m := range []string{"node", "infra"} {
		for _, busy := range []bool{false, true} {
			b := &scenario{}
			checked := 0
			b.observe = func(_ context.Context, n *target, p map[string]any) (evidence, *failure) {
				ev := healthy(n)
				if p["preflight"] == "del" {
					ev.Verified = !busy
				}
				if p["delegate"] == "del" {
					checked++
				}
				return ev, nil
			}
			r := Request{Module: m, Action: "del", File: x.doc.Name(), Selector: "10.10.10.11", Yes: true}
			_, result := r.run(t.Context(), b)
			if result.Success == busy || busy && len(b.steps) > 0 || !busy && (len(b.steps) != 1 || b.steps[0].play != m+"-rm.yml" || checked != 2) {
				t.Fatal(m, busy, result)
			}
		}
	}
	r := Request{Module: "infra", Action: "add", File: x.doc.Name(), Selector: "infra-2", Home: t.TempDir()}
	b := &scenario{}
	b.observe = func(_ context.Context, n *target, p map[string]any) (evidence, *failure) {
		ev := healthy(n)
		ev.Exists = n.Instance != "infra-2"
		return ev, nil
	}
	_, result := r.run(t.Context(), b)
	if result.Success || len(b.steps) != 0 {
		t.Fatal("ignored missing CA")
	}
	dir := filepath.Join(r.Home, "files/pki/ca")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ca.crt", "ca.key"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, result = r.run(t.Context(), b)
	if !result.Success || len(b.steps) != 1 || !slices.Equal(b.steps[0].direct.hosts(), []string{"10.10.10.11"}) {
		t.Fatal(result)
	}
	r.Action = "set-repo"
	disabled := fixture(t, strings.Replace(lab, "infra_seq: 2", "infra_seq: 2, repo_enabled: false", 1))
	if _, f := r.build(disabled); f == nil {
		t.Fatal("disabled repository")
	}
	r.Action = "del"
	last := fixture(t, strings.Replace(lab, "10.10.10.10: {infra_seq: 1}, ", "", 1))
	if _, f := r.build(last); f == nil {
		t.Fatal("last member")
	}
}

func TestPolicyChecks(t *testing.T) {
	for _, tc := range []struct{ module, action, selector, field, extra string }{
		{"etcd", "del-cls", "etcd", "etcd_seq: 1", "etcd_safeguard: true"},
		{"redis", "del-cls", "redis-test", "redis_cluster: redis-test", "redis_safeguard: true"},
		{"redis", "del-node", "redis-test-1", "redis_cluster: redis-test", "redis_fs_main: /"},
		{"pgsql", "del-cls", "pg-test", "pg_role: primary", "pg_safeguard: '{{ policy }}'"},
		{"etcd", "add-cls", "etcd", "etcd_seq: 2", "etcd_cluster: other"},
		{"redis", "add-ins", "10.10.10.12:6379", "redis_cluster: redis-test", "redis_port: 6380"},
	} {
		x := fixture(t, strings.Replace(lab, tc.field, tc.field+", "+tc.extra, 1))
		r := Request{Module: tc.module, Action: tc.action, Selector: tc.selector, File: x.doc.Name(), Yes: true}
		b := &recorder{}
		_, res := r.run(t.Context(), b)
		if res.Success || len(b.calls) != 0 {
			t.Fatal(tc, res)
		}
	}
	x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_reload: false\n        pgbouncer_enabled: false", 1))
	r := request(x, "set-hba", "")
	o, f := r.build(x)
	if f != nil || len(o.risks) != 6 {
		t.Fatal(f)
	}
	r.Only = "pgbouncer"
	if _, f := r.build(x); f == nil {
		t.Fatal("no enabled component")
	}
	r = request(x, "set-conf", "")
	o, f = r.build(x)
	if f != nil || o.steps[0].skip != "pg_etcd" {
		t.Fatal("unexpected metadata change")
	}
	r = request(x, "set-cert", "")
	o, f = r.build(x)
	if f != nil || !slices.Equal(o.steps[0].delegates, []string{"localhost"}) || len(o.after) != 1 {
		t.Fatal("certificate scope")
	}
}

func TestEtcdLearner(t *testing.T) {
	x := fixture(t, strings.Replace(lab, "etcd_seq: 3", "etcd_seq: 3, etcd_learner: true", 1))
	r := Request{Module: "etcd", Action: "add-ins", Selector: "etcd-3"}
	o, f := r.build(x)
	if f != nil {
		t.Fatal(f)
	}
	tgt := o.selected[0]
	ev := evidence{Observation: Observation{MemberID: "1", Leader: "1", ClusterID: "1"}}
	for _, n := range x.objects["etcd"][:2] {
		ev.Members = append(ev.Members, member{fmt.Sprint(n.seq), n.Instance, "https://" + n.IP + ":2380", false, true})
	}
	if f := o.quorum(ev, tgt, false, false); f != nil {
		t.Fatal(f)
	}
	ev.Members = append(ev.Members, member{"3", tgt.Instance, "https://" + tgt.IP + ":2380", true, true})
	if f := o.quorum(ev, tgt, true, false); f != nil {
		t.Fatal(f)
	}
	ev.Members[1].Healthy = false
	if o.quorum(ev, tgt, true, false) == nil {
		t.Fatal("learner counted as vote")
	}
}

func TestLiveExchange(t *testing.T) {
	x := fixture(t, lab)
	r := request(x, "set-ssh", "")
	for _, missing := range []bool{true, false} {
		b := &scenario{}
		b.observe = func(_ context.Context, n *target, p map[string]any) (evidence, *failure) {
			ev := healthy(n)
			ev.PublicKey = fmt.Sprint(n.seq)
			ev.Authorized = []string{"1", "2", "3"}
			if missing && n.seq == 2 {
				ev.Authorized = ev.Authorized[:2]
			}
			return ev, nil
		}
		_, res := r.run(t.Context(), b)
		if res.Success == missing {
			t.Fatal("peer key coverage", res)
		}
	}
}

func TestRetireEtcd(t *testing.T) {
	x := fixture(t, "all:\n  children:\n    etcd:\n      hosts: {192.0.2.1: {etcd_seq: 1}}\n")
	r := Request{Module: "etcd", Action: "del-cls", Selector: "etcd", File: x.doc.Name()}
	b := &scenario{}
	b.observe = func(_ context.Context, n *target, p map[string]any) (evidence, *failure) {
		e := healthy(n)
		e.MemberID, e.ClusterID, e.Leader = "1", "123", "1"
		e.Members = []member{{"1", "etcd-1", "https://192.0.2.1:2380", false, true}}
		return e, nil
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("PIG_ETCD_SNAPSHOT", "")
	_, res := r.run(t.Context(), b)
	if res.ExitCode() != 7 {
		t.Fatal(res)
	}
	r.Yes = true
	_, res = r.run(t.Context(), b)
	if res.Success || len(b.steps) != 0 {
		t.Fatal("missing snapshot")
	}
	path := filepath.Join(dir, "recovery.db")
	if err := os.WriteFile(path, []byte("snapshot fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PIG_ETCD_SNAPSHOT", path)
	for _, revision := range []int{0, 7} {
		script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n' '{\"revision\":%d}'\n", revision)
		if err := os.WriteFile(filepath.Join(dir, "etcdutl"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		_, res = r.run(t.Context(), b)
		if (revision > 0) != res.Success || revision == 0 && len(b.steps) != 0 {
			t.Fatal(res)
		}
	}
	if len(b.steps) != 1 || b.steps[0].skip != "etcd_leave" {
		t.Fatal("unsafe teardown")
	}
}

func TestRedisModesAndLifecycle(t *testing.T) {
	for _, mode := range []string{"standalone", "sentinel", "cluster"} {
		x := fixture(t, strings.Replace(lab, "redis_cluster: redis-test", "redis_cluster: redis-test, redis_mode: "+mode+", redis_sentinel_monitor: [{name: db, host: 192.0.2.3}]", 1))
		for _, act := range []string{"add-cls", "del-cls", "add-node", "del-node", "add-ins", "del-ins", "set-sentinel", "set-monitor", "set-exporter"} {
			r := Request{Module: "redis", Action: act, Selector: "redis-test", File: x.doc.Name(), Yes: true}
			if strings.HasSuffix(act, "-node") {
				r.Selector = "redis-test-1"
			}
			if strings.HasSuffix(act, "-ins") {
				r.Selector = "redis-test-1-6379"
			}
			b := &scenario{}
			b.observe = func(_ context.Context, n *target, p map[string]any) (evidence, *failure) {
				ev := healthy(n)
				if p["empty"] == true {
					ev.Exists = false
				}
				if mode == "cluster" && p["redis_action"] != nil && p["removed"] != true && len(p["expected_peers"].([]string)) != 6 {
					t.Fatal("incomplete native peers")
				}
				return ev, nil
			}
			_, res := r.run(t.Context(), b)
			blocked := mode == "cluster" && (strings.HasSuffix(act, "-ins") || strings.HasSuffix(act, "-node")) || act == "set-sentinel" && mode != "sentinel"
			if res.Success == blocked || blocked && len(b.steps) > 0 || !blocked && len(b.steps) != 1 {
				t.Fatal(mode, act, res)
			}
		}
	}
	x := fixture(t, "all:\n  children:\n    redis-test:\n      hosts: {192.0.2.1: {redis_node: 1, redis_instances: {6379: {}}}}\n      vars: {redis_cluster: redis-test}\n")
	for _, tc := range []struct{ action, sel string }{{"del-node", "redis-test-1"}, {"del-ins", "192.0.2.1:6379"}, {"set-sentinel", "redis-test-1-6379"}} {
		if _, f := (Request{Module: "redis", Action: tc.action, Selector: tc.sel}).build(x); f == nil {
			t.Fatal("invalid node or port scope", tc)
		}
	}
}

func TestConfirmationBeforeMutation(t *testing.T) {
	x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_users: [{name: alice}]", 1))
	r := request(x, "del-user", "alice")
	r.Yes = false
	for _, offline := range []bool{true, false} {
		r.Offline = offline
		called := 0
		r.Confirm = func(plan string) bool { called++; return false }
		b := &recorder{}
		_, res := r.run(t.Context(), b)
		if res.ExitCode() != 7 || called != 1 || !x.unchanged() || len(b.steps) != 0 {
			t.Fatal("interactive rejection", res)
		}
	}
}
