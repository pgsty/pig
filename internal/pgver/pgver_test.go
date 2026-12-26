package pgver

import (
	"reflect"
	"testing"
)

func withSimulatedBetaPG(t *testing.T, betaMajor int) {
	t.Helper()
	oldBeta := BetaMajor
	BetaMajor = betaMajor
	t.Cleanup(func() {
		BetaMajor = oldBeta
	})
}

func TestDefaultForOS(t *testing.T) {
	for code, want := range map[string]int{"el8": 18, "EL8": 18, "d11": 18, "el7": 15, "el9": 19, "d13": 19, "": 19} {
		if got := DefaultForOS(code); got != want {
			t.Errorf("DefaultForOS(%q) = %d, want %d", code, got, want)
		}
	}
}

func TestPG19ActiveLifecycleAndDefaultVersionContract(t *testing.T) {
	if BetaMajor != 20 {
		t.Fatalf("expected active beta PG major to point to 20, got %d", BetaMajor)
	}
	if DefaultMajor != 19 {
		t.Fatalf("expected PG 19 for new installations, got %d", DefaultMajor)
	}
	if got := LatestMajor(); got != 19 {
		t.Fatalf("expected latest active PG major to be 19, got %d", got)
	}
	if got, want := ActiveMajors, []int{19, 18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stable active versions mismatch: got %v want %v", got, want)
	}
	if !IsBeta(20) || IsBeta(19) || IsBeta(0) {
		t.Fatalf("expected only PG20 to be treated as beta")
	}
	if IsActive(14) || IsInstallable(14) {
		t.Fatalf("expected PG14 to leave the active/installable lifecycle window")
	}
	if !IsLegacy(14) || !IsKnown(14) {
		t.Fatalf("expected PG14 to remain a known legacy major for explicit operations")
	}
}

func TestBetaPGIsInstallableButNotStableDefault(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	if !IsInstallable(BetaMajor) {
		t.Fatalf("expected PG%d to be accepted as an installable beta major", BetaMajor)
	}
	if IsActive(BetaMajor) {
		t.Fatalf("expected PG%d to stay out of the stable active display window", BetaMajor)
	}
	if got := LatestMajor(); got != 19 {
		t.Fatalf("expected latest active PG major to be 19, got %d", got)
	}
	if got, want := InstallableAsc(), []int{15, 16, 17, 18, 19, 20}; !reflect.DeepEqual(got, want) {
		t.Fatalf("installable versions mismatch: got %v want %v", got, want)
	}
}

func TestIsBetaUsesPlaceholderAndStableWindow(t *testing.T) {
	withSimulatedBetaPG(t, 20)
	if !IsBeta(BetaMajor) {
		t.Fatalf("expected PG%d to be treated as the current beta major", BetaMajor)
	}
	if IsBeta(LatestMajor()) {
		t.Fatalf("expected latest stable PG%d not to be treated as beta", LatestMajor())
	}

	oldActive := ActiveMajors
	defer func() { ActiveMajors = oldActive }()
	ActiveMajors = append([]int{BetaMajor}, oldActive...)
	if IsBeta(BetaMajor) {
		t.Fatalf("expected PG%d to stop being beta once it enters the stable window", BetaMajor)
	}
}

func TestSupportsOSAndPlatformVersionHelpers(t *testing.T) {
	if SupportsOS("el8", 19) || SupportsOS("el8", 20) || !SupportsOS("el8", 18) || !SupportsOS("el8", 15) {
		t.Fatalf("el8 OSxPG boundary mismatch")
	}
	if SupportsOS("d11", 19) || !SupportsOS("d11", 18) {
		t.Fatalf("d11 OSxPG boundary mismatch")
	}
	if SupportsOS("el7", 16) || SupportsOS("el7", 19) || !SupportsOS("el7", 15) || !SupportsOS("el7", 14) {
		t.Fatalf("el7 OSxPG boundary mismatch")
	}
	for _, osCode := range []string{"el9", "el10", "d12", "d13", "u22", "u24", "u26", ""} {
		if !SupportsOS(osCode, 19) || !SupportsOS(osCode, 15) {
			t.Fatalf("expected %q to support PG 15..19", osCode)
		}
	}
	if got, want := ActiveForOS("el8"), []int{18, 17, 16, 15}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ActiveForOS(el8) = %v, want %v", got, want)
	}
	if got, want := ActiveAscForOS("el8"), []int{15, 16, 17, 18}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ActiveAscForOS(el8) = %v, want %v", got, want)
	}
	if got, want := InstallableStringForOS("el8"), "15,16,17,18"; got != want {
		t.Fatalf("InstallableStringForOS(el8) = %q, want %q", got, want)
	}
}

func TestParse(t *testing.T) {
	tests := []struct {
		input       string
		expectedMaj int
		expectedMin int
		expectErr   bool
	}{
		{"PostgreSQL 17.1", 17, 1, false},
		{"PostgreSQL 17beta2", 17, 0, false},
		{"PostgreSQL 16rc3", 16, 0, false},
		{"PostgreSQL 14alpha1", 14, 0, false},
		{"PostgreSQL 14alpha1.3", 14, 3, false},
		{"PostgreSQL 15.10 (PolarDB 15.10.2.0 build 35199b32) on x86_64-linux-gnu", 15, 10, false},
		{"PostgreSQL 9.6", 9, 6, false},
		{"PostgreSQL 10.0", 10, 0, false},
		{"PostgreSQL 13", 13, 0, false},
		{"PostgreSQL 17Beta", 17, 0, false},
		{"PostgreSQL nothing", 0, 0, true},
		{"   PostgreSQL 17rc1  ", 17, 0, false},
		{"PostgreSQL 16rc3.1", 16, 1, false},
		{"PostgreSQL 18", 18, 0, false},
		{"PostgreSQL 18.0.1", 18, 0, false},
		{"PostgreSQL 19alpha", 19, 0, false},
		{"PostgreSQL 19(alpha1)", 19, 0, false},
		{"PostgreSQL 12(foo)", 12, 0, false},
		{"PostgreSQL 193", 0, 0, true},
		{"someotherfork 16", 16, 0, false},
		{"PostgreSQL 19alpha2.3-lalala", 19, 3, false},
		{"anyprefix 99.10", 99, 10, false},
		{"anyprefix 0.10", 0, 0, true},
		{"PostgreSQL 123", 0, 0, true},
		{"PostgreSQL 9.6.5", 9, 6, false},
		{"12.7", 12, 7, false},
		{"13", 13, 0, false},
		{"13beta0", 13, 0, false},
		{"14alpha1", 14, 0, false},
		{"15rc2", 15, 0, false},
		{"PostgreSQL 18rc1 (Ubuntu 18~rc1-1.pgdg24.04+1)", 18, 0, false},
		{"18~rc1-1.pgdg24.04+1", 18, 0, false},
	}

	for _, test := range tests {
		major, minor, err := Parse(test.input)
		if (err != nil) != test.expectErr {
			t.Errorf("Parse(%q) unexpected error status: got %v, want error: %v", test.input, err, test.expectErr)
		}
		if major != test.expectedMaj || minor != test.expectedMin {
			t.Errorf("Parse(%q) = major %d, minor %d; want major %d, minor %d", test.input, major, minor, test.expectedMaj, test.expectedMin)
		}
	}
}
