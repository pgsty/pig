package build

import (
	"pig/internal/config"
	"pig/internal/pgver"
	"strconv"
	"testing"
)

func TestParsePGVersions(t *testing.T) {
	oldBeta := pgver.BetaMajor
	oldOSType, oldOSCode := config.OSType, config.OSCode
	pgver.BetaMajor = 20
	config.OSType, config.OSCode = config.DistroEL, "el9"
	t.Cleanup(func() {
		pgver.BetaMajor = oldBeta
		config.OSType, config.OSCode = oldOSType, oldOSCode
	})

	tests := []struct {
		name      string
		input     string
		expected  []int
		expectErr bool
	}{
		// Valid inputs
		{"Single version", "16", []int{16}, false},
		{"Multiple versions", "15,18,19", []int{15, 18, 19}, false},
		{"With spaces", "15, 18, 19", []int{15, 18, 19}, false},
		{"Duplicates removed", "16,16,15", []int{16, 15}, false},
		{"PG beta", strconv.Itoa(pgver.BetaMajor), []int{pgver.BetaMajor}, false},
		{"Empty string", "", nil, false},

		// Invalid inputs
		{"Invalid number", "abc", nil, true},
		{"Comma only", ",", nil, true},
		{"Spaces and commas", " , ", nil, true},
		{"Mixed valid and invalid", "15,abc,16", nil, true},
		{"Version too low", "9", nil, true},
		{"Retired PG14 not supported for build", "14", nil, true},
		{"Version not supported", "13", nil, true},
		{"Version too high", "25", nil, true},
		{"Negative version", "-1", nil, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parsePgVersions(tt.input)

			if tt.expectErr {
				if err == nil {
					t.Errorf("parsePgVersions(%q) expected error, got nil", tt.input)
				}
			} else {
				if err != nil {
					t.Errorf("parsePgVersions(%q) unexpected error: %v", tt.input, err)
				}
				if !intSlicesEqual(result, tt.expected) {
					t.Errorf("parsePgVersions(%q) = %v, want %v", tt.input, result, tt.expected)
				}
			}
		})
	}

	// OS-specific upper bounds
	config.OSType, config.OSCode = config.DistroEL, "el8"
	if got, err := parsePgVersions("15,18"); err != nil || !intSlicesEqual(got, []int{15, 18}) {
		t.Fatalf("el8 parsePgVersions(15,18) = (%v, %v), want [15 18], nil", got, err)
	}
	if _, err := parsePgVersions("19"); err == nil {
		t.Fatalf("el8 parsePgVersions(19) expected error, got nil")
	}
	if _, err := parsePgVersions("20"); err == nil {
		t.Fatalf("el8 parsePgVersions(20) expected error, got nil")
	}
	config.OSType, config.OSCode = config.DistroEL, "el7"
	if got, err := parsePgVersions("15"); err != nil || !intSlicesEqual(got, []int{15}) {
		t.Fatalf("el7 parsePgVersions(15) = (%v, %v), want [15], nil", got, err)
	}
	if _, err := parsePgVersions("16"); err == nil {
		t.Fatalf("el7 parsePgVersions(16) expected error, got nil")
	}
}

// Helper function to compare int slices
func intSlicesEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
