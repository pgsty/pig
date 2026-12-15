package inventory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestNodeInstances(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  hosts: {192.0.2.1: {infra_seq: 0}, 192.0.2.4: {}}
  children:
    data:
      vars: {pg_cluster: pg-main, pg_seq: 7, pg_role: replica}
      children:
        rack:
          hosts:
            192.0.2.1: {pg_role: primary}
            192.0.2.2: {pg_cluster: pg-other, pg_seq: 1}
            192.0.2.3: {pg_seq: null}
    storage:
      vars: {minio_cluster: s3, etcd_cluster: dcs}
      hosts:
        192.0.2.1: {etcd_seq: 4, minio_seq: 2}
        192.0.2.2: {minio_seq: 3}
    misc:
      hosts:
        192.0.2.2: {minio_cluster: s3, minio_seq: 3}
        192.0.2.3: {infra_seq: 1}
        invalid: {infra_seq: 4}
    conflict:
      hosts: {192.0.2.3: {infra_seq: 2}}
`))
	if err != nil {
		t.Fatal(err)
	}
	got := doc.Instances("")
	if len(got["node"]) != 4 || got["node"][3].Host != "192.0.2.4" {
		t.Fatal(got["node"])
	}
	for module, want := range map[string][]string{
		"pgsql": {"pg-main-7", "pg-other-1", ""},
		"infra": {"infra-0", "infra-1", "infra-2"},
		"etcd":  {"dcs-4", ""},
		"minio": {"s3-2", "s3-3", "s3-3"},
	} {
		var names []string
		for _, member := range got[module] {
			names = append(names, member.Name)
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: %v, want %v", module, names, want)
		}
	}
	if got["pgsql"][0].PGRole != "primary" || got["pgsql"][1].PGRole != "replica" {
		t.Fatal(got["pgsql"])
	}
}

func TestNodeInstancesRequireLiteralIdentities(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  children:
    pg-main:
      vars: {pg_cluster: pg-main}
      hosts:
        192.0.2.1: {pg_cluster: !vault opaque, pg_seq: 1, infra_seq: -1}
        192.0.2.2: {pg_cluster: "{{ variable }}", pg_seq: 2, etcd_seq: !vault 3}
        192.0.2.3: {pg_cluster: "invalid\x1b[0m", pg_seq: 3}
        192.0.2.4: {pg_seq: "x", minio_cluster: "s3://user:password@host", minio_seq: 1}
    other:
      hosts:
        192.0.2.1: {pg_seq: 2}
        192.0.2.2: {pg_cluster: pg-other}
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, members := range doc.Instances("") {
		for _, m := range members {
			if m.Name != "" {
				t.Errorf("%s has an unexpected instance label", m.Host)
			}
		}
	}
}

func TestNodeInstancesNamedMapsAndRedisPorts(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  vars:
    juice_instances:
      logs: {path: /logs, port: 9567, meta: 'postgres://SECRET'}
      data: {path: /data, port: 9568, data: !vault SECRET}
  children:
    cache:
      vars: {redis_cluster: cache}
      hosts:
        192.0.2.1:
          redis_node: 2
          port: 9876
          redis_instances:
            6379: {state: create, token: SECRET}
            6380: {replica_of: '192.0.2.1 6379'}
            0: {}
            invalid: {}
        192.0.2.2: {redis_node: 3, redis_instances: {}, juice_instances: {}}
    platform:
      hosts:
        192.0.2.1: {mysql_cluster: my_db.test, mysql_seq: 3, mongo_cluster: doc, mongo_seq: 5}
        192.0.2.2: {apps: {admin: {conf: {token: SECRET}}}, kafka_cluster: kf.invalid, kafka_seq: 1}
`))
	if err != nil {
		t.Fatal(err)
	}
	all := doc.Instances("")
	if all["mysql"][0].Name != "my_db.test-3" || all["mongo"][0].Name != "doc-5" ||
		all["kafka"][0].Name != "" || all["app"][0].Name != "admin" ||
		all["redis"][0].Name != "cache-2" || all["redis"][1].Name != "cache-3" {
		t.Fatal(all)
	}
	ports := doc.Instances("redis")["redis"]
	if len(ports) != 3 || ports[0].Name != "cache-2-6379" || ports[1].Name != "cache-2-6380" || ports[2].Name != "" ||
		strings.Join(ports[0].Settings, " ") != "redis_node=2 port=6379 state=create token=<hidden>" ||
		strings.Join(ports[1].Settings, " ") != "redis_node=2 port=6380 replica_of=192.0.2.1:6379" {
		t.Fatal(ports)
	}
	volumes := doc.Instances("juice")["juice"]
	if len(volumes) != 2 || volumes[0].Group != "all" || volumes[0].Name != "logs" || volumes[1].Name != "data" ||
		strings.Join(volumes[0].Settings, " ") != "path=/logs port=9567 meta=<hidden>" ||
		strings.Join(volumes[1].Settings, " ") != "path=/data port=9568 data=<hidden>" {
		t.Fatal(volumes)
	}
}

