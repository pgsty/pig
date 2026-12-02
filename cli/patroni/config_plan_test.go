package patroni

import (
	"slices"
	"strings"
	"testing"

	"pig/internal/config"
)

func TestBuildSetPlanShowsSelectedConfigAndExactNativeCommand(t *testing.T) {
	opts := CommandOptions{ConfigFile: "/tmp/patroni config.yml"}
	pairs, err := ParseSetPairs([]string{"ttl=60", "work_mem=4MB", "empty=", "custom.reset=null"})
	if err != nil {
		t.Fatal(err)
	}
	plan := opts.BuildSetPlan(pairs)
	want := "patronictl -c '/tmp/patroni config.yml' edit-config --set ttl=60 --pg work_mem=4MB --pg empty= --pg custom.reset=null"
	if plan.Command != want {
		t.Fatalf("plan.Command = %q, want %q", plan.Command, want)
	}
	if strings.Contains(plan.Command, "--force") {
		t.Fatalf("plan command unexpectedly contains --force: %s", plan.Command)
	}
}

func TestSetPlanRedactsValuesWithoutChangingExecution(t *testing.T) {
	tokens := []string{
		"ttl=60", "max_connections=200", "primary_conninfo=host=SYNTHETIC_DB password=SYNTHETIC_PASS",
		"primary_conninfo=postgresql://SYNTHETIC_HOST/db", "custom.setting=SYNTHETIC_OPAQUE",
		"custom.pin=8675309", "work_mem=SYNTHETIC_TEXT",
	}
	pairs, err := ParseSetPairs(tokens)
	if err != nil {
		t.Fatal(err)
	}
	native := BuildSetArgs(pairs, true)
	plan := (CommandOptions{ConfigFile: "/tmp/blue.yml"}).BuildSetPlan(pairs)
	for _, format := range []string{config.OUTPUT_TEXT, config.OUTPUT_JSON, config.OUTPUT_JSON_PRETTY, config.OUTPUT_YAML} {
		raw, err := plan.Render(format)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "SYNTHETIC_") || strings.Contains(string(raw), "8675309") {
			t.Errorf("%s plan contains a masked value: %s", format, raw)
		}
	}
	for _, field := range []string{plan.Command, plan.Affects[0].Detail, plan.Preconditions[1].Detail} {
		for _, want := range []string{"ttl=60", "max_connections=200", "primary_conninfo=<redacted>", "custom.pin=<redacted>", "work_mem=<redacted>"} {
			if !strings.Contains(field, want) {
				t.Errorf("%q missing in %q", want, field)
			}
		}
	}
	if len(plan.NextActions) != 2 || plan.NextActions[0].Command != "" ||
		plan.NextActions[1].Command != "pig pt -c /tmp/blue.yml list" || plan.Verifications[0].Detail != plan.NextActions[1].Command {
		t.Fatalf("unexpected follow-ups: %+v, %+v", plan.NextActions, plan.Verifications)
	}
	if got := BuildSetArgs(pairs, true); !slices.Equal(got, native) {
		t.Fatalf("building the plan changed execution argv: %q", got)
	}
}

