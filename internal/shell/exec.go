package shell

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"

	"deployable/internal/ui"
)

// prefixWriter prefixes every output line, so build output is attributable.
// Output is streamed as it arrives, not held back until a newline, so a prompt
// such as "Password: " is visible while the command waits for input.
type PrefixWriter struct {
	mu       sync.Mutex
	prefix   string
	midLine  bool // the last write ended without a newline
	prompted bool // ... and it may have been a prompt the user answered
	cur      []byte
	tail     []string // last non-blank output lines, for error reports
}

func (w *PrefixWriter) capture(p []byte) {
	for _, b := range p {
		if b == '\n' {
			w.pushTail()
		} else if len(w.cur) < 4096 {
			w.cur = append(w.cur, b)
		}
	}
}

func (w *PrefixWriter) pushTail() {
	s := string(w.cur)
	w.cur = w.cur[:0]
	if i := strings.LastIndexByte(s, '\r'); i >= 0 {
		s = s[i+1:] // progress bars: keep the final redraw
	}
	if s = strings.TrimRight(s, " \t\r"); strings.TrimSpace(s) == "" {
		return
	}
	if w.tail = append(w.tail, s); len(w.tail) > ui.TailLines {
		w.tail = w.tail[1:]
	}
}

// Tail returns the last few lines of output seen so far.
func (w *PrefixWriter) Tail() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.tail...)
}

func (w *PrefixWriter) Write(p []byte) (int, error) {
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
			out.WriteString(ui.Dim(w.prefix))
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
	w.prompted = w.midLine && ui.Interactive()
	os.Stdout.Write(out.Bytes())
	return n, nil
}

func (w *PrefixWriter) Flush() {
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
func Run(prefix, dir string, env []string, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	w := &PrefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.Flush()
	if err != nil {
		return &ui.CmdError{Cmd: name + " " + strings.Join(args, " "), Err: err, Tail: w.Tail()}
	}
	return nil
}

// runShell runs a build/hook command line through sh -ec.
func RunShell(prefix, dir string, env []string, line string) error {
	return RunShellAs("sh", prefix, dir, env, line)
}

// runShellAs is runShell with a choice of shell ("sh" or "bash").
func RunShellAs(shell, prefix, dir string, env []string, line string) error {
	LogCmd(prefix, line)
	cmd := exec.Command(shellOr(shell), "-ec", line)
	cmd.Dir = dir
	cmd.Env = env
	if ui.Interactive() {
		cmd.Stdin = os.Stdin // lets scripts prompt, and makes `[ -t 0 ]` true
	}
	w := &PrefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.Flush()
	if err != nil {
		return &ui.CmdError{Prefix: "command failed: ", Cmd: line, Err: err, Tail: w.Tail()}
	}
	return nil
}

func Output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}
