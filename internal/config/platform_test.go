package config

import (
	"path/filepath"
	"testing"
)

func TestNormalizeOutputFormatAndStructured(t *testing.T) {
	for _, tc := range []struct {
		in         string
		want       string
		valid      bool
		structured bool
	}{
		{"text", OUTPUT_TEXT, true, false},
		{"  JSON ", OUTPUT_JSON, true, true},
		{"yaml", OUTPUT_YAML, true, true},
		{"json-pretty", OUTPUT_JSON_PRETTY, true, true},
		{"xml", "xml", false, false},
		{"", "", false, false},
	} {
		got, ok := NormalizeOutputFormat(tc.in)
		if got != tc.want || ok != tc.valid {
			t.Errorf("NormalizeOutputFormat(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.valid)
		}
		if IsStructuredFormat(got) != tc.structured {
			t.Errorf("IsStructuredFormat(%q) = %v, want %v", got, IsStructuredFormat(got), tc.structured)
		}
	}
}

func TestNormalizeArchAndRPMArch(t *testing.T) {
	for _, tc := range []struct {
		in      string
		want    string
		wantRPM string
		ok      bool
	}{
		{"amd64", "amd64", "x86_64", true},
		{"x86_64", "amd64", "x86_64", true},
		{"X64", "amd64", "x86_64", true},
		{"arm64", "arm64", "aarch64", true},
		{"aarch64", "arm64", "aarch64", true},
		{"arm64v8", "arm64", "aarch64", true},
		{"armv8", "arm64", "aarch64", true},
		{"riscv64", "", "riscv64", false},
	} {
		got, ok := NormalizeArch(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("NormalizeArch(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
		rpm, rpmOK := RPMArch(tc.in)
		if rpm != tc.wantRPM || rpmOK != tc.ok {
			t.Errorf("RPMArch(%q) = (%q, %v), want (%q, %v)", tc.in, rpm, rpmOK, tc.wantRPM, tc.ok)
		}
	}
}

func TestPackageManagerCmd(t *testing.T) {
	oldType, oldVer, oldMajor := OSType, OSVersion, OSMajor
	t.Cleanup(func() {
		OSType, OSVersion, OSMajor = oldType, oldVer, oldMajor
	})
	for _, tc := range []struct {
		osType, osVersion string
		osMajor           int
		want              string
	}{
		{DistroEL, "7", 0, "yum"},
		{DistroEL, "", 7, "yum"},
		{DistroEL, "8", 8, "dnf"},
		{DistroEL, "9", 9, "dnf"},
		{DistroEL, "10", 10, "dnf"},
		{DistroDEB, "12", 12, "apt-get"},
		{DistroDEB, "22.04", 22, "apt-get"},
		{DistroMAC, "", 0, ""},
		{"unknown", "", 0, ""},
	} {
		OSType, OSVersion, OSMajor = tc.osType, tc.osVersion, tc.osMajor
		if got := PackageManagerCmd(); got != tc.want {
			t.Errorf("PackageManagerCmd(%s, %s, %d) = %q, want %q", tc.osType, tc.osVersion, tc.osMajor, got, tc.want)
		}
	}
}

func TestExpandHomePath(t *testing.T) {
	oldHome := HomeDir
	HomeDir = "/tmp/fakehome"
	t.Cleanup(func() { HomeDir = oldHome })

	if got := ExpandHomePath("~"); got != "/tmp/fakehome" {
		t.Fatalf("ExpandHomePath(~) = %q", got)
	}
	if got := ExpandHomePath("~/pigsty"); got != filepath.Join("/tmp/fakehome", "pigsty") {
		t.Fatalf("ExpandHomePath(~/pigsty) = %q", got)
	}
	if got := ExpandHomePath("/opt/pigsty"); got != "/opt/pigsty" {
		t.Fatalf("ExpandHomePath(/opt/pigsty) = %q", got)
	}
}
