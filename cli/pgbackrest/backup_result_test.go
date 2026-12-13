/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pb backup label parsing.
*/
package pgbackrest

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"pig/internal/output"
)

func TestBackupConfigurationFailure(t *testing.T) {
	cfg := &Config{ConfigPath: filepath.Join(t.TempDir(), "missing.conf")}
	opts := &BackupOptions{Force: true}
	if err := Backup(cfg, opts); !errors.Is(err, ErrConfigNotFound) {
		t.Fatalf("lost native configuration error: %v", err)
	}
	if result := BackupResult(cfg, opts); result.Code != output.CodePbConfigNotFound {
		t.Fatal(result)
	}
}

func TestParseBackupLabelExtractsCompoundDiffAndIncrLabels(t *testing.T) {
	tests := []struct {
		name string
		out  string
		want string
	}{
		{name: "prior label alone", out: "INFO: last backup label = 20261111-120000F"},
		{
			name: "full backup",
			out:  "INFO: new backup label = 20261111-120000F\n",
			want: "20261111-120000F",
		},
		{
			name: "incremental backup with prior label first",
			out:  "INFO: last backup label = 20261111-120000F, version = 2.54\nINFO: new backup label = 20261111-120000F_20261111-130000I\n",
			want: "20261111-120000F_20261111-130000I",
		},
		{
			name: "differential backup with inline prior label",
			out:  "last backup label = 20261111-120000F, new backup label = 20261111-120000F_20261111-123000D",
			want: "20261111-120000F_20261111-123000D",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseBackupLabel(tc.out); got != tc.want {
				t.Fatalf("parseBackupLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMatchBackup(t *testing.T) {
	now := time.Unix(1000, 0)
	old := BackupInfo{Label: "old", Timestamp: TimestampRange{Start: 100, Stop: 200}}
	previous := BackupInfo{Label: "previous", Timestamp: TimestampRange{Start: 995, Stop: 999}}
	one := BackupInfo{Label: "one", Timestamp: TimestampRange{Start: 1000, Stop: 1010}}
	two := one
	two.Label = "two"
	failed := one
	failed.Error = true
	for _, tc := range []struct {
		name, hint, want string
		candidates       []BackupInfo
	}{
		{"exact label", "two", "two", []BackupInfo{one, two}},
		{"different label", "two", "", []BackupInfo{one}},
		{"old record", "", "", []BackupInfo{old}},
		{"ended one second before invocation", "", "", []BackupInfo{previous}},
		{"one in window", "", "one", []BackupInfo{one, old}},
		{"ambiguous window", "", "", []BackupInfo{one, two}},
		{"marked failed", "one", "", []BackupInfo{failed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, err := matchBackup(PgBackRestInfo{Name: "audit", Backup: tc.candidates}, now, now.Add(12*time.Second), tc.hint)
			if tc.want == "" {
				if err == nil || d != nil {
					t.Fatal("unverified backup accepted", d)
				}
			} else if err != nil || d.Label != tc.want || d.Stanza != "audit" {
				t.Fatal(d, err)
			}
		})
	}
}
