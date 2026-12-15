package postgres

import (
	"strings"
	"testing"

	"pig/internal/output"
)

// ============================================================================
// BuildRestartPlan Tests
// ============================================================================

func TestBuildRestartPlanFromState_Running(t *testing.T) {
	plan := shutdownPlan{action: "restart", mode: "fast"}.fromState(nil, "/pg/data", true, 12345)
	if plan == nil {
		t.Fatal("restart plan returned nil")
	}

	// Check command
	if !strings.Contains(plan.Command, "restart") {
		t.Errorf("Plan.Command should contain 'restart', got %q", plan.Command)
	}
	if !strings.Contains(plan.Command, "-m fast") {
		t.Errorf("Plan.Command should contain '-m fast', got %q", plan.Command)
	}

	// Check actions
	if len(plan.Actions) != 2 {
		t.Errorf("Expected 2 actions (stop + start), got %d", len(plan.Actions))
	}
	if !containsAction(plan.Actions, "Stop PostgreSQL") {
		t.Error("Actions should include stop step")
	}
	if !containsAction(plan.Actions, "Start PostgreSQL") {
		t.Error("Actions should include start step")
	}

	// Check affects
	if !containsResourceType(plan.Affects, "directory") {
		t.Error("Affects should include data directory")
	}
	if !containsResourceType(plan.Affects, "connection") {
		t.Error("Affects should include connections when running")
	}
	if !containsResourceType(plan.Affects, "service") {
		t.Error("Affects should include postgresql service when running")
	}

	// Check expected
	if !strings.Contains(plan.Expected, "restarted") {
		t.Errorf("Expected should mention 'restarted', got %q", plan.Expected)
	}
	if !strings.Contains(plan.Expected, "/pg/data") {
		t.Errorf("Expected should mention data dir, got %q", plan.Expected)
	}

	// Check risks
	if len(plan.Risks) == 0 {
		t.Error("Risks should not be empty when instance is running")
	}
	if !containsRisk(plan.Risks, "connection") {
		t.Error("Risks should mention connection termination")
	}
	if !containsRisk(plan.Risks, "Patroni") {
		t.Error("Risks should mention Patroni lifecycle boundary")
	}
}

func TestBuildRestartPlanFromState_NotRunning(t *testing.T) {
	plan := shutdownPlan{action: "restart", mode: "fast"}.fromState(nil, "/pg/data", false, 0)
	if plan == nil {
		t.Fatal("restart plan returned nil")
	}

	if len(plan.Actions) != 0 {
		t.Errorf("Expected no restart actions for stopped instance, got %d", len(plan.Actions))
	}
	if containsAction(plan.Actions, "Start PostgreSQL") {
		t.Error("restart plan must not advertise start when restart execution refuses stopped instances")
	}

	if !strings.Contains(plan.Expected, "not running") {
		t.Errorf("Expected should mention stopped precondition, got %q", plan.Expected)
	}

	// No risks when not running
	if len(plan.Risks) != 0 {
		t.Errorf("Risks should be empty when not running, got %v", plan.Risks)
	}
}

func TestBuildRestartActions(t *testing.T) {
	// Running instance: 2 actions
	actions := shutdownPlan{action: "restart", mode: "fast"}.fromState(nil, "/pg/data", true, 12345).Actions
	if len(actions) != 2 {
		t.Errorf("Expected 2 actions for running instance, got %d", len(actions))
	}

	// Not running: restart refuses stopped instances.
	actions = shutdownPlan{action: "restart", mode: "fast"}.fromState(nil, "/pg/data", false, 0).Actions
	if len(actions) != 0 {
		t.Errorf("Expected no restart actions for stopped instance, got %d", len(actions))
	}
}

func TestBuildRestartAffects(t *testing.T) {
	// Running instance
	affects := buildLifecycleAffects("restart", "/pg/data", true, 12345)
	if len(affects) != 3 {
		t.Errorf("Expected 3 resources for running instance, got %d", len(affects))
	}

	// Check PID in detail
	found := false
	for _, a := range affects {
		if a.Type == "service" && strings.Contains(a.Detail, "12345") {
			found = true
			break
		}
	}
	if !found {
		t.Error("Service resource should include PID in detail")
	}
	if affects[0].Impact != "restart" || affects[1].Impact != "restart" || affects[2].Impact != "terminate" {
		t.Fatalf("restart impacts changed: %#v", affects)
	}

	// Not running instance
	affects = buildLifecycleAffects("restart", "/pg/data", false, 0)
	if len(affects) != 1 {
		t.Errorf("Expected 1 resource for stopped instance, got %d", len(affects))
	}
}

