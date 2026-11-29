/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pt list structured output result and DTO.
*/
package patroni

import (
	"errors"
	"pig/internal/output"
	"strings"
	"testing"
)

func TestParsePatroniListJSON_Normal(t *testing.T) {
	input := `[
  {
    "Member": "pg-test-1",
    "Host": "10.0.0.1",
    "Role": "Leader",
    "State": "running",
    "TL": 1,
    "Lag in MB": null
  },
  {
    "Member": "pg-test-2",
    "Host": "10.0.0.2",
    "Role": "Replica",
    "State": "running",
    "TL": 1,
    "Lag in MB": 0
  }
]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data == nil {
		t.Fatal("expected non-nil data")
	}
	if len(data.Members) != 2 {
		t.Fatalf("expected 2 members, got %d", len(data.Members))
	}

	// Check leader
	m0 := data.Members[0]
	if m0.Member != "pg-test-1" {
		t.Errorf("expected member pg-test-1, got %s", m0.Member)
	}
	if m0.Host != "10.0.0.1" {
		t.Errorf("expected host 10.0.0.1, got %s", m0.Host)
	}
	if m0.Role != "leader" {
		t.Errorf("expected role 'leader', got '%s'", m0.Role)
	}
	if m0.State != "running" {
		t.Errorf("expected state 'running', got '%s'", m0.State)
	}
	if m0.TL != 1 {
		t.Errorf("expected TL 1, got %d", m0.TL)
	}
	if m0.Lag != nil {
		t.Errorf("expected nil lag for leader, got %v", *m0.Lag)
	}

	// Check replica
	m1 := data.Members[1]
	if m1.Member != "pg-test-2" {
		t.Errorf("expected member pg-test-2, got %s", m1.Member)
	}
	if m1.Role != "replica" {
		t.Errorf("expected role 'replica', got '%s'", m1.Role)
	}
	if m1.Lag == nil {
		t.Error("expected non-nil lag for replica")
	} else if *m1.Lag != 0 {
		t.Errorf("expected lag 0, got %d", *m1.Lag)
	}
}

func TestParsePatroniListJSON_Patroni414Fields(t *testing.T) {
	input := `[
  {
    "Cluster": "pg-test",
    "Group": 0,
    "Member": "pg-test-1",
    "Host": "10.0.0.1",
    "Role": "Leader",
    "State": "running",
    "TL": "",
    "Receive LSN": "",
    "Receive Lag": "",
    "Replay LSN": "",
    "Replay Lag": ""
  },
  {
    "Cluster": "pg-test",
    "Group": 1,
    "Member": "pg-test-2",
    "Host": "10.0.0.2",
    "Role": "Replica",
    "State": "streaming",
    "TL": "7",
    "Receive LSN": "0/300",
    "Receive Lag": 1,
    "Replay LSN": "0/200",
    "Replay Lag": 2,
    "Pending restart": "*",
    "Pending restart reason": "shared_buffers: 128MB->4GB",
    "Scheduled restart": "2026-07-21T02:00:00+08:00",
    "Tags": {"nofailover": true}
  }
]`

	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("parsePatroniListJSON() error = %v", err)
	}
	if len(data.Members) != 2 || data.Members[0].TL != 0 {
		t.Fatalf("empty timeline should remain parseable: %+v", data)
	}
	member := data.Members[1]
	if member.Group == nil || *member.Group != 1 || member.TL != 7 {
		t.Fatalf("group/timeline not preserved: %+v", member)
	}
	if member.ReceiveLSN != "0/300" || member.ReceiveLag == nil || *member.ReceiveLag != 1 ||
		member.ReplayLSN != "0/200" || member.ReplayLag == nil || *member.ReplayLag != 2 {
		t.Fatalf("receive/replay state not preserved: %+v", member)
	}
	if member.Lag == nil || *member.Lag != 2 {
		t.Fatalf("compatibility lag = %v, want replay lag 2", member.Lag)
	}
	if !member.PendingRestart || member.ScheduledRestart == "" || member.Tags == nil {
		t.Fatalf("extended fields not preserved: %+v", member)
	}
}

func TestParsePatroniListJSON_LooseLagValues(t *testing.T) {
	tests := []struct {
		name    string
		lag     string
		wantLag int
		wantNil bool
	}{
		{name: "numeric", lag: "7", wantLag: 7},
		{name: "unknown", lag: `"unknown"`, wantNil: true},
		{name: "asterisk", lag: `"*"`, wantNil: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := `[{"Cluster":"pg-test","Member":"pg-test-2","Host":"10.0.0.2","Role":"Replica","State":"running","TL":7,"Lag in MB":` + tt.lag + `}]`
			data, err := parsePatroniListJSON(input)
			if err != nil {
				t.Fatalf("parsePatroniListJSON() error = %v", err)
			}
			if data.Cluster != "pg-test" || len(data.Members) != 1 {
				t.Fatalf("parsed data = %+v, want pg-test with one member", data)
			}
			member := data.Members[0]
			if member.Member != "pg-test-2" || member.Host != "10.0.0.2" || member.Role != "replica" || member.State != "running" || member.TL != 7 {
				t.Errorf("member metadata lost while parsing lag: %+v", member)
			}
			if tt.wantNil {
				if member.Lag != nil {
					t.Errorf("lag = %d, want nil", *member.Lag)
				}
			} else if member.Lag == nil || *member.Lag != tt.wantLag {
				t.Errorf("lag = %v, want %d", member.Lag, tt.wantLag)
			}
		})
	}
}

func TestParsePatroniListJSON_Empty(t *testing.T) {
	input := `[]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data == nil {
		t.Fatal("expected non-nil data")
	}
	if len(data.Members) != 0 {
		t.Errorf("expected 0 members, got %d", len(data.Members))
	}
}

