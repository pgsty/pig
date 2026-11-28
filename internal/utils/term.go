package utils

import (
	"fmt"
	"io"
	"os"
	"strings"
)

// ANSI color codes for terminal output
const (
	ColorReset    = "\033[0m"
	ColorBlue     = "\033[34m"
	ColorDarkBlue = "\033[38;5;25m"
	ColorGreen    = "\033[32m"
	ColorOrange   = "\033[38;5;208m"
	ColorYellow   = "\033[33m"
	ColorRed      = "\033[31m"
	ColorCyan     = "\033[36m"
	ColorBold     = "\033[1m"
)

// PrintHint prints a command hint to stderr in blue.
func PrintHint(cmdArgs []string) {
	PrintHintTo(os.Stderr, cmdArgs)
}

// DiagnosticWriter uses the normal console when no scoped output was supplied.
func DiagnosticWriter(w io.Writer) io.Writer {
	if w == nil {
		return os.Stderr
	}
	return w
}

// PrintHintTo writes a command hint to the caller's diagnostic stream.
func PrintHintTo(w io.Writer, cmdArgs []string) {
	fmt.Fprintf(DiagnosticWriter(w), "%s$ %s%s\n", ColorBlue, strings.Join(cmdArgs, " "), ColorReset)
}

// PrintWarn prints a warning message to stderr in yellow.
func PrintWarn(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "%sWARNING: %s%s\n", ColorYellow, fmt.Sprintf(format, args...), ColorReset)
}

// PrintInfo prints an info message to stderr in cyan.
func PrintInfo(format string, args ...interface{}) {
	fmt.Fprintf(os.Stderr, "%s%s%s\n", ColorCyan, fmt.Sprintf(format, args...), ColorReset)
}

// PrintSection prints a section header to stderr.
func PrintSection(title string) {
	fmt.Fprintf(os.Stderr, "\n%s=== %s ===%s\n", ColorCyan, title, ColorReset)
}
