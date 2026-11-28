/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pig patroni status structured result.
*/
package patroni

import (
	"strings"
	"testing"
)

func TestExtractLeaderAndTimeline(t *testing.T) {
	tests := []struct {
		name       string
		members    []PtMemberSummary
		wantLeader string
		wantTL     int
	}{
		{
			name:       "normal leader",
			members:    []PtMemberSummary{{Member: "pg-test-1", Role: "leader", TL: 5}, {Member: "pg-test-2", Role: "replica", TL: 5}},
			wantLeader: "pg-test-1",
			wantTL:     5,
		},
		{
			name:       "no leader",
			members:    []PtMemberSummary{{Member: "pg-test-1", Role: "replica", TL: 3}},
			wantLeader: "",
			wantTL:     0,
		},
		{
			name:       "empty",
			members:    nil,
			wantLeader: "",
			wantTL:     0,
		},
		{
			name:       "multiple leaders picks first",
			members:    []PtMemberSummary{{Member: "pg-test-1", Role: "leader", TL: 5}, {Member: "pg-test-2", Role: "leader", TL: 6}},
			wantLeader: "pg-test-1",
			wantTL:     5,
		},
		{
			name:       "standby leader",
			members:    []PtMemberSummary{{Member: "pg-standby-1", Role: "standby_leader", TL: 7}, {Member: "pg-standby-2", Role: "replica", TL: 7}},
			wantLeader: "pg-standby-1",
			wantTL:     7,
		},
		{
			name:       "high timeline",
			members:    []PtMemberSummary{{Member: "pg-prod-1", Role: "leader", TL: 42}},
			wantLeader: "pg-prod-1",
			wantTL:     42,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			leader, tl := extractLeaderAndTimeline(tt.members)
			if leader != tt.wantLeader || tl != tt.wantTL {
				t.Errorf("extractLeaderAndTimeline() = (%q, %d), want (%q, %d)", leader, tl, tt.wantLeader, tt.wantTL)
			}
		})
	}
}

func TestStatusResultClusterPrecedence(t *testing.T) {
	tests := []struct {
		name          string
		configContent string
		listCluster   string
		wantCluster   string
	}{
		{"config cluster wins", "scope: config-cluster\n", "runtime-cluster", "config-cluster"},
		{"list cluster fallback", "restapi:\n  listen: 127.0.0.1:8008\n", "runtime-cluster", "runtime-cluster"},
	}

	binDir := t.TempDir()
	writeTestCommand(t, binDir, "systemctl", "exit 0\n")

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			patroniTestDepsMu.Lock()
			oldLookPath, oldReadFile, oldDBSU := patroniLookPath, patroniReadFile, patroniDBSUCommandStdout
			t.Cleanup(func() {
				patroniLookPath, patroniReadFile, patroniDBSUCommandStdout = oldLookPath, oldReadFile, oldDBSU
				patroniTestDepsMu.Unlock()
			})

			t.Setenv("PATH", binDir)
			patroniLookPath = func(string) (string, error) { return "/usr/bin/patronictl", nil }
			patroniReadFile = func(string) ([]byte, error) { return []byte(tt.configContent), nil }
			patroniDBSUCommandStdout = func(string, []string) (string, error) {
				return `[{"Cluster":"` + tt.listCluster + `","Member":"pg-test-1","Host":"10.0.0.1","Role":"Leader","State":"running","TL":7,"Lag in MB":null}]`, nil
			}

			result := (CommandOptions{}).StatusResult("postgres")
			if !result.Success {
				t.Fatalf("StatusResult() = code %d, detail %q", result.Code, result.Detail)
			}
			data, ok := result.Data.(*PtStatusResultData)
			if !ok || data.Cluster != tt.wantCluster {
				t.Fatalf("StatusResult().Data = %+v, want cluster %q", result.Data, tt.wantCluster)
			}
		})
	}
}

func TestPtStatusResultData_Text(t *testing.T) {
	var nilData *PtStatusResultData
	if nilData.Text() != "" {
		t.Fatalf("nil receiver should return empty string, got %q", nilData.Text())
	}

	lag := 0
	full := (&PtStatusResultData{
		Cluster: "pg-test", Leader: "pg-test-1", Timeline: 3, MemberCount: 2, ServiceRunning: true,
		Members: []PtMemberSummary{
			{Member: "pg-test-1", Host: "10.0.0.1", Role: "leader", State: "running", TL: 3, Lag: nil},
			{Member: "pg-test-2", Host: "10.0.0.2", Role: "replica", State: "running", TL: 3, Lag: &lag},
		},
	}).Text()
	for _, want := range []string{"Cluster: pg-test", "Leader: pg-test-1", "Timeline: 3", "Service Running: true", "Members: 2", "pg-test-1", "null", "0 MB"} {
		if !strings.Contains(full, want) {
			t.Errorf("full Text() missing %q:\n%s", want, full)
		}
	}

	empty := (&PtStatusResultData{MemberCount: 0, ServiceRunning: false, Members: []PtMemberSummary{}}).Text()
	if !strings.Contains(empty, "Members: 0") || !strings.Contains(empty, "Service Running: false") ||
		strings.Contains(empty, "Cluster:") || strings.Contains(empty, "Leader:") || strings.Contains(empty, "Timeline:") {
		t.Errorf("empty Text() unexpected:\n%s", empty)
	}

	partial := (&PtStatusResultData{Cluster: "pg-partial", ServiceRunning: false}).Text()
	if !strings.Contains(partial, "Cluster: pg-partial") || !strings.Contains(partial, "Service Running: false") {
		t.Errorf("partial Text() unexpected:\n%s", partial)
	}
}
