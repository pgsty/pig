package inventory

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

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
