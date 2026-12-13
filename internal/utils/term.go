package utils

import (
	"fmt"
	"io"
	"os"
	"strings"

	"golang.org/x/term"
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

// ColorEnabled checks the actual destination. Redirecting stdout does not
// determine whether a diagnostic on stderr goes to a terminal.
func ColorEnabled(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && f != nil && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb" && term.IsTerminal(int(f.Fd()))
}

func Colorize(w io.Writer, color, text string) string {
	if color == "" || !ColorEnabled(w) {
		return text
	}
	return color + text + ColorReset
}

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
	w = DiagnosticWriter(w)
	fmt.Fprintln(w, Colorize(w, ColorBlue, "$ "+strings.Join(cmdArgs, " ")))
}

// PrintWarn prints a warning message to stderr in yellow.
func PrintWarn(format string, args ...interface{}) {
	fmt.Fprintln(os.Stderr, Colorize(os.Stderr, ColorYellow, "WARNING: "+fmt.Sprintf(format, args...)))
}

// PrintInfo prints an info message to stderr in cyan.
func PrintInfo(format string, args ...interface{}) {
	fmt.Fprintln(os.Stderr, Colorize(os.Stderr, ColorCyan, fmt.Sprintf(format, args...)))
}

// PrintSection prints a section header to stderr.
func PrintSection(title string) {
	fmt.Fprintln(os.Stderr, "\n"+Colorize(os.Stderr, ColorCyan, "=== "+title+" ==="))
}
