package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"testing"
)

type recorder struct {
	calls     []string
	steps     []*step
	failAt    int
	takeover  bool
	onPrepare func()
}

func (b *recorder) prepare(_ context.Context, _ *operation, s *step) *failure {
	b.calls = append(b.calls, "prepare")
	if b.onPrepare != nil {
		b.onPrepare()
	}
	return nil
}
func (b *recorder) preflight(_ context.Context, _ *operation, _ *step) (bool, *failure) {
	b.calls = append(b.calls, "probe")
	return b.takeover, nil
}
func (b *recorder) apply(_ context.Context, _ *operation, s *step) *failure {
	b.calls = append(b.calls, "execute")
	b.steps = append(b.steps, s)
	if len(b.steps) == b.failAt {
		return failed("play failed")
	}
	return nil
}
func (b *recorder) verify(_ context.Context, _ *operation, _ *step) *failure {
	b.calls = append(b.calls, "verify")
	if len(b.steps) == -b.failAt {
		return failed("verification failed")
	}
	return nil
}
func request(x *index, action, name string) Request {
	return Request{Module: "pgsql", Action: action, Selector: "pg-test", Name: name, File: x.doc.Name(), Yes: true}
}
func TestBusinessLifecycle(t *testing.T) {
	for _, kind := range []string{"user", "db"} {
		x := fixture(t, lab)
		r := request(x, "add-"+kind, "alice")
		r.Fields = map[string]any{"pgbouncer": true, "connlimit": 0}
		if kind == "db" {
			r.Fields["extensions"] = []string{"vector", "postgis"}
			r.Fields["owner"] = "alice"
		} else {
			r.Fields["roles"] = []string{"dbrole_readwrite"}
		}
		b := &recorder{}
		for _, act := range []string{"add", "set", "set", "del", "del"} {
			r.Action = act + "-" + kind
			before, _ := os.ReadFile(r.File)
			_, result := r.run(t.Context(), b)
			if !result.Success {
				t.Fatalf("%s %s", r.Action, result.Text())
			}
			after, _ := os.ReadFile(r.File)
			if act == "set" && !bytes.Equal(before, after) || act == "del" && bytes.Contains(before, []byte("absent")) && !bytes.Equal(before, after) {
				t.Fatal("unexpected write")
			}
			if act == "add" && (bytes.Contains(after, []byte("password")) || !bytes.Contains(after, []byte("connlimit: 0"))) {
				t.Fatal("incorrect fields")
			}
			if s := b.steps[len(b.steps)-1]; len(s.vars) != 1 || len(s.direct) != 3 || s.play != "pgsql-"+kind+".yml" {
				t.Fatal(s)
			}
			r.Fields = nil
		}
		for _, act := range []string{"add", "set"} {
			r.Action = act + "-" + kind
			_, res := r.run(t.Context(), b)
			if res.Success {
				t.Fatal(act)
			}
		}
	}
}
func TestBusinessOffline(t *testing.T) {
	for _, body := range []string{"pg_users: []", "pg_users: [ { name: bob } ] # end", "pg_users:\n          - name: bob # keep", ""} {
		for _, nl := range []string{"\n", "\r\n"} {
			x := fixture(t, strings.ReplaceAll(strings.Replace(lab, "pg_users: []", body, 1), "\n", nl))
			r := request(x, "add-user", "alice")
			r.Offline = true
			b := &recorder{}
			for _, act := range []string{"add-user", "del-user", "del-user", "add-db", "del-db"} {
				r.Action = act
				_, res := r.run(t.Context(), b)
				if !res.Success || res.Data.(*receipt).Runtime != "not_run" || len(b.calls) > 0 {
					t.Fatalf("%q %s %s", body, act, res.Text())
				}
			}
			data, _ := os.ReadFile(r.File)
			if strings.Contains(body, "# keep") && !bytes.Contains(data, []byte("# keep")) || nl == "\r\n" && bytes.Contains(bytes.ReplaceAll(data, []byte(nl), nil), []byte("\n")) {
				t.Fatal("lost formatting")
			}
			st, _ := os.Stat(r.File)
			if st.Mode().Perm() != 0600 {
				t.Fatal(st.Mode())
			}
		}
	}
}
func TestBusinessProtection(t *testing.T) {
	for _, bad := range []string{"[]", "[{name: alice, state: absent}]", "[{name: alice, state: recreate}]", "[{name: alice, roles: [{name: reader, state: revoke}]}]", "[{name: alice}, {name: alice}]", "[{name: alice, baseline: sql}]"} {
		x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_users: "+bad, 1))
		r := request(x, "set-user", "alice")
		b := &recorder{}
		_, res := r.run(t.Context(), b)
		if res.Success || len(b.calls) > 0 || !x.unchanged() {
			t.Fatal(bad, res)
		}
	}
	for _, body := range []string{strings.Replace(strings.Replace(lab, "pg_users: []", "", 1), "all:", "all:\n  vars: {pg_users: []}", 1), strings.Replace(lab, "pg_seq: 1", "pg_users: [], pg_seq: 1", 1), strings.Replace(lab, "pg_users: []", "pg_users: &shared []", 1), strings.Replace(lab, "pg_users: []", "pg_users: []\n        pg_admin_username: alice", 1)} {
		x := fixture(t, body)
		r := request(x, "add-user", "alice")
		r.Offline = true
		_, res := r.run(t.Context(), &recorder{})
		if res.Success || !x.unchanged() {
			t.Fatal(res)
		}
	}
}
func TestRecovery(t *testing.T) {
	for _, trigger := range []int{1, -1} {
		x := fixture(t, lab)
		r := request(x, "add-user", "alice")
		r.Home = t.TempDir()
		r.Password = Password{Source: "argument", Value: "redact-canary"}
		b := &recorder{failAt: trigger}
		_, res := r.run(t.Context(), b)
		if res.Success || res.Data.(*receipt).Inventory.State != "written" || len(res.NextActions) != 1 || !strings.Contains(res.NextActions[0].Command, "set-user alice -l pg-test -i") || !strings.Contains(res.NextActions[0].Command, "-H") {
			t.Fatal(res)
		}
		raw, _ := json.Marshal(res)
		if bytes.Contains(raw, []byte("redact-canary")) || bytes.Contains(raw, []byte("SCRAM-SHA-256$")) {
			t.Fatal("leak")
		}
		r.Action = "del-user"
		r.Password = Password{}
		_, res = r.run(t.Context(), &recorder{failAt: trigger})
		if res.Success || !strings.Contains(res.NextActions[0].Command, "del-user") || strings.Contains(res.NextActions[0].Command, "-y") {
			t.Fatal(res)
		}
	}
}
func TestTakeoverAndRace(t *testing.T) {
	x := fixture(t, lab)
	r := request(x, "add-user", "alice")
	r.Yes = false
	b := &recorder{takeover: true}
	_, res := r.run(t.Context(), b)
	if res.ExitCode() != 7 || len(b.steps) != 0 || !x.unchanged() {
		t.Fatal(res)
	}
	r.Confirm = func(string) bool { return true }
	_, res = r.run(t.Context(), b)
	if !res.Success {
		t.Fatal(res)
	}
	x = fixture(t, lab)
	r = request(x, "add-user", "alice")
	r.Offline = true
	var wg sync.WaitGroup
	results := make(chan bool, 6)
	for range 6 {
		wg.Go(func() { _, res := r.run(t.Context(), &recorder{}); results <- res.Success })
	}
	wg.Wait()
	close(results)
	n := 0
	for ok := range results {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatal(n)
	}
}

