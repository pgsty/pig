package output

import (
	"encoding/json"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

func newResultForTest(success bool, code int, message string) *Result {
	return &Result{
		Success: success,
		Code:    code,
		Message: message,
	}
}

func TestResultConstruction(t *testing.T) {
	tests := []struct {
		name    string
		success bool
		code    int
		message string
	}{
		{"success result", true, 0, "operation completed"},
		{"failure result", false, 10101, "parameter error"},
		{"with custom code", true, 20000, "repo operation"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newResultForTest(tt.success, tt.code, tt.message)
			if r.Success != tt.success {
				t.Errorf("Success = %v, want %v", r.Success, tt.success)
			}
			if r.Code != tt.code {
				t.Errorf("Code = %v, want %v", r.Code, tt.code)
			}
			if r.Message != tt.message {
				t.Errorf("Message = %v, want %v", r.Message, tt.message)
			}
		})
	}
}

func TestOK(t *testing.T) {
	data := map[string]string{"key": "value"}
	r := OK("success message", data)

	if !r.Success {
		t.Error("OK should set Success to true")
	}
	if r.Code != 0 {
		t.Errorf("OK should set Code to 0, got %d", r.Code)
	}
	if r.Message != "success message" {
		t.Errorf("Message = %v, want 'success message'", r.Message)
	}
	if r.Data == nil {
		t.Error("Data should not be nil")
	}
}

func TestOKWithNilData(t *testing.T) {
	r := OK("success without data", nil)

	if !r.Success {
		t.Error("OK should set Success to true")
	}
	if r.Data != nil {
		t.Error("Data should be nil when passed nil")
	}
}

func TestFail(t *testing.T) {
	r := Fail(10101, "parameter error")

	if r.Success {
		t.Error("Fail should set Success to false")
	}
	if r.Code != 10101 {
		t.Errorf("Code = %v, want 10101", r.Code)
	}
	if r.Message != "parameter error" {
		t.Errorf("Message = %v, want 'parameter error'", r.Message)
	}
}

func TestWithDetail(t *testing.T) {
	r := newResultForTest(false, 10101, "error").WithDetail("additional details")

	if r.Detail != "additional details" {
		t.Errorf("Detail = %v, want 'additional details'", r.Detail)
	}
}

func TestWithData(t *testing.T) {
	data := []string{"item1", "item2"}
	r := newResultForTest(true, 0, "success").WithData(data)

	if r.Data == nil {
		t.Error("Data should not be nil")
	}

	dataSlice, ok := r.Data.([]string)
	if !ok {
		t.Error("Data should be []string")
	}
	if len(dataSlice) != 2 {
		t.Errorf("Data length = %d, want 2", len(dataSlice))
	}
}

func TestChaining(t *testing.T) {
	r := newResultForTest(true, 0, "success").
		WithDetail("some detail").
		WithData(map[string]int{"count": 42})

	if r.Detail != "some detail" {
		t.Errorf("Detail = %v, want 'some detail'", r.Detail)
	}
	if r.Data == nil {
		t.Error("Data should not be nil")
	}
}

func TestResultExitCode(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		expected int
	}{
		{"success", 0, 0},
		{"success category but failure", MODULE_EXT + CAT_SUCCESS, 1},
		{"param error", MODULE_EXT + CAT_PARAM + 1, 2},
		{"permission error", MODULE_REPO + CAT_PERM + 1, 3},
		{"internal error", MODULE_SYSTEM + CAT_INTERNAL + 1, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			success := tt.code == 0
			if tt.name == "success category but failure" {
				success = false
			}
			r := newResultForTest(success, tt.code, "test")
			if got := r.ExitCode(); got != tt.expected {
				t.Errorf("ExitCode() = %v, want %v", got, tt.expected)
			}
		})
	}
}

func TestResultEnvelopeFormats(t *testing.T) {
	full := &Result{Success: true, Code: 0, Message: "ok", Detail: "detail", Data: map[string]string{"key": "value"}}

	jsonBytes, err := json.Marshal(full)
	if err != nil {
		t.Fatalf("JSON marshal failed: %v", err)
	}
	var jsonMap map[string]interface{}
	if err := json.Unmarshal(jsonBytes, &jsonMap); err != nil {
		t.Fatalf("JSON unmarshal failed: %v", err)
	}
	for _, key := range []string{"success", "code", "message", "detail", "data"} {
		if _, ok := jsonMap[key]; !ok {
			t.Errorf("JSON output missing key %q", key)
		}
	}

	yamlBytes, err := yaml.Marshal(full)
	if err != nil {
		t.Fatalf("YAML marshal failed: %v", err)
	}
	var yamlMap map[string]interface{}
	if err := yaml.Unmarshal(yamlBytes, &yamlMap); err != nil {
		t.Fatalf("YAML unmarshal failed: %v", err)
	}
	for _, key := range []string{"success", "code", "message", "detail", "data"} {
		if _, ok := yamlMap[key]; !ok {
			t.Errorf("YAML output missing key %q", key)
		}
	}

	minimalBytes, err := json.Marshal(&Result{Success: true, Code: 0, Message: "test"})
	if err != nil {
		t.Fatalf("minimal JSON marshal failed: %v", err)
	}
	if strings.Contains(string(minimalBytes), "detail") || strings.Contains(string(minimalBytes), "data") {
		t.Errorf("empty Detail/Data should be omitted from JSON: %s", minimalBytes)
	}
}