func TestParsePatroniListJSON_InvalidJSON(t *testing.T) {
	input := `not valid json`
	data, err := parsePatroniListJSON(input)
	if err == nil {
		t.Fatal("expected error for invalid JSON")
	}
	if data != nil {
		t.Error("expected nil data for invalid JSON")
	}
}

func TestParsePatroniListJSON_SingleMember(t *testing.T) {
	input := `[
  {
    "Member": "pg-meta-1",
    "Host": "10.10.10.10",
    "Role": "Leader",
    "State": "running",
    "TL": 5,
    "Lag in MB": null
  }
]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(data.Members) != 1 {
		t.Fatalf("expected 1 member, got %d", len(data.Members))
	}
	if data.Members[0].TL != 5 {
		t.Errorf("expected TL 5, got %d", data.Members[0].TL)
	}
}

func TestParsePatroniListJSON_PendingRestartFields(t *testing.T) {
	input := `[
  {
    "Member": "pg-test-1",
    "Host": "10.0.0.1",
    "Role": "Leader",
    "State": "running",
    "TL": 1,
    "Lag in MB": null,
    "Pending restart": true,
    "Pending restart reason": "shared_buffers: 128MB->4GB"
  }
]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(data.Members) != 1 {
		t.Fatalf("expected 1 member, got %d", len(data.Members))
	}
	member := data.Members[0]
	if !member.PendingRestart {
		t.Fatalf("expected pending restart to be true: %+v", member)
	}
	if member.PendingRestartReason != "shared_buffers: 128MB->4GB" {
		t.Fatalf("pending_restart_reason = %q", member.PendingRestartReason)
	}
}

func TestParsePatroniListJSON_PendingRestartAsterisk(t *testing.T) {
	input := `[{"Member":"pg-test-1","Host":"10.0.0.1","Role":"Leader","State":"running","TL":1,"Lag in MB":null,"Pending restart":"*"}]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !data.Members[0].PendingRestart {
		t.Fatalf("expected asterisk pending restart to parse as true: %+v", data.Members[0])
	}
}

func TestParsePatroniListJSON_StandbyLeader(t *testing.T) {
	input := `[
  {
    "Member": "pg-standby-1",
    "Host": "10.0.0.3",
    "Role": "Standby Leader",
    "State": "running",
    "TL": 2,
    "Lag in MB": 5
  }
]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data.Members[0].Role != "standby_leader" {
		t.Errorf("expected role 'standby_leader', got '%s'", data.Members[0].Role)
	}
	if data.Members[0].Lag == nil {
		t.Error("expected non-nil lag")
	} else if *data.Members[0].Lag != 5 {
		t.Errorf("expected lag 5, got %d", *data.Members[0].Lag)
	}
}

