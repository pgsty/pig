package ops

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const lab = `all:
  children:
    pg-test:
      hosts:
        10.10.10.11: {pg_seq: 1, pg_role: primary}
        10.10.10.12: {pg_seq: 2, pg_role: replica}
        10.10.10.13: {pg_seq: 3, pg_role: replica}
      vars:
        pg_cluster: pg-test
        pg_users: []
        pg_databases: []
    pg-meta:
      hosts: {10.10.10.10: {pg_seq: 1, pg_role: primary}}
      vars: {pg_cluster: pg-meta}
    infra:
      hosts: {10.10.10.10: {infra_seq: 1}, 10.10.10.11: {infra_seq: 2}}
    etcd:
      hosts: {10.10.10.13: {etcd_seq: 1}, 10.10.10.14: {etcd_seq: 2}, 10.10.10.15: {etcd_seq: 3}}
    redis-test:
      hosts:
        10.10.10.12: {redis_node: 1, redis_instances: {6379: {}, 6380: {}, 6381: {}}}
        10.10.10.13: {redis_node: 2, redis_instances: {6379: {}, 6380: {}, 6381: {}}}
      vars: {redis_cluster: redis-test}
`

func fixture(t *testing.T, body string) *index {
	t.Helper()
	file := filepath.Join(t.TempDir(), "lab.yml")
	if err := os.WriteFile(file, []byte(body), 0640); err != nil {
		t.Fatal(err)
	}
	x, f := readIndex(file)
	if f != nil {
		t.Fatal(f)
	}
	return x
}

func TestScopeIncludesTopLevelGroups(t *testing.T) {
	x := fixture(t, `all:
  vars: {pg_port: 5433}
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
pg-edge:
  vars: {pg_cluster: pg-edge}
  hosts: {192.0.2.1: {pg_seq: 1, pg_role: primary}, 192.0.2.2: {pg_seq: 2, pg_role: replica}}
`)
	ts, failure := x.selectTargets("pgsql", "cls=pg-edge", true, false)
	if failure != nil || len(ts) != 2 || len(x.objects["node"]) != 2 || len(x.groups["all"]) != 2 {
		t.Fatalf("scope: %v, %v", ts, failure)
	}
	for _, target := range ts {
		if target.Conflict || target.machine.number("pg_port", 0) != 5433 ||
			target.machine.groups["pg-edge"].Path.String() != "/pg-edge" {
			t.Fatalf("wrong source or inherited settings for %s", target.Host)
		}
	}
}