func TestBuildRestartExpected(t *testing.T) {
	// Running
	expected := buildRestartExpected("/pg/data", true)
	if !strings.Contains(expected, "restarted") {
		t.Errorf("Expected 'restarted' for running instance, got %q", expected)
	}

	// Not running
	expected = buildRestartExpected("/pg/data", false)
	if !strings.Contains(expected, "not running") || strings.Contains(expected, "started") {
		t.Errorf("Expected stopped precondition for stopped instance, got %q", expected)
	}
}

func TestBuildRestartRisks(t *testing.T) {
	// Running
	risks := buildRestartRisks(true)
	if len(risks) == 0 {
		t.Error("Should have risks when running")
	}
	if !containsRisk(risks, "Patroni") {
		t.Error("Restart risks should mention Patroni lifecycle boundary")
	}

	// Not running
	risks = buildRestartRisks(false)
	if risks != nil {
		t.Errorf("Should have no risks when not running, got %v", risks)
	}
}

func TestBuildRestartCommand(t *testing.T) {
	tests := []struct {
		mode     string
		contains string
	}{
		{"fast", "-m fast"},
		{"smart", "-m smart"},
		{"immediate", "-m immediate"},
	}

	for _, tt := range tests {
		cmd := shutdownPlan{action: "restart", mode: tt.mode}.command(nil)
		if !strings.Contains(cmd, tt.contains) {
			t.Errorf("restart command (%q) should contain %q, got %q", tt.mode, tt.contains, cmd)
		}
		if !strings.Contains(cmd, "pig pg restart") {
			t.Errorf("buildRestartCommand should contain 'pig pg restart', got %q", cmd)
		}
	}
}

func TestBuildRestartPlanCommandIncludesTargetOptions(t *testing.T) {
	dbsu := testDBSU(t)
	cfg := &Config{PgVersion: 18, PgData: "/tmp/no such dir", DbSU: dbsu}
	plan := BuildRestartPlan(cfg, &RestartOptions{
		Mode:    "immediate",
		Timeout: 7,
		NoWait:  true,
		Options: "-p 5433",
	})
	for _, want := range []string{
		"pig pg restart",
		"--plan",
		"--version 18",
		"-D '/tmp/no such dir'",
		"--dbsu " + dbsu,
		"-m immediate",
		"-t 7",
		"--no-wait",
		"-O '-p 5433'",
	} {
		if !strings.Contains(plan.Command, want) {
			t.Fatalf("restart plan command %q missing %q", plan.Command, want)
		}
	}
	if len(plan.NextActions) == 0 {
		t.Fatal("restart plan should include next actions")
	}
	if plan.NextActions[0].Required {
		t.Fatalf("restart next action should not be required when postgres is not running: %#v", plan.NextActions[0])
	}
	if !strings.Contains(plan.NextActions[0].Reason, "not running") {
		t.Fatalf("restart next action should explain stopped precondition, got %#v", plan.NextActions[0])
	}
}

// ============================================================================
// BuildStopPlan Tests
// ============================================================================

func TestBuildStopPlanFromState_Running(t *testing.T) {
	plan := shutdownPlan{action: "stop", mode: "fast"}.fromState(nil, "/pg/data", true, 12345)
	if plan == nil {
		t.Fatal("stop plan returned nil")
	}

	// Check command
	if !strings.Contains(plan.Command, "stop") {
		t.Errorf("Plan.Command should contain 'stop', got %q", plan.Command)
	}
	if !strings.Contains(plan.Command, "-m fast") {
		t.Errorf("Plan.Command should contain '-m fast', got %q", plan.Command)
	}

	// Check actions
	if len(plan.Actions) != 1 {
		t.Errorf("Expected 1 action for running instance, got %d", len(plan.Actions))
	}
	if !containsAction(plan.Actions, "Stop PostgreSQL") {
		t.Error("Actions should include stop step")
	}

	// Check affects
	if !containsResourceType(plan.Affects, "directory") {
		t.Error("Affects should include data directory")
	}
	if !containsResourceType(plan.Affects, "connection") {
		t.Error("Affects should include connections when running")
	}

	// Check expected
	if !strings.Contains(plan.Expected, "stopped") {
		t.Errorf("Expected should mention 'stopped', got %q", plan.Expected)
	}

	// Check risks
	if len(plan.Risks) == 0 {
		t.Error("Risks should not be empty when instance is running")
	}
	if !containsRisk(plan.Risks, "Patroni") {
		t.Error("Risks should mention Patroni lifecycle boundary")
	}
}

