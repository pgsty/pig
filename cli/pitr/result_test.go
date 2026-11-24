package pitr

import (
	"testing"
	"time"
)

func TestPITRResultData(t *testing.T) {
	start := time.Date(2026, 1, 31, 1, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Second)

	t.Run("managed restore populates fields", func(t *testing.T) {
		state := &SystemState{DataDir: "/var/lib/pgsql/18/data", ManagedDataDir: "/var/lib/pgsql/18/data"}
		opts := &Options{Time: "2026-01-31 01:00:00", Set: "20240101-010101F", TargetAction: "promote", DataDir: "/var/lib/pgsql/18/data"}

		data := newPITRResultData(state, opts, true, true, start, end, nil)
		if data.Target == "" || data.TargetType != "time" || data.TargetValue == "" ||
			data.DataDir == "" || data.EffectiveDataDir != "/var/lib/pgsql/18/data" ||
			data.ManagedDataDir != "/var/lib/pgsql/18/data" || data.RequestedDataDir != "/var/lib/pgsql/18/data" ||
			data.SideRestore || data.BackupSet != "20240101-010101F" || data.TargetAction != "promote" ||
			!data.PatroniStopped || !data.PostgresRestarted || data.DurationSeconds <= 0 {
			t.Fatalf("unexpected managed result data: %+v", data)
		}
	})

	t.Run("post-restore state preserved", func(t *testing.T) {
		inRecovery := false
		post := &PostRestoreState{
			Queried: true, SQLQueried: true, Running: true,
			InRecovery: &inRecovery, CurrentLSN: "0/50001A0", TimelineID: "4",
		}
		data := newPITRResultData(&SystemState{DataDir: "/pg/data"}, &Options{Default: true, Exclusive: true}, true, true, start, end, post)
		if data.BackupSet != "latest" || !data.Exclusive || data.PostRestore == nil ||
			data.PostRestore.InRecovery == nil || *data.PostRestore.InRecovery ||
			data.PostRestore.CurrentLSN != "0/50001A0" || data.PostRestore.TimelineID != "4" {
			t.Fatalf("unexpected post-restore result data: %+v", data)
		}
	})

	t.Run("nil state nil opts and negative duration", func(t *testing.T) {
		nilState := newPITRResultData(nil, &Options{Default: true}, false, false, start, end, nil)
		if nilState.DataDir != "" || nilState.BackupSet != "latest" {
			t.Fatalf("nil state: %+v", nilState)
		}

		nilOpts := newPITRResultData(&SystemState{DataDir: "/pg/data"}, nil, false, false, start, end, nil)
		if nilOpts.Target != "unknown" || nilOpts.BackupSet != "latest" || nilOpts.TargetAction != "" || nilOpts.Exclusive {
			t.Fatalf("nil opts: %+v", nilOpts)
		}

		negDur := newPITRResultData(&SystemState{DataDir: "/pg/data"}, &Options{Default: true}, false, false, end, start, nil)
		if negDur.DurationSeconds != 0 {
			t.Fatalf("negative duration should clamp to 0, got %f", negDur.DurationSeconds)
		}
	})
}
