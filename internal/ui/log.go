package ui

import (
	"fmt"
	"os"
	"strings"
)

func Logf(format string, a ...any) {
	lines := strings.Split(fmt.Sprintf(format, a...), "\n")
	for i := range lines {
		lines[i] = Paint(lines[i])
	}
	fmt.Println(strings.Join(lines, "\n"))
}

// noInput forces non-interactive runs (set by --no-input).
var NoInput bool

// stdinIsTerminal reports whether stdin is a real terminal.
func StdinIsTerminal() bool { return IsTerminal(os.Stdin) }

// isTerminal reports whether f is a terminal. /dev/null is also a character
// device, so it is excluded explicitly.
func IsTerminal(f *os.File) bool {
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	if null, err := os.Stat(os.DevNull); err == nil && os.SameFile(fi, null) {
		return false
	}
	return true
}

// interactive reports whether steps and hooks may prompt: deployable was
// started from a terminal and the user did not opt out with --no-input or
// DEPLOYABLE_NO_INPUT. Guards (when/unless) never get stdin: they must stay
// read-only and non-blocking.
func Interactive() bool {
	return !NoInput && os.Getenv("DEPLOYABLE_NO_INPUT") == "" && StdinIsTerminal()
}