func TestBuildStopPlanFromState_NotRunning(t *testing.T) {
	plan := shutdownPlan{action: "stop", mode: "fast"}.fromState(nil, "/pg/data", false, 0)
	if plan == nil {
		t.Fatal("stop plan returned nil")
	}

	// No actions when already stopped
	if len(plan.Actions) != 0 {
		t.Errorf("Expected 0 actions for stopped instance, got %d", len(plan.Actions))
	}

	// Expected should indicate already stopped
	if !strings.Contains(plan.Expected, "already stopped") {
		t.Errorf("Expected should mention 'already stopped', got %q", plan.Expected)
	}

	// No risks when not running
	if len(plan.Risks) != 0 {
		t.Errorf("Risks should be empty when not running, got %v", plan.Risks)
	}
}

func TestBuildStopActions(t *testing.T) {
	// Running instance: 1 action
	actions := buildStopActions(true, "fast")
	if len(actions) != 1 {
		t.Errorf("Expected 1 action for running instance, got %d", len(actions))
	}

	// Not running: no actions
	actions = buildStopActions(false, "fast")
	if len(actions) != 0 {
		t.Errorf("Expected 0 actions for stopped instance, got %d", len(actions))
	}
}

func TestBuildStopAffects(t *testing.T) {
	// Running instance
	affects := buildLifecycleAffects("stop", "/pg/data", true, 12345)
	if len(affects) != 3 {
		t.Errorf("Expected 3 resources for running instance, got %d", len(affects))
	}
	if affects[0].Impact != "stop" || affects[1].Impact != "stop" || affects[2].Impact != "terminate" {
		t.Fatalf("stop impacts changed: %#v", affects)
	}

	// Not running instance
	affects = buildLifecycleAffects("stop", "/pg/data", false, 0)
	if len(affects) != 1 {
		t.Errorf("Expected 1 resource for stopped instance, got %d", len(affects))
	}
}

func TestBuildStopExpected(t *testing.T) {
	// Running
	expected := buildStopExpected("/pg/data", true)
	if !strings.Contains(expected, "stopped") || strings.Contains(expected, "already") {
		t.Errorf("Expected 'stopped' without 'already' for running instance, got %q", expected)
	}

	// Not running
	expected = buildStopExpected("/pg/data", false)
	if !strings.Contains(expected, "already stopped") {
		t.Errorf("Expected 'already stopped' for stopped instance, got %q", expected)
	}
}

func TestBuildStopRisks(t *testing.T) {
	// Running with fast mode
	risks := buildStopRisks(true, "fast")
	if len(risks) < 2 {
		t.Errorf("Should have at least 2 base risks, got %d", len(risks))
	}
	if !containsRisk(risks, "Patroni") {
		t.Error("Stop risks should mention Patroni lifecycle boundary")
	}

	// Running with smart mode
	risks = buildStopRisks(true, "smart")
	if !containsRisk(risks, "wait") {
		t.Error("Smart mode should mention waiting for clients")
	}

	// Running with immediate mode
	risks = buildStopRisks(true, "immediate")
	if !containsRisk(risks, "recovery") {
		t.Error("Immediate mode should mention recovery")
	}

	// Not running
	risks = buildStopRisks(false, "fast")
	if risks != nil {
		t.Errorf("Should have no risks when not running, got %v", risks)
	}
}