func TestPtListResultData_Text(t *testing.T) {
	var nilData *PtListResultData
	if nilData.Text() != "" {
		t.Fatalf("nil receiver should return empty string, got %q", nilData.Text())
	}

	lag := 0
	text := (&PtListResultData{
		Cluster: "pg-test",
		Members: []PtMemberSummary{
			{Member: "pg-test-1", Host: "10.0.0.1", Role: "leader", State: "running", TL: 1, Lag: nil},
			{Member: "pg-test-2", Host: "10.0.0.2", Role: "replica", State: "running", TL: 1, Lag: &lag},
		},
	}).Text()
	for _, want := range []string{"Cluster: pg-test", "Members: 2", "pg-test-1", "null", "0 MB"} {
		if !strings.Contains(text, want) {
			t.Errorf("PtListResultData.Text() missing %q:\n%s", want, text)
		}
	}

	empty := (&PtListResultData{Members: []PtMemberSummary{}}).Text()
	if !strings.Contains(empty, "Members: 0") || strings.Contains(empty, "Cluster:") {
		t.Errorf("empty PtListResultData.Text() unexpected:\n%s", empty)
	}
}

func TestParsePatroniListJSON_LargeLag(t *testing.T) {
	input := `[
  {
    "Member": "pg-test-3",
    "Host": "10.0.0.3",
    "Role": "Replica",
    "State": "running",
    "TL": 1,
    "Lag in MB": 1024
  }
]`
	data, err := parsePatroniListJSON(input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if data.Members[0].Lag == nil {
		t.Fatal("expected non-nil lag")
	}
	if *data.Members[0].Lag != 1024 {
		t.Errorf("expected lag 1024, got %d", *data.Members[0].Lag)
	}
}

func TestParsePatroniListJSON_RoleLowerCase(t *testing.T) {
	// Patronictl outputs PascalCase roles, our DTO should lowercase them
	tests := []struct {
		input    string
		expected string
	}{
		{`"Leader"`, "leader"},
		{`"Replica"`, "replica"},
		{`"Standby Leader"`, "standby_leader"},
		{`"Sync Standby"`, "sync_standby"},
	}

	for _, tc := range tests {
		input := `[{"Member":"a","Host":"h","Role":` + tc.input + `,"State":"running","TL":1,"Lag in MB":null}]`
		data, err := parsePatroniListJSON(input)
		if err != nil {
			t.Fatalf("unexpected error for role %s: %v", tc.input, err)
		}
		if data.Members[0].Role != tc.expected {
			t.Errorf("for input role %s: expected '%s', got '%s'", tc.input, tc.expected, data.Members[0].Role)
		}
	}
}

func TestListResultUsesOptionalCluster(t *testing.T) {
	patroniTestDepsMu.Lock()
	oldLookPath := patroniLookPath
	oldDBSUCommandStdout := patroniDBSUCommandStdout
	t.Cleanup(func() {
		patroniLookPath = oldLookPath
		patroniDBSUCommandStdout = oldDBSUCommandStdout
		patroniTestDepsMu.Unlock()
	})

	var captured []string
	patroniLookPath = func(file string) (string, error) {
		return "/usr/bin/patronictl", nil
	}
	patroniDBSUCommandStdout = func(dbsu string, args []string) (string, error) {
		captured = append([]string(nil), args...)
		return `[{"Member":"pg-meta-1","Host":"10.0.0.1","Role":"Leader","State":"running","TL":1,"Lag in MB":null}]`, nil
	}

	group := 2
	result := (CommandOptions{}).ListResult("postgres", &group, "pg-meta")
	if !result.Success {
		t.Fatalf("ListResult should succeed with stubbed deps, got code=%d detail=%q", result.Code, result.Detail)
	}
	if !argsHasInOrder(captured, "/usr/bin/patronictl", "-c", DefaultConfigPath, "list", "pg-meta", "--group", "2", "-f", "json") {
		t.Fatalf("captured args = %v, want list pg-meta --group 2 -f json", captured)
	}
	if argsHas(captured, "-t") {
		t.Fatalf("structured list should not include -t, captured=%v", captured)
	}
	data, ok := result.Data.(*PtListResultData)
	if !ok {
		t.Fatalf("data type = %T, want *PtListResultData", result.Data)
	}
	if data.Cluster != "pg-meta" {
		t.Fatalf("data.Cluster = %q, want pg-meta", data.Cluster)
	}
}

func TestListAndStatusResultRedactDCSCredentialsInErrorDetail(t *testing.T) {
	patroniTestDepsMu.Lock()
	oldLookPath := patroniLookPath
	oldDBSUCommandStdout := patroniDBSUCommandStdout
	t.Cleanup(func() {
		patroniLookPath = oldLookPath
		patroniDBSUCommandStdout = oldDBSUCommandStdout
		patroniTestDepsMu.Unlock()
	})

	patroniLookPath = func(file string) (string, error) { return "/usr/bin/patronictl", nil }
	patroniDBSUCommandStdout = func(dbsu string, args []string) (string, error) {
		return "GET /v2/keys?token=SYNTHETIC_REL_QUERY via user:SYNTHETIC_BARE@127.0.0.1:2379 failed", errors.New("exit status 1")
	}

	opts := CommandOptions{ConfigFile: "/tmp/pt.yml", DCSURL: "http://dcsuser:SYNTHETIC_ERR_TOKEN@127.0.0.1:2379"}
	for name, res := range map[string]*output.Result{
		"list":   opts.ListResult("postgres", nil),
		"status": opts.StatusResult("postgres"),
	} {
		if res.Success {
			t.Fatalf("%s expected failure", name)
		}
		if strings.Contains(res.Detail, "SYNTHETIC_") {
			t.Fatalf("%s leaked credentials in Detail: %q", name, res.Detail)
		}
		if !strings.Contains(res.Detail, "http://redacted@127.0.0.1:2379") || !strings.Contains(res.Detail, "withheld") {
			t.Fatalf("%s Detail = %q, want safe redacted diagnostic", name, res.Detail)
		}
	}
}

func TestParseClusterNameFromConfig(t *testing.T) {
	tests := []struct {
		name        string
		content     string
		wantCluster string
		wantErr     error
	}{
		{
			name: "top-level scope with inline comment",
			content: `scope: pg-test # cluster scope
bootstrap: {}
`,
			wantCluster: "pg-test",
		},
		{
			name: "quoted scope with inline comment",
			content: `scope: "pg-test" # cluster scope
name: pg-test-1
`,
			wantCluster: "pg-test",
		},
		{
			name: "quoted hash is preserved",
			content: `scope: "pg-test#shard1"
name: pg-test-1
`,
			wantCluster: "pg-test#shard1",
		},
		{
			name: "unquoted hash without comment spacing is preserved",
			content: `scope: pg-test#shard1
name: pg-test-1
`,
			wantCluster: "pg-test#shard1",
		},
		{
			name: "malformed yaml is rejected",
			content: `bootstrap: [broken
  scope: nested
`,
			wantErr: errClusterScopeInvalid,
		},
		{
			name: "valid yaml with nested scope reports top-level missing",
			content: `bootstrap:
  dcs:
    scope: nested
`,
			wantErr: errClusterScopeMissing,
		},
		{
			name: "explicit empty scope",
			content: `scope: ""
name: pg-test-1
`,
			wantErr: errClusterScopeEmpty,
		},
		{
			name: "valid yaml rejects flag-like scope",
			content: `scope: --force
name: pg-test-1
`,
			wantErr: errClusterScopeInvalid,
		},
		{
			name: "block scalar scope is rejected",
			content: `scope: |
  pg-test
`,
			wantErr: errClusterScopeInvalid,
		},
		{
			name: "yaml anchor scope is accepted",
			content: `scope: &anchor pg-test
`,
			wantCluster: "pg-test",
		},
		{
			name: "internal whitespace is preserved",
			content: `scope: pg test
`,
			wantCluster: "pg test",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cluster, err := parseClusterNameFromConfig(DefaultConfigPath, tt.content)
			if tt.wantErr != nil {
				if err == nil || !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if cluster != "" {
					t.Fatalf("cluster = %q, want empty on error", cluster)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if cluster != tt.wantCluster {
				t.Fatalf("cluster = %q, want %q", cluster, tt.wantCluster)
			}
		})
	}
}

func TestIsConfigNotFound(t *testing.T) {
	tests := []struct {
		name   string
		errMsg string
		output string
		want   bool
	}{
		{
			name:   "no such file output",
			errMsg: "command failed: exit status 1",
			output: "Could not open config file /etc/patroni/patroni.yml: No such file or directory",
			want:   true,
		},
		{
			name:   "generic config not found",
			errMsg: "config not found",
			output: "",
			want:   true,
		},
		{
			name:   "patronictl 4.1 explicit config unavailable",
			errMsg: "exit status 1",
			output: "Provided config file /missing.yml not existing or no read rights. Check the -c/--config-file parameter",
			want:   true,
		},
		{
			name:   "permission denied",
			errMsg: "permission denied",
			output: "",
			want:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := isConfigNotFound(testErr(tt.errMsg), tt.output)
			if got != tt.want {
				t.Fatalf("isConfigNotFound(%q,%q)=%v, want %v", tt.errMsg, tt.output, got, tt.want)
			}
		})
	}
}

type testErr string

func (e testErr) Error() string { return string(e) }