func TestDeclarationBoundaries(t *testing.T) {
	for _, tc := range []struct{ key, declaration, action, name string }{
		{"pg_users", "[]", "del-user", "missing"},
		{"pg_databases", "[]", "set-db", "missing"},
		{"pg_databases", "[]", "del-db", "missing"},
		{"pg_users", "[{name: postgres}]", "del-user", "postgres"},
		{"pg_databases", "[{name: template1}]", "del-db", "template1"},
		{"pg_users", "[{name: alice}, {name: alice}]", "add-user", "alice"},
		{"pg_users", "[{name: alice, state: absent}]", "set-user", "alice"},
		{"pg_databases", "[{name: app, extensions: [{name: vector, state: absent}]}]", "set-db", "app"},
		{"pg_databases", "[{name: app, schemas: [{name: svc, state: absent}]}]", "set-db", "app"},
		{"pg_databases", "[{name: app, baseline: bootstrap.sql}]", "set-db", "app"},
	} {
		x := fixture(t, strings.Replace(lab, tc.key+": []", tc.key+": "+tc.declaration, 1))
		b := &recorder{}
		_, res := request(x, tc.action, tc.name).run(t.Context(), b)
		if res.Success || len(b.calls) != 0 || !x.unchanged() {
			t.Fatal(tc)
		}
	}
	for _, plain := range []bool{false, true} {
		x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_mode: citus\n        pg_users: []", 1))
		r := request(x, "add-user", "alice")
		r.Password = Password{Source: "argument", Value: "never-print", Plaintext: plain}
		b := &recorder{}
		_, res := r.run(t.Context(), b)
		if res.Success || len(b.calls) != 0 || !x.unchanged() || strings.Contains(res.Message, "never-print") {
			t.Fatal("credential propagation")
		}
	}
}

func TestOfflinePlans(t *testing.T) {
	x := fixture(t, lab)
	for _, kind := range []string{"user", "db"} {
		for _, verb := range []string{"add", "del"} {
			r := request(x, verb+"-"+kind, "alice")
			r.Offline, r.Plan, r.Yes = true, true, false
			b := &recorder{}
			before, _ := os.ReadFile(r.File)
			plan, res := r.run(t.Context(), b)
			after, _ := os.ReadFile(r.File)
			if res != nil || plan == nil || len(plan.Actions) != 1 || plan.Boundary != "inventory-only" || len(b.calls) > 0 || !bytes.Equal(before, after) {
				t.Fatal(kind, verb, res)
			}
			r.Plan, r.Yes = false, true
			_, res = r.run(t.Context(), b)
			if !res.Success || len(b.calls) > 0 {
				t.Fatal(kind, verb, res)
			}
		}
	}
}

func TestCanceledDeclaration(t *testing.T) {
	for _, offline := range []bool{true, false} {
		x := fixture(t, strings.Replace(lab, "pg_users: []", "pg_users: [{name: alice}]", 1))
		r := request(x, "del-user", "alice")
		ctx, cancel := context.WithCancel(t.Context())
		r.Offline, r.Yes = offline, false
		r.Confirm = func(string) bool {
			cancel()
			return true
		}
		b := &recorder{}
		_, result := r.run(ctx, b)
		cancel()
		if result.Success || !x.unchanged() || len(b.steps) != 0 || result.Data.(*receipt).Inventory.State != "unchanged" {
			t.Errorf("offline=%t success=%t unchanged=%t applied=%d", offline, result.Success, x.unchanged(), len(b.steps))
		}
	}
}

func TestCanceledInventorySave(t *testing.T) {
	x := fixture(t, lab)
	candidate := fixture(t, lab+"# changed\n")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if x.save(ctx, candidate.doc) == nil || !x.unchanged() {
		t.Fatal("a canceled save replaced the inventory")
	}
}