func TestBuildStopCommand(t *testing.T) {
	tests := []struct {
		mode     string
		contains string
	}{
		{"fast", "-m fast"},
		{"smart", "-m smart"},
		{"immediate", "-m immediate"},
	}

	for _, tt := range tests {
		cmd := shutdownPlan{action: "stop", mode: tt.mode}.command(nil)
		if !strings.Contains(cmd, tt.contains) {
			t.Errorf("stop command (%q) should contain %q, got %q", tt.mode, tt.contains, cmd)
		}
		if !strings.Contains(cmd, "pig pg stop") {
			t.Errorf("buildStopCommand should contain 'pig pg stop', got %q", cmd)
		}
	}
}

func TestBuildStopPlanCommandIncludesTargetOptions(t *testing.T) {
	dbsu := testDBSU(t)
	cfg := &Config{PgVersion: 18, PgData: "/tmp/no such dir", DbSU: dbsu}
	plan := BuildStopPlan(cfg, &StopOptions{
		Mode:    "immediate",
		Timeout: 7,
		NoWait:  true,
	})
	for _, want := range []string{
		"pig pg stop",
		"--plan",
		"--version 18",
		"-D '/tmp/no such dir'",
		"--dbsu " + dbsu,
		"-m immediate",
		"-t 7",
		"--no-wait",
	} {
		if !strings.Contains(plan.Command, want) {
			t.Fatalf("stop plan command %q missing %q", plan.Command, want)
		}
	}
}

func TestPatroniNextActionsUseSupportedNativeHelp(t *testing.T) {
	cfg := &Config{PgVersion: 18, PgData: t.TempDir(), DbSU: testDBSU(t)}
	plans := map[string]*output.Plan{
		"restart": BuildRestartPlan(cfg, &RestartOptions{}),
		"stop":    BuildStopPlan(cfg, &StopOptions{}),
		"promote": BuildPromotePlan(cfg, &PromoteOptions{}),
	}
	for name, plan := range plans {
		found := false
		for _, action := range plan.NextActions {
			if !strings.HasPrefix(action.Command, "pig pt ") {
				continue
			}
			found = true
			if strings.Contains(action.Command, "--plan") || !strings.HasSuffix(action.Command, " --help") {
				t.Fatalf("%s plan has unsupported Patroni guidance: %#v", name, action)
			}
		}
		if !found {
			t.Fatalf("%s plan has no Patroni guidance: %#v", name, plan.NextActions)
		}
	}
}

// ============================================================================
// Plan Structure Tests
// ============================================================================

func TestPlanFieldsCompleteness(t *testing.T) {
	// Test restart plan
	restartPlan := shutdownPlan{action: "restart", mode: "fast"}.fromState(nil, "/pg/data", true, 12345)
	validatePlanFields(t, restartPlan, "restart")

	// Test stop plan
	stopPlan := shutdownPlan{action: "stop", mode: "fast"}.fromState(nil, "/pg/data", true, 12345)
	validatePlanFields(t, stopPlan, "stop")
}

func validatePlanFields(t *testing.T, plan *output.Plan, planType string) {
	if plan.Command == "" {
		t.Errorf("%s plan: Command should not be empty", planType)
	}
	if len(plan.Actions) == 0 && planType == "restart" {
		t.Errorf("%s plan: Actions should not be empty for restart", planType)
	}
	if len(plan.Affects) == 0 {
		t.Errorf("%s plan: Affects should not be empty", planType)
	}
	if plan.Expected == "" {
		t.Errorf("%s plan: Expected should not be empty", planType)
	}
	// Risks can be empty for some states
}

// ============================================================================
// Helper Functions
// ============================================================================

func containsAction(actions []output.Action, needle string) bool {
	for _, action := range actions {
		if strings.Contains(action.Description, needle) {
			return true
		}
	}
	return false
}

func containsResource(resources []output.Resource, typ, name string) bool {
	for _, resource := range resources {
		if resource.Type == typ && resource.Name == name {
			return true
		}
	}
	return false
}

func containsResourceType(resources []output.Resource, resType string) bool {
	for _, res := range resources {
		if res.Type == resType {
			return true
		}
	}
	return false
}

func containsRisk(risks []string, needle string) bool {
	for _, risk := range risks {
		if strings.Contains(strings.ToLower(risk), strings.ToLower(needle)) {
			return true
		}
	}
	return false
}
