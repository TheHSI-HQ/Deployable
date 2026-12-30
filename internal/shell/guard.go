package shell

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func shellOr(s string) string {
	if s == "" {
		return "sh"
	}
	return s
}

// check runs a guard command and reports whether it exited 0. Output is
// hidden unless DEPLOYABLE_DEBUG is set, because guards are expected to fail
// (that is how they say "not yet") and their errors are just noise.
func check(shell, prefix, dir string, env []string, line string) (bool, error) {
	cmd := exec.Command(shellOr(shell), "-ec", line)
	cmd.Dir = dir
	cmd.Env = env
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if os.Getenv("DEPLOYABLE_DEBUG") != "" && buf.Len() > 0 {
		w := &PrefixWriter{prefix: fmt.Sprintf("    %s | ", prefix)}
		w.Write(buf.Bytes())
		w.Flush()
	}
	if err == nil {
		return true, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return false, nil
	}
	return false, fmt.Errorf("cannot run guard %q: %w", line, err)
}

// guardVerdict evaluates when/unless and says whether to run, plus why not.
func Guard(shell, prefix, dir string, env []string, when, unless string) (run bool, why string, err error) {
	if when != "" {
		ok, err := check(shell, prefix, dir, env, when)
		if err != nil {
			return false, "", err
		}
		if !ok {
			return false, fmt.Sprintf("when: %s (not met)", OneLine(when)), nil
		}
	}
	if unless != "" {
		ok, err := check(shell, prefix, dir, env, unless)
		if err != nil {
			return false, "", err
		}
		if ok {
			return false, fmt.Sprintf("unless: %s (already satisfied)", OneLine(unless)), nil
		}
	}
	return true, "", nil
}

// oneLine shortens a multi-line command to its first line for log output.
func OneLine(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if i := strings.IndexByte(cmd, '\n'); i >= 0 {
		return cmd[:i] + " ..."
	}
	return cmd
}