func TestDeclaredTopology(t *testing.T) {
	const raw = `all:
  hosts: {192.0.2.2: {}}
  vars:
    admin_ip: 192.0.2.1
    arbitrary: PRIVATE_SENTINEL
    # sample DBUser.Meta and 10.10.10.12
  children:
    infra: {hosts: {192.0.2.1: {infra_seq: 1}}}
    parent:
      vars: {pg_role: replica}
      children:
        pg-test:
          vars: {pg_cluster: PRIVATE_SENTINEL}
          hosts:
            192.0.2.1: {pg_role: primary, pg_seq: 1}
            192.0.2.2: {pg_seq: 2}
`
	doc, err := Parse("inventory.yml", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	top := doc.Topology()
	if top.Draft() || !slices.Equal(top.Hosts, []string{"192.0.2.1", "192.0.2.2"}) ||
		len(top.Groups) != 3 || top.Groups[0].Name != "all" || top.Groups[1].Modules[0] != "infra" ||
		top.Groups[2].Modules[0] != "pgsql" || top.Groups[2].Members[0].PGRole != "primary" || top.Groups[2].Members[1].PGRole != "replica" {
		t.Fatalf("wrong declaration summary: %+v", top)
	}
	b, err := json.Marshal(top)
	if err != nil || strings.Contains(string(b), "PRIVATE_SENTINEL") {
		t.Fatal("inventory value exposed")
	}
	for _, tc := range []struct {
		from, to string
		review   Review
	}{
		{"192.0.2.1", "10.10.10.10", Review{ExampleHosts: 1, ExampleAdmin: true}},
		{"192.0.2.2", "10.10.10.72", Review{ExampleHosts: 1}},
		{"192.0.2.2", "10.10.10.50", Review{}},
		{"192.0.2.1", "10.10.10.100", Review{}},
		{"arbitrary: PRIVATE_SENTINEL", "pg_admin_password: DBUser.DBA", Review{ExampleCredentials: true}},
		{"arbitrary: PRIVATE_SENTINEL", "grafana_view_password: CHANGE_ME_GRAFANA_VIEW", Review{ExampleCredentials: true}},
		{"arbitrary: PRIVATE_SENTINEL", "nested: [{value: 'prefix: DBUser.Meta'}]", Review{ExampleCredentials: true}},
		{"192.0.2.1", "PRIVATE_SENTINEL", Review{UnresolvedHosts: 2}},
	} {
		d, err := Parse("test", []byte(strings.ReplaceAll(raw, tc.from, tc.to)))
		if err != nil || d.Topology().Review != tc.review {
			t.Errorf("%s: got %+v, %v", tc.to, d.Topology(), err)
		}
	}
}

func TestDeclaredTopologyModuleKeys(t *testing.T) {
	doc, err := Parse("test", []byte(`all:
  children:
    platform:
      vars: {kafka_cluster: PRIVATE_SENTINEL, apps: {PRIVATE_SENTINEL: {}}}
      hosts: {192.0.2.1: {mysql_seq: 1}, 192.0.2.2: {mongo_seq: 1}}
`))
	if err != nil {
		t.Fatal(err)
	}
	top := doc.Topology()
	if len(top.Groups) != 1 || !slices.Equal(top.Groups[0].Modules, []string{"mysql", "kafka", "mongo", "app"}) {
		t.Fatalf("missing module declarations: %+v", top.Groups)
	}
	if b, err := json.Marshal(top); err != nil || strings.Contains(string(b), "PRIVATE_SENTINEL") {
		t.Fatal("module values included in topology")
	}
}

func TestTopLevelGroupsBelongToAllWithoutMovingDeclarations(t *testing.T) {
	const source = `all:
  vars: {admin_ip: 192.0.2.14, pg_version: 18}
  children:
    infra: {hosts: {192.0.2.14: {infra_seq: 1}}}
edge:
  children:
    pg-back:
      vars: {pg_cluster: pg-back}
      hosts: {192.0.2.88: {pg_seq: 1, pg_role: primary}}
also:
  hosts: {192.0.2.88: {}}
`
	doc, err := Parse("groups", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		top := doc.Topology()
		if !slices.Equal(top.Hosts, []string{"192.0.2.14", "192.0.2.88"}) || len(top.Groups) != 3 || len(doc.inventory.All.Children) != 1 {
			t.Fatalf("topology = %+v", top)
		}
		if got := doc.Instances("pgsql")["pgsql"]; len(got) != 1 || got[0].Host != "192.0.2.88" {
			t.Fatalf("pgsql = %+v", got)
		}
	}
	if _, err := ParseSelector(doc, "edge.children.pg-back"); err != nil {
		t.Fatal(err)
	}
	bad, err := Parse("groups", []byte(strings.Replace(source, "primary", "replica", 1)))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(bad.ValidateComplete(), func(d Diagnostic) bool { return d.Code == "PIG_PG_PRIMARY_COUNT" }) {
		t.Fatal("missed cluster with no primary in sibling group")
	}
}
