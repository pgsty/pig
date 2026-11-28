package output

import (
	"fmt"
	"io"
	"os"
	"pig/internal/config"
)

// Print outputs the Result to stdout based on the global config.OutputFormat.
// For text format, it uses plain "text" output (no ANSI colors).
// Returns rendering and destination errors.
func Print(r *Result) error {
	return PrintTo(os.Stdout, r)
}

// PrintTo outputs the Result to the specified writer based on the global config.OutputFormat.
// For text format, it uses plain "text" output (no ANSI colors).
// Returns rendering and destination errors.
//
// Design decision: "text" output is always plain text. Users can opt into
// colored output explicitly via "text-color" when needed.
func PrintTo(w io.Writer, r *Result) error {
	if r == nil {
		return fmt.Errorf("cannot print nil Result")
	}

	return printRendered(w, r.Render)
}

// RenderPlan outputs the Plan to stdout based on the global output format.
// For text format, it uses plain "text" output.
func RenderPlan(plan *Plan) error {
	return PrintPlanTo(os.Stdout, plan)
}

// PrintPlanTo outputs the Plan to the specified writer based on the global output format.
// Returns rendering and destination errors.
func PrintPlanTo(w io.Writer, plan *Plan) error {
	if plan == nil {
		return fmt.Errorf("cannot print nil Plan")
	}

	return printRendered(w, plan.Render)
}

func printRendered(w io.Writer, render func(string) ([]byte, error)) error {
	data, err := render(config.OutputFormat)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s\n", data)
	return err
}
