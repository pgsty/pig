package pigstyparam

import "testing"

func TestCatalog(t *testing.T) {
	ids := map[int]string{}
	counts := map[string]int{}
	for key, p := range catalog {
		if key == "" || p.ID <= 0 || p.Module == "" || p.Section == "" || p.Type == "" {
			t.Errorf("incomplete metadata for %q", key)
		}
		if old := ids[p.ID]; old != "" {
			t.Errorf("%s and %s have the same parameter ID", old, key)
		}
		ids[p.ID] = key
		counts[p.Module]++
	}
	if len(catalog) != 406 || len(counts) != 12 || counts["pgsql"] != 128 {
		t.Fatalf("unexpected parameter counts: %v", counts)
	}
	for key, want := range map[string]Parameter{
		"patroni_port":      {863, "pgsql", "PG_BOOTSTRAP", "port"},
		"pgbackrest_method": {913, "pgsql", "PG_BACKUP", "enum"},
		"pgbouncer_enabled": {920, "pgsql", "PG_ACCESS", "bool"},
		"pg_unknown":        {},
	} {
		if got := Lookup(key); got != want {
			t.Errorf("%s: got %+v, want %+v", key, got, want)
		}
	}
}