func TestScope(t *testing.T) {
	x := fixture(t, lab)
	for _, tc := range []struct {
		mod, sel string
		n        int
	}{{"pgsql", "pg-test-*", 3}, {"pgsql", "pg-test-[23]", 2}, {"pgsql", "ins=~^pg-test-[23]$", 2}, {"pgsql", "10.10.10.1?", 4}, {"pgsql", "pg-test-1,pg-test-2,!pg-test-2", 1}, {"pgsql", "missing", 0}, {"redis", "redis-test-1", 3}, {"redis", "redis-test-1,!redis-test-1-6379", 2}, {"redis", "redis-test,&port=6380", 2}, {"node", "redis.ins=redis-test-1-*", 1}, {"redis", "10.10.10.13:6380", 1}} {
		ts, f := x.selectTargets(tc.mod, tc.sel, false, true)
		if f != nil || len(ts) != tc.n {
			t.Fatalf("%s %d %v", tc.sel, len(ts), f)
		}
		if tc.mod == "node" && len(ts[0].Explain) != 3 {
			t.Fatal(ts[0])
		}
		if tc.sel == "redis-test-1" {
			for _, as := range []string{"node", "cls"} {
				if got := ts.display(as); len(got) != 1 || got[0].Count != 3 {
					t.Fatal(got)
				}
			}
		}
	}
	for _, bad := range []string{"pg-test,!pg-tset-1", "!pg-test", "pg-test,&pg-meta", "unknown=x", "~[", "node=~[", "pg-test,,pg-meta", "port=6379", "@file", "10.10.10.11:5432", "pg-test[1:2]"} {
		if _, f := x.selectTargets("pgsql", bad, true, false); f == nil {
			t.Fatal(bad)
		}
	}
}
func TestTopology(t *testing.T) {
	o := fixture(t, strings.ReplaceAll(strings.ReplaceAll(strings.Replace(lab, "10.10.10.13: {pg_seq: 3, pg_role: replica}", "10.10.10.15: {pg_seq: 3, pg_role: replica}\n        10.10.10.16: {pg_seq: 4, pg_role: replica}\n        10.10.10.17: {pg_seq: 5, pg_role: offline}", 1), ".11: {pg_seq:", ".13: {pg_seq:"), ".12: {pg_seq:", ".14: {pg_seq:"))
	for sel, n := range map[string]int{"pg-test,!pg-test-1": 4, "pg-test,&role=replica": 3} {
		ts, f := o.selectTargets("pgsql", sel, false, false)
		if f != nil || len(ts) != n {
			t.Fatal(sel, f)
		}
	}
	for _, x := range []*index{fixture(t, lab), o} {
		ts, _ := x.selectTargets("pgsql", "pg-test-1", false, false)
		if (ts[0].Host == "10.10.10.13") != (x == o) {
			t.Fatal(ts)
		}
	}
	c := "all:\n  children:\n    pg-citus:\n      hosts:\n"
	for i := 0; i < 12; i++ {
		c += fmt.Sprintf("        10.10.10.%d: {pg_cluster: pg-citus%d, pg_seq: %d, pg_role: %s}\n", 21+i, 1+i/2, 1+i%2, []string{"primary", "replica"}[i%2])
	}
	for sel, n := range map[string]int{"group=pg-citus": 12, "cls=pg-citus1": 2, "ins=pg-citus1-1": 1} {
		ts, f := fixture(t, c).selectTargets("pgsql", sel, false, false)
		if f != nil || len(ts) != n || ts[0].Host != "10.10.10.21" {
			t.Fatal(sel, f)
		}
	}
}
func TestAmbiguity(t *testing.T) {
	x := fixture(t, strings.Replace(lab, "    pg-test:", "    pg-test:\n      hosts: {10.10.10.10: {}}\n    dedicated:", 1))
	if _, f := x.selectTargets("pgsql", "pg-test", false, false); f == nil {
		t.Fatal("ambiguous")
	}
	for s, n := range map[string]int{"group=pg-test": 1, "cls=pg-test": 3} {
		ts, f := x.selectTargets("pgsql", s, false, false)
		if f != nil || len(ts) != n {
			t.Fatal(s, f)
		}
	}
	for _, derive := range []bool{false, true} {
		x := fixture(t, strings.Replace(lab, "pg_seq: 1", fmt.Sprintf("nodename: explicit, node_id_from_pg: %t, pg_seq: 1", derive), 1))
		ts, _ := x.selectTargets("node", "explicit", false, false)
		if (len(ts) == 0) != derive {
			t.Fatal(ts)
		}
		if x.machines["10.10.10.14"].objects["node"][0].Node != "" {
			t.Fatal("guessed hostname")
		}
	}
}
func TestObservation(t *testing.T) {
	x := fixture(t, lab)
	for _, mod := range []string{"pgsql", "node", "infra", "etcd", "redis"} {
		r := Request{Module: mod, Action: "status", Timeout: time.Second}
		ts := x.objects[mod]
		if mod == "pgsql" {
			ts = x.cluster(mod, "pg-test")
		}
		result := r.query(t.Context(), ts, func(ctx context.Context, tgt *target) (Observation, *failure) {
			i := slices.Index(ts, tgt)
			if i == len(ts)-1 {
				return Observation{}, failed("timeout")
			}
			if mod != "pgsql" && i == 0 {
				return Observation{Status: "disabled"}, nil
			}
			role := "replica"
			if i == 1 {
				role = "primary"
			}
			return Observation{Status: "healthy", Role: role}, nil
		})
		items := result.Data.(queryData).Items
		if result.Success || len(items) != len(ts) || items[len(ts)-1].Observation.Status != "unknown" {
			t.Fatal(result)
		}
		if mod == "pgsql" && (items[0].Observation.Status != "drift" || items[1].Observation.Status != "drift") {
			t.Fatal(items)
		}
	}
}
