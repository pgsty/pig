package patroni

import (
	"pig/internal/config"
	"strings"
	"testing"
)

func TestBuildSetPlanShowsSelectedConfigAndExactNativeCommand(t *testing.T) {
	opts := CommandOptions{ConfigFile: "/tmp/patroni config.yml"}
	pairs, err := ParseSetPairs([]string{"ttl=60", "work_mem=a=b", "empty="})
	if err != nil {
		t.Fatal(err)
	}
	plan := opts.BuildSetPlan(pairs)
	for _, want := range []string{
		"patronictl -c '/tmp/patroni config.yml' edit-config --set ttl=60 --pg work_mem=a=b --pg empty=",
		"caller-supplied configuration values",
	} {
		if !strings.Contains(plan.Text(), want) {
			t.Fatalf("plan does not contain %q:\n%s", want, plan.Text())
		}
	}
	if strings.Contains(plan.Command, "--force") {
		t.Fatalf("plan command unexpectedly contains --force: %s", plan.Command)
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
		})
	}
}
