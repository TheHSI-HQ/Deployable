package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// Ctx holds paths and the init-system backend for one run.
type Ctx struct {
	OptDir    string // releases live here: <OptDir>/<name>.<id>
	StateDir  string
	UnitDir   string
	NoSystemd bool
	Init      Init
	SettleSec int // seconds a unit must stay active before it counts as healthy

	UpgradePackages bool // also upgrade (not just install) the spec's packages

	SSHKeys map[string]string // service -> private key from [[setup_deploykey]]
}

func logf(format string, a ...any) {
	lines := strings.Split(fmt.Sprintf(format, a...), "\n")
	for i := range lines {
		lines[i] = paint(lines[i])
	}
	fmt.Println(strings.Join(lines, "\n"))
}

// noInput forces non-interactive runs (set by --no-input).
var noInput bool

// stdinIsTerminal reports whether stdin is a real terminal.
func stdinIsTerminal() bool { return isTerminal(os.Stdin) }

// isTerminal reports whether f is a terminal. /dev/null is also a character
// device, so it is excluded explicitly.
func isTerminal(f *os.File) bool {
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
func interactive() bool {
	return !noInput && os.Getenv("DEPLOYABLE_NO_INPUT") == "" && stdinIsTerminal()
}

// prefixWriter prefixes every output line, so build output is attributable.
// Output is streamed as it arrives, not held back until a newline, so a prompt
// such as "Password: " is visible while the command waits for input.
type prefixWriter struct {
	mu       sync.Mutex
	prefix   string
	midLine  bool // the last write ended without a newline
	prompted bool // ... and it may have been a prompt the user answered
	cur      []byte
	tail     []string // last non-blank output lines, for error reports
}

func (w *prefixWriter) capture(p []byte) {
	for _, b := range p {
		if b == '\n' {
			w.pushTail()
		} else if len(w.cur) < 4096 {
			w.cur = append(w.cur, b)
		}
	}
}

func (w *prefixWriter) pushTail() {
	s := string(w.cur)
	w.cur = w.cur[:0]
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:] // progress bars: keep the final redraw
	}
	if s = strings.TrimRight(s, " \t\r"); strings.TrimSpace(s) == "" {
		return
	}
	if w.tail = append(w.tail, s); len(w.tail) > tailLines {
		w.tail = w.tail[1:]
	}
}

// Tail returns the last few lines of output seen so far.
func (w *prefixWriter) Tail() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.tail...)
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := len(p)
	w.capture(p)
	var out bytes.Buffer
	if w.midLine && w.prompted && len(p) > 0 && p[0] != '\n' {
		// the user pressed Enter after a prompt, so the cursor is on a fresh line
		w.midLine = false
	}
	for len(p) > 0 {
		if !w.midLine {
			out.WriteString(dim(w.prefix))
			w.midLine = true
		}
		i := bytes.IndexByte(p, '\n')
		if i < 0 {
			out.Write(p)
			break
		}
		out.Write(p[:i+1])
		p = p[i+1:]
		w.midLine = false
	}
	w.prompted = w.midLine && interactive()
	os.Stdout.Write(out.Bytes())
	return n, nil
}

func (w *prefixWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.cur) > 0 {
		w.pushTail()
	}
	if w.midLine {
		fmt.Println()
		w.midLine = false
		w.prompted = false
	}
}

// run executes a command with output streamed under "  <prefix> | ".
func run(prefix, dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	w := &prefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.Flush()
	if err != nil {
		return &cmdError{Cmd: name + " " + strings.Join(args, " "), Err: err, Tail: w.Tail()}
	}
	return nil
}

// runShell runs a build/hook command line through sh -ec.
func runShell(prefix, dir string, env []string, line string) error {
	return runShellAs("sh", prefix, dir, env, line)
}

// runShellAs is runShell with a choice of shell ("sh" or "bash").
func runShellAs(shell, prefix, dir string, env []string, line string) error {
	logCmd(prefix, line)
	cmd := exec.Command(shellOr(shell), "-ec", line)
	cmd.Dir = dir
	cmd.Env = env
	if interactive() {
		cmd.Stdin = os.Stdin // lets scripts prompt, and makes `[ -t 0 ]` true
	}
	w := &prefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.Flush()
	if err != nil {
		return &cmdError{Prefix: "command failed: ", Cmd: line, Err: err, Tail: w.Tail()}
	}
	return nil
}

func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func pathExists(p string) bool { _, err := os.Lstat(p); return err == nil }