func TestBuildSetPlanRedactsDCSURLCredentials(t *testing.T) {
	pairs, err := ParseSetPairs([]string{"ttl=60"})
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		dcsURL string
		secret string
		want   string
	}{
		{
			name:   "userinfo_password",
			dcsURL: "http://dcsuser:SYNTHETIC_DCS_TOKEN@127.0.0.1:2379",
			secret: "SYNTHETIC_DCS_TOKEN",
			want:   "http://redacted@127.0.0.1:2379",
		},
		{
			name:   "userinfo_username_token",
			dcsURL: "https://SYNTHETIC_ONLY_USER@127.0.0.1:2379",
			secret: "SYNTHETIC_ONLY_USER",
			want:   "https://redacted@127.0.0.1:2379",
		},
		{
			name:   "query_token",
			dcsURL: "consul://127.0.0.1:8500?token=SYNTHETIC_QUERY_TOKEN",
			secret: "SYNTHETIC_QUERY_TOKEN",
			want:   "consul://127.0.0.1:8500?redacted",
		},
		{
			name:   "multi_endpoint",
			dcsURL: "http://u:SYNTHETIC_MULTI_1@10.0.0.1:2379,http://u:SYNTHETIC_MULTI_2@10.0.0.2:2379",
			secret: "SYNTHETIC_MULTI_",
			want:   "http://redacted@10.0.0.1:2379,http://redacted@10.0.0.2:2379",
		},
		{
			name:   "password_with_at",
			dcsURL: "http://user:p@ssSYNTHETIC@127.0.0.1:2379",
			secret: "SYNTHETIC",
			want:   "http://redacted@127.0.0.1:2379",
		},
		{
			name:   "unparseable_url_fails_closed",
			dcsURL: "http://user:SYNTHETIC@[::1:2379",
			secret: "SYNTHETIC",
			want:   "<redacted>",
		},
		{
			name:   "schemeless_userinfo",
			dcsURL: "user:SYNTHETIC_RAW@127.0.0.1:2379",
			secret: "SYNTHETIC_RAW",
			want:   "<redacted>",
		},
		{
			name:   "schemeless_userinfo_with_query",
			dcsURL: "user:SYNTHETIC_OPAQUE@127.0.0.1:2379?token=SYNTHETIC_Q",
			secret: "SYNTHETIC_",
			want:   "<redacted>",
		},
		{
			name:   "schemeless_userinfo_with_fragment",
			dcsURL: "user:SYNTHETIC_FRAG_PASS@127.0.0.1:2379#SYNTHETIC_F",
			secret: "SYNTHETIC_",
			want:   "<redacted>",
		},
		{
			name:   "query_with_comma_does_not_leak_tail",
			dcsURL: "http://127.0.0.1:2379/etcd?token=a,SYNTHETIC_TAIL",
			secret: "SYNTHETIC_TAIL",
			want:   "http://127.0.0.1:2379/etcd?redacted",
		},
		{
			name:   "password_with_comma_fails_closed",
			dcsURL: "http://user:1234,SYNTHETIC_PASS@127.0.0.1:2379",
			secret: "1234",
			want:   "<redacted>",
		},
		{
			name:   "non_numeric_port_fails_closed",
			dcsURL: "user:SYNTHETIC_PASS",
			secret: "SYNTHETIC_PASS",
			want:   "<redacted>",
		},
		{
			name:   "hierarchical_path_with_at_fails_closed",
			dcsURL: "http://127.0.0.1:2379/user:SYNTHETIC_PATH@host",
			secret: "SYNTHETIC_PATH",
			want:   "<redacted>",
		},
		{
			name:   "numeric_password_prefix_before_unescaped_hash_fails_closed",
			dcsURL: "https://etcduser:2026#SYNTHETIC_HASH@10.0.0.1:2379",
			secret: "etcduser:2026",
			want:   "<redacted>",
		},
		{
			name:   "numeric_password_prefix_before_unescaped_query_fails_closed",
			dcsURL: "https://etcduser:2026?SYNTHETIC_QUERY@10.0.0.1:2379",
			secret: "etcduser:2026",
			want:   "<redacted>",
		},
		{
			name:   "hierarchical_out_of_range_port_fails_closed",
			dcsURL: "http://127.0.0.1:99999",
			secret: "99999",
			want:   "<redacted>",
		},
		{
			name:   "whitespace_only_dcs_fails_closed",
			dcsURL: "   ",
			secret: "",
			want:   "<redacted>",
		},
		{
			name:   "single_scheme_multi_endpoint_preserved",
			dcsURL: "etcd3://10.0.0.1:2379,10.0.0.2:2379",
			secret: "",
			want:   "etcd3://10.0.0.1:2379,10.0.0.2:2379",
		},
		{
			name:   "single_scheme_multi_endpoint_redacts_userinfo_keeps_peers",
			dcsURL: "etcd3://u:SYNTHETIC_PEER@10.0.0.1:2379,10.0.0.2:2379",
			secret: "SYNTHETIC_PEER",
			want:   "etcd3://redacted@10.0.0.1:2379,10.0.0.2:2379",
		},
		{
			name:   "plain_url_preserved",
			dcsURL: "https://127.0.0.1:2379",
			secret: "",
			want:   "https://127.0.0.1:2379",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			opts := CommandOptions{ConfigFile: "/tmp/pt.yml", DCSURL: tc.dcsURL}
			plan := opts.BuildSetPlan(pairs)
			if !strings.Contains(plan.Command, tc.want) {
				t.Fatalf("plan.Command = %q, want substring %q", plan.Command, tc.want)
			}
			for _, format := range []string{config.OUTPUT_TEXT, config.OUTPUT_JSON, config.OUTPUT_YAML} {
				raw, err := plan.Render(format)
				if err != nil {
					t.Fatalf("Render(%s): %v", format, err)
				}
				if tc.secret != "" && strings.Contains(string(raw), tc.secret) {
					t.Fatalf("Render(%s) leaked secret %q:\n%s", format, tc.secret, raw)
				}
			}
			if tc.secret != "" || tc.want == "<redacted>" {
				if len(plan.NextActions) == 0 || plan.NextActions[0].Command != "" {
					t.Fatalf("redacted DCS URL should omit copyable execute command, got %#v", plan.NextActions)
				}
			}
		})
	}
}

