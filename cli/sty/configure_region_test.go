package sty

import (
	"os"
	"path/filepath"
	"testing"

	"pig/inventory"
)

func TestConfigureNativeRegionPrecedence(t *testing.T) {
	for _, test := range []struct {
		name, mode, initial, requested, detected, want string
	}{
		{"explicit default overrides china", "build/oss", "china", "default", "china", "default"},
		{"detected default overrides china", "build/oss", "china", "", "default", "default"},
		{"explicit europe overrides china", "build/oss", "china", "europe", "china", "europe"},
		{"explicit china overrides default", "slim", "default", "china", "default", "china"},
		{"detected china overrides default", "slim", "default", "", "china", "china"},
		{"explicit region wins over detection", "slim", "default", "default", "china", "default"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Cleanup(savePreflightHooks())
			t.Setenv("PATH", t.TempDir())
			detections := 0
			regionDetectFn = func() string {
				detections++
				return test.detected
			}
			home := t.TempDir()
			source := "all:\n  children: {}\n  vars:\n    admin_ip: 10.10.10.10\n    region: " + test.initial + "\n"
			writeConfigureTemplate(t, home, test.mode, source)
			localeAvailable := true
			result := ConfigureNative(ConfigureOptions{
				PigstyHome: home, Mode: test.mode, Region: test.requested,
				Skip: true, NonInteractive: true, DisablePreflight: true,
				CPUCount: 8, LocaleAvailable: &localeAvailable,
			})
			if !result.Success {
				t.Fatalf("ConfigureNative failed: %+v", result)
			}
			data, ok := result.Data.(*ConfigureData)
			if !ok || data.Region != test.want {
				t.Fatalf("reported region = %+v, want %q", result.Data, test.want)
			}
			generated, err := os.ReadFile(data.OutputPath)
			if err != nil {
				t.Fatal(err)
			}
			document, err := inventory.Parse(data.OutputPath, generated)
			if err != nil {
				t.Fatal(err)
			}
			region, ok := document.Lookup(inventory.AllVars("region"))
			if !ok || region.Scalar == nil || region.Scalar.Value != data.Region {
				t.Fatalf("generated region = %+v, reported region = %q", region, data.Region)
			}
			unchanged, err := os.ReadFile(filepath.Join(home, "conf", test.mode+".yml"))
			if err != nil || string(unchanged) != source {
				t.Fatalf("source template changed: %v", err)
			}
			wantDetections := 0
			if test.requested == "" {
				wantDetections = 1
			}
			if detections != wantDetections {
				t.Fatalf("region detection calls = %d, want %d", detections, wantDetections)
			}
		})
	}
}
