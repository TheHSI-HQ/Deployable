package ui

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestFormatErrorCommandFailure(t *testing.T) {
	colorErr = false
	ee := exec.Command("sh", "-c", "exit 3").Run()
	inner := &CmdError{Prefix: "command failed: ", Cmd: "false-ish", Err: ee, Tail: []string{"boom", "bang"}}
	err := fmt.Errorf("service web: %w", fmt.Errorf("pre_start failed: %w", inner))
	if !strings.Contains(err.Error(), "command failed: false-ish: exit status 3") {
		t.Fatalf("message changed: %s", err)
	}
	got := FormatError(err)
	for _, want := range []string{"error: service web", "context:  pre_start failed", "command:  false-ish", "exited with status 3", "| boom", "| bang"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}
func TestFormatErrorPlainChainAndHint(t *testing.T) {
	colorErr = false
	err := fmt.Errorf("task t failed: %w", fmt.Errorf("read spec: %w", os.ErrNotExist))
	got := FormatError(err)
	if !strings.Contains(got, "error: task t failed") || !strings.Contains(got, "cause:") || !strings.Contains(got, "context:  read spec") {
		t.Fatalf("unexpected:\n%s", got)
	}
	ee := exec.Command("sh", "-c", "exit 127").Run()
	if h := hintFor(&CmdError{Cmd: "x", Err: ee}); !strings.Contains(h, "not found") {
		t.Fatalf("hint = %q", h)
	}
}
func TestPaintOnlyWhenEnabled(t *testing.T) {
	colorOut = false
	if got := Paint("==> task a (first run)"); got != "==> task a (first run)" {
		t.Fatalf("colors off must not change text, got %q", got)
	}
	colorOut = true
	defer func() { colorOut = false }()
	if got := Paint("  + run: first run"); !strings.Contains(got, "\x1b[32m+") {
		t.Fatalf("plus not green: %q", got)
	}
	if got := Paint("    web | hello"); got != "    web | hello" {
		t.Fatalf("plain output line changed: %q", got)
	}
}
