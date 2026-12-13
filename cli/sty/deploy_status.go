package sty

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"pig/internal/output"
)

// Deployment and service health have different retry semantics. Keep the v1
// playbook result at the top level so an unavailable endpoint never causes
// automation to retry a mutating operation.
type DeployReport struct {
	Kind           string      `json:"kind" yaml:"kind"`
	Command        string      `json:"command" yaml:"command"`
	OutputRedacted bool        `json:"output_redacted,omitempty" yaml:"output_redacted,omitempty"`
	Services       *VerifyData `json:"services,omitempty" yaml:"services,omitempty"`
}

func (opts DeployOptions) Result(err error) *output.Result {
	report := opts.Report
	if report == nil {
		report = &DeployReport{}
	}
	report.Kind, report.Command = "pig.sty.deploy/v1", "pig sty deploy"
	if err != nil {
		report.OutputRedacted = true
		code := output.StatusCodeOf(err, output.CodeStyDeployFailed)
		hint := "Ansible failed. Inspect the private log if recording was enabled."
		switch code {
		case output.CodeStyDeployNoHosts:
			hint = "Ansible processed no hosts. Check the playbook and pig inv desc."
		case output.CodeStyDeployDependencyMissing:
			hint = "Install ansible-playbook on the controller."
		case output.CodeStyDeployResourceMissing:
			hint = "Check the project, inventory and playbook with pig sty deploy --plan."
		}
		return output.Fail(code, "pig sty deploy failed").WithDetail(hint).WithData(report)
	}
	message := "pig sty deploy completed"
	if report.Services != nil {
		message += " · service checks " + report.Services.Status
	}
	result := output.OK(message, report)
	if !opts.NoStatus && (report.Services == nil || report.Services.Status != "passed") {
		result.WithNextActions(opts.VerifyAction()...)
	}
	return result
}

func (opts DeployOptions) checkServices(v *deployView) {
	var reason string
	switch {
	case opts.NoStatus:
		reason = "disabled by --no-status"
	case !v.success || v.interrupted:
		reason = "no complete successful Ansible recap"
	}
	var data *VerifyData
	if reason == "" {
		if !opts.Structured && v.level >= deployHostTable {
			fmt.Fprintln(v.out, v.paint("2", "  Checking declared services from the controller…"))
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		scope := serviceScope{playbook: v.playbook, reached: v.reached, revision: opts.inventoryRevision}
		r := scope.verify(ctx, opts.PigstyHome, opts.PigstyConfig)
		data, _ = r.Data.(*VerifyData)
		reason = r.Message
	}
	if data == nil {
		data = &VerifyData{Kind: "pig.sty.verify/v1", Status: "skipped", Reason: reason, Checks: []ServiceCheck{}}
	}
	if opts.Report != nil {
		opts.Report.Services = data
	}
	if opts.Structured || opts.NoStatus {
		return
	}
	if v.level == deployErrorsOnly && data.Status != "failed" && data.Status != "unknown" {
		return
	}
	if v.level >= deployHostTable {
		if table := data.table(v.color); table != "" {
			fmt.Fprintln(v.out, table)
		}
	}
	switch data.Status {
	case "passed":
		fmt.Fprintln(v.out, v.paint("1;32", "✓ Deployment complete · "+deployCount(data.Passed, "service check")+" passed"))
	case "failed":
		fmt.Fprintln(v.out, v.paint("1;31", fmt.Sprintf("✗ Services need attention · %d passed · %d failed · %d unknown", data.Passed, data.Failed, data.Unknown)))
	case "unknown":
		fmt.Fprintln(v.out, v.paint("33", "! "+reason))
	default:
		fmt.Fprintln(v.out, v.paint("33", "! Service checks skipped · "+reason))
	}
	if v.level >= deployHostTable && data.Status != "passed" {
		if next := opts.VerifyAction(); len(next) > 0 {
			fmt.Fprintln(v.out, "  →", next[0].Command)
		}
	}
}