func TestResult_Render_YAML(t *testing.T) {
	r := OK("test", nil)
	data, err := r.Render("yaml")
	if err != nil {
		t.Fatalf("Render(yaml) returned error: %v", err)
	}

	if !strings.Contains(string(data), "success: true") {
		t.Error("Render(yaml) should return YAML format")
	}
}

func TestResult_Render_JSON(t *testing.T) {
	r := OK("test", nil)
	data, err := r.Render("json")
	if err != nil {
		t.Fatalf("Render(json) returned error: %v", err)
	}

	if !strings.Contains(string(data), `"success":true`) {
		t.Error("Render(json) should return JSON format")
	}
}

func TestResult_Render_Text(t *testing.T) {
	r := OK("test message", nil)
	data, err := r.Render("text")
	if err != nil {
		t.Fatalf("Render(text) returned error: %v", err)
	}

	// Text format now includes status symbol
	if !strings.Contains(string(data), "test message") {
		t.Errorf("Render(text) = %v, should contain 'test message'", string(data))
	}
	if !strings.Contains(string(data), "✓") {
		t.Errorf("Render(text) = %v, should contain '✓' symbol", string(data))
	}
}

func TestResult_Render_UnknownFormat(t *testing.T) {
	r := OK("test", nil)
	_, err := r.Render("unknown")
	if err == nil {
		t.Error("Render(unknown) should return error")
	}

	if !strings.Contains(err.Error(), "unknown output format") {
		t.Errorf("Error message = %v, should contain 'unknown output format'", err.Error())
	}
}

func TestResult_Render_JSONPretty(t *testing.T) {
	r := OK("test", nil)
	data, err := r.Render("json-pretty")
	if err != nil {
		t.Fatalf("Render(json-pretty) returned error: %v", err)
	}

	jsonStr := string(data)
	if !strings.Contains(jsonStr, "\n") {
		t.Error("Render(json-pretty) should return indented JSON with newlines")
	}
	if !strings.Contains(jsonStr, `"success": true`) {
		t.Error("Render(json-pretty) should return valid JSON")
	}
}

func TestResult_Render_TextWithDetail(t *testing.T) {
	r := Fail(10101, "operation failed").WithDetail("additional info")
	data, err := r.Render("text")
	if err != nil {
		t.Fatalf("Render(text) returned error: %v", err)
	}

	text := string(data)
	if !strings.Contains(text, "operation failed") {
		t.Error("Render(text) should contain message")
	}
	if !strings.Contains(text, "additional info") {
		t.Error("Render(text) should contain detail when present")
	}
}

func TestResultNilReceiverSafety(t *testing.T) {
	var r *Result
	if _, err := r.Render("json"); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Errorf("nil.Render(json) err = %v, want nil error", err)
	}
	if r.WithDetail("test") != nil {
		t.Error("WithDetail() on nil receiver should return nil")
	}
	if r.WithData("test") != nil {
		t.Error("WithData() on nil receiver should return nil")
	}
	if r.ExitCode() != 1 {
		t.Errorf("ExitCode() on nil receiver = %d, want 1", r.ExitCode())
	}
}

func TestResult_String(t *testing.T) {
	tests := []struct {
		name     string
		result   *Result
		contains []string
	}{
		{
			name:     "nil result",
			result:   nil,
			contains: []string{"nil"},
		},
		{
			name:     "success result",
			result:   OK("test message", nil),
			contains: []string{"success=true", "code=0", `message="test message"`},
		},
		{
			name:     "failure with detail",
			result:   Fail(10101, "error").WithDetail("details here"),
			contains: []string{"success=false", "code=10101", `detail="details here"`},
		},
		{
			name:     "with data",
			result:   OK("test", map[string]int{"count": 42}),
			contains: []string{"data="},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			str := tt.result.String()
			for _, substr := range tt.contains {
				if !strings.Contains(str, substr) {
					t.Errorf("String() = %q, should contain %q", str, substr)
				}
			}
		})
	}
}

type testCodedError int

func (e testCodedError) Error() string   { return "coded" }
func (e testCodedError) StatusCode() int { return int(e) }

func TestStatusCodeOfAndWithNextActions(t *testing.T) {
	if got := StatusCodeOf(nil, 999); got != 0 {
		t.Fatalf("StatusCodeOf(nil) = %d, want 0", got)
	}
	if got := StatusCodeOf(testCodedError(100101), 999); got != 100101 {
		t.Fatalf("StatusCodeOf(coded) = %d, want 100101", got)
	}
	if got := StatusCodeOf(testCodedError(0), 999); got != 999 {
		t.Fatalf("StatusCodeOf(zero) = %d, want 999", got)
	}
	var nilRes *Result
	if nilRes.WithNextActions(NextAction{Command: "pig status"}) != nil {
		t.Fatal("nil.WithNextActions should return nil")
	}
	res := OK("ok", nil).WithNextActions(NextAction{Command: "pig status", Reason: "verify"})
	if len(res.NextActions) != 1 || res.NextActions[0].Command != "pig status" {
		t.Fatalf("NextActions = %+v", res.NextActions)
	}
}
