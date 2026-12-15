package ancs

import "testing"

// TestFromAnnotations_Complete tests parsing a complete set of annotations
func TestFromAnnotations_Complete(t *testing.T) {
	annotations := map[string]string{
		"name":       "pig ext add",
		"type":       "action",
		"volatility": "stable",
		"parallel":   "safe",
		"idempotent": "true",
		"risk":       "low",
		"confirm":    "none",
		"os_user":    "root",
		"cost":       "5000",
	}

	s := FromAnnotations(annotations)

	if s.Name != "pig ext add" {
		t.Errorf("Name = %q, want %q", s.Name, "pig ext add")
	}
	if s.Type != TYPE_ACTION {
		t.Errorf("Type = %q, want %q", s.Type, TYPE_ACTION)
	}
	if s.Volatility != VOLATILITY_STABLE {
		t.Errorf("Volatility = %q, want %q", s.Volatility, VOLATILITY_STABLE)
	}
	if s.Parallel != PARALLEL_SAFE {
		t.Errorf("Parallel = %q, want %q", s.Parallel, PARALLEL_SAFE)
	}
	if s.Idempotent != true {
		t.Errorf("Idempotent = %v, want %v", s.Idempotent, true)
	}
	if s.Risk != RISK_LOW {
		t.Errorf("Risk = %q, want %q", s.Risk, RISK_LOW)
	}
	if s.Confirm != CONFIRM_NONE {
		t.Errorf("Confirm = %q, want %q", s.Confirm, CONFIRM_NONE)
	}
	if s.OSUser != OS_USER_ROOT {
		t.Errorf("OSUser = %q, want %q", s.OSUser, OS_USER_ROOT)
	}
	if s.Cost != 5000 {
		t.Errorf("Cost = %d, want %d", s.Cost, 5000)
	}
}

func TestFromAnnotations_Defaults(t *testing.T) {
	want := Schema{
		Type: "query", Volatility: "stable", Parallel: "safe",
		Risk: "safe", Confirm: "none", OSUser: "current",
	}
	for name, ann := range map[string]map[string]string{
		"nil":   nil,
		"empty": {},
		"invalid": {
			"type": "unknown", "volatility": "unknown", "parallel": "unknown",
			"idempotent": "invalid", "risk": "unknown", "confirm": "unknown",
			"os_user": "unknown", "cost": "abc",
		},
	} {
		if got := FromAnnotations(ann); got == nil || *got != want {
			t.Errorf("%s: got %+v, want %+v", name, got, want)
		}
	}
}

// TestFromAnnotations_AllEnumValues tests all valid enum values
func TestFromAnnotations_AllEnumValues(t *testing.T) {
	tests := []struct {
		key    string
		values []string
	}{
		{"type", []string{TYPE_QUERY, TYPE_ACTION}},
		{"volatility", []string{VOLATILITY_IMMUTABLE, VOLATILITY_STABLE, VOLATILITY_VOLATILE}},
		{"parallel", []string{PARALLEL_SAFE, PARALLEL_RESTRICTED, PARALLEL_UNSAFE}},
		{"risk", []string{RISK_SAFE, RISK_LOW, RISK_MEDIUM, RISK_HIGH, RISK_CRITICAL}},
		{"confirm", []string{CONFIRM_NONE, CONFIRM_RECOMMENDED, CONFIRM_REQUIRED}},
		{"os_user", []string{OS_USER_CURRENT, OS_USER_ROOT, OS_USER_DBSU}},
	}

	for _, tt := range tests {
		for _, val := range tt.values {
			annotations := map[string]string{tt.key: val}
			s := FromAnnotations(annotations)

			var got string
			switch tt.key {
			case "type":
				got = s.Type
			case "volatility":
				got = s.Volatility
			case "parallel":
				got = s.Parallel
			case "risk":
				got = s.Risk
			case "confirm":
				got = s.Confirm
			case "os_user":
				got = s.OSUser
			}

			if got != val {
				t.Errorf("FromAnnotations(%s=%s): got %q, want %q", tt.key, val, got, val)
			}
		}
	}
}

func TestFromAnnotations_NormalizeEnumValues(t *testing.T) {
	annotations := map[string]string{
		"type":       " ACTION ",
		"volatility": " STABLE ",
		"parallel":   " SAFE ",
		"risk":       " LOW ",
		"confirm":    " NONE ",
		"os_user":    " ROOT ",
	}

	s := FromAnnotations(annotations)
	if s.Type != TYPE_ACTION {
		t.Errorf("Type = %q, want %q", s.Type, TYPE_ACTION)
	}
	if s.Volatility != VOLATILITY_STABLE {
		t.Errorf("Volatility = %q, want %q", s.Volatility, VOLATILITY_STABLE)
	}
	if s.Parallel != PARALLEL_SAFE {
		t.Errorf("Parallel = %q, want %q", s.Parallel, PARALLEL_SAFE)
	}
	if s.Risk != RISK_LOW {
		t.Errorf("Risk = %q, want %q", s.Risk, RISK_LOW)
	}
	if s.Confirm != CONFIRM_NONE {
		t.Errorf("Confirm = %q, want %q", s.Confirm, CONFIRM_NONE)
	}
	if s.OSUser != OS_USER_ROOT {
		t.Errorf("OSUser = %q, want %q", s.OSUser, OS_USER_ROOT)
	}
}

// TestFromAnnotations_Idempotent tests idempotent field parsing
func TestFromAnnotations_Idempotent(t *testing.T) {
	tests := []struct {
		input string
		want  bool
	}{
		{"true", true},
		{"True", true},
		{"TRUE", true},
		{"1", true},
		{"false", false},
		{"False", false},
		{"FALSE", false},
		{"0", false},
		{"", false},
		{"invalid", false},
	}

	for _, tt := range tests {
		annotations := map[string]string{"idempotent": tt.input}
		s := FromAnnotations(annotations)
		if s.Idempotent != tt.want {
			t.Errorf("idempotent=%q: got %v, want %v", tt.input, s.Idempotent, tt.want)
		}
	}
}

// TestFromAnnotations_Cost tests cost field parsing
func TestFromAnnotations_Cost(t *testing.T) {
	tests := []struct {
		input string
		want  int
	}{
		{"0", 0},
		{"100", 100},
		{"5000", 5000},
		{"999999", 999999},
		{"-1", 0},   // negative values fallback to 0
		{"-100", 0}, // negative values fallback to 0
		{"", 0},
		{"abc", 0},
		{"12.34", 0},
	}

	for _, tt := range tests {
		annotations := map[string]string{"cost": tt.input}
		s := FromAnnotations(annotations)
		if s.Cost != tt.want {
			t.Errorf("cost=%q: got %d, want %d", tt.input, s.Cost, tt.want)
		}
	}
}
