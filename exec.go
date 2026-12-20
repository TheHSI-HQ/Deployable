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
}

func logf(format string, a ...any) { fmt.Printf(format+"\n", a...) }

// prefixWriter prefixes every output line, so build output is attributable.
type prefixWriter struct {
	mu     sync.Mutex
	prefix string
	buf    bytes.Buffer
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	for {
		line, err := w.buf.ReadString('\n')
		if err != nil {
			w.buf.WriteString(line) // partial line, keep for later
			break
		}
		fmt.Printf("%s%s", w.prefix, line)
	}
	return len(p), nil
}

func (w *prefixWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.buf.Len() > 0 {
		fmt.Printf("%s%s\n", w.prefix, w.buf.String())
		w.buf.Reset()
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
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}

// runShell runs a build/hook command line through sh -ec.
func runShell(prefix, dir string, env []string, line string) error {
	return runShellAs("sh", prefix, dir, env, line)
}

// runShellAs is runShell with a choice of shell ("sh" or "bash").
func runShellAs(shell, prefix, dir string, env []string, line string) error {
	logf("    %s $ %s", prefix, line)
	cmd := exec.Command(shellOr(shell), "-ec", line)
	cmd.Dir = dir
	cmd.Env = env
	w := &prefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
	cmd.Stdout, cmd.Stderr = w, w
	err := cmd.Run()
	w.Flush()
	if err != nil {
		return fmt.Errorf("command failed: %s: %w", line, err)
	}
	return nil
}

func output(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).Output()
	return strings.TrimSpace(string(out)), err
}

func pathExists(p string) bool { _, err := os.Lstat(p); return err == nil }