func TestBuildSetPlanPreservesSafeTargetsInNextActionsAndVerifications(t *testing.T) {
	pairs, err := ParseSetPairs([]string{"ttl=60", "shared_buffers=4GB"})
	if err != nil {
		t.Fatal(err)
	}
	opts := CommandOptions{
		ConfigFile: "/etc/patroni/other.yml",
		DCSURL:     "etcd3://10.0.0.1:2379,10.0.0.2:2379",
		Insecure:   true,
		DBSU:       "pgadmin",
	}
	plan := opts.BuildSetPlan(pairs)
	wantApply := "pig pt -c /etc/patroni/other.yml --dbsu pgadmin --dcs-url etcd3://10.0.0.1:2379,10.0.0.2:2379 --insecure set --yes ttl=60 shared_buffers=4GB"
	wantList := "pig pt -c /etc/patroni/other.yml --dbsu pgadmin --dcs-url etcd3://10.0.0.1:2379,10.0.0.2:2379 --insecure list"
	wantRestart := "pig pt -c /etc/patroni/other.yml --dbsu pgadmin --dcs-url etcd3://10.0.0.1:2379,10.0.0.2:2379 --insecure restart CLUSTER --pending"
	if len(plan.NextActions) < 2 {
		t.Fatalf("expected apply and list next actions, got %#v", plan.NextActions)
	}
	if plan.NextActions[0].Command != wantApply {
		t.Fatalf("NextActions[0].Command = %q, want %q", plan.NextActions[0].Command, wantApply)
	}
	if plan.NextActions[1].Command != wantList || !strings.Contains(plan.NextActions[1].Reason, wantRestart) {
		t.Fatalf("NextActions[1] = %#v, want command %q and restart %q", plan.NextActions[1], wantList, wantRestart)
	}
	if len(plan.Verifications) != 1 || plan.Verifications[0].Detail != wantList {
		t.Fatalf("Verifications = %#v, want detail %q", plan.Verifications, wantList)
	}

	secretOpts := opts
	secretOpts.DCSURL = "https://u:SYNTHETIC_SECRET@10.0.0.1:2379"
	secretPlan := secretOpts.BuildSetPlan(pairs)
	if len(secretPlan.NextActions) < 2 || secretPlan.NextActions[0].Command != "" || secretPlan.NextActions[1].Command != "" {
		t.Fatalf("secret plan must omit copyable commands to avoid targeting wrong cluster: %#v", secretPlan.NextActions)
	}
	if strings.Contains(secretPlan.Verifications[0].Detail, "SYNTHETIC_SECRET") || secretPlan.Verifications[0].Detail == "pig pt list" {
		t.Fatalf("unexpected verification detail for secret plan: %#v", secretPlan.Verifications)
	}
}
