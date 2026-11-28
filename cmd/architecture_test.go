package cmd

import (
	"fmt"
	"pig/cli/ext"
	"pig/cli/pitr"
	"pig/cli/postgres"
	"pig/internal/ancs"
	"pig/internal/output"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// Compile-time checks guaranteeing exported coded domain errors implement output.StatusCoder.
var (
	_ output.StatusCoder = (*ext.ProbeError)(nil)
	_ output.StatusCoder = (*postgres.ForkError)(nil)
	_ output.StatusCoder = (*postgres.CloneError)(nil)
	_ output.StatusCoder = (*pitr.PITRError)(nil)
)

// TestArchitectureCommandTreeANCSMetadata validates that all registered commands declare
// valid ANCS annotation enums (catching typos that FromAnnotations would silently default)
// and that every runnable command declares required ANCS metadata.
func TestArchitectureCommandTreeANCSMetadata(t *testing.T) {
	validTypes := map[string]bool{
		ancs.TYPE_QUERY:  true,
		ancs.TYPE_ACTION: true,
	}
	validVolatilities := map[string]bool{
		ancs.VOLATILITY_IMMUTABLE: true,
		ancs.VOLATILITY_STABLE:    true,
		ancs.VOLATILITY_VOLATILE:  true,
	}
	validParallels := map[string]bool{
		ancs.PARALLEL_SAFE:       true,
		ancs.PARALLEL_RESTRICTED: true,
		ancs.PARALLEL_UNSAFE:     true,
	}
	validRisks := map[string]bool{
		ancs.RISK_SAFE:     true,
		ancs.RISK_LOW:      true,
		ancs.RISK_MEDIUM:   true,
		ancs.RISK_HIGH:     true,
		ancs.RISK_CRITICAL: true,
	}
	validConfirms := map[string]bool{
		ancs.CONFIRM_NONE:        true,
		ancs.CONFIRM_RECOMMENDED: true,
		ancs.CONFIRM_REQUIRED:    true,
	}
	validOSUsers := map[string]bool{
		ancs.OS_USER_CURRENT: true,
		ancs.OS_USER_ROOT:    true,
		ancs.OS_USER_DBSU:    true,
	}

	var violations []string
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		path := cmd.CommandPath()
		// Skip Cobra auto-generated commands if present.
		if cmd.Name() == "help" || cmd.Name() == "completion" {
			return
		}
		ann := cmd.Annotations
		isRunnable := cmd.Run != nil || cmd.RunE != nil
		if isRunnable && !cmd.Hidden && len(ann) == 0 {
			violations = append(violations, fmt.Sprintf("%s: runnable command missing ANCS annotations", path))
		}
		if len(ann) > 0 {
			checkEnum := func(key string, allowed map[string]bool, required bool) {
				v, ok := ann[key]
				if !ok {
					if required && isRunnable {
						violations = append(violations, fmt.Sprintf("%s: missing ANCS annotation %q", path, key))
					}
					return
				}
				norm := strings.ToLower(strings.TrimSpace(v))
				if !allowed[norm] {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation %s=%q", path, key, v))
				}
			}
			checkEnum("type", validTypes, true)
			checkEnum("volatility", validVolatilities, true)
			checkEnum("parallel", validParallels, true)
			checkEnum("risk", validRisks, true)
			checkEnum("confirm", validConfirms, true)
			checkEnum("os_user", validOSUsers, true)

			if v, ok := ann["idempotent"]; ok {
				norm := strings.ToLower(strings.TrimSpace(v))
				if norm != "true" && norm != "false" {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation idempotent=%q", path, v))
				}
			}
			if v, ok := ann["cost"]; ok {
				if n, err := strconv.Atoi(strings.TrimSpace(v)); err != nil || n < 0 {
					violations = append(violations, fmt.Sprintf("%s: invalid ANCS annotation cost=%q", path, v))
				}
			}
		}

		for _, child := range cmd.Commands() {
			walk(child)
		}
	}
	walk(rootCmd)

	if len(violations) > 0 {
		sort.Strings(violations)
		t.Fatalf("ANCS command metadata violations:\n%s", strings.Join(violations, "\n"))
	}
}
