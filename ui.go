package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"syscall"
)

// Colors and error formatting. Everything here is plain ANSI SGR, switched
// off automatically when the output is not a terminal, when NO_COLOR is set,
// when TERM=dumb, or with --no-color. FORCE_COLOR / CLICOLOR_FORCE force it on.

var (
	colorOut = detectColor(os.Stdout)
	colorErr = detectColor(os.Stderr)
)

func detectColor(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	for _, k := range []string{"FORCE_COLOR", "CLICOLOR_FORCE"} {
		if v := os.Getenv(k); v != "" && v != "0" {
			return true
		}
	}
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	return isTerminal(f)
}

func sgr(on bool, code, s string) string {
	if !on || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// out-side (stdout) styles
func bold(s string) string   { return sgr(colorOut, "1", s) }
func dim(s string) string    { return sgr(colorOut, "2", s) }
func red(s string) string    { return sgr(colorOut, "31", s) }
func green(s string) string  { return sgr(colorOut, "32", s) }
func yellow(s string) string { return sgr(colorOut, "33", s) }
func cyan(s string) string   { return sgr(colorOut, "36", s) }

// paint styles one log line by its shape. It only ever adds escape codes
// around text; with colors off it returns the line unchanged.
func paint(line string) string {
	if !colorOut || line == "" {
		return line
	}
	trimmed := strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(trimmed)]
	switch {
	case strings.HasPrefix(trimmed, "==> "):
		rest := trimmed[4:]
		if strings.Contains(rest, "nothing to do") {
			return indent + dim("==> "+rest)
		}
		return indent + bold(cyan("==>")) + " " + bold(rest)
	case strings.HasPrefix(trimmed, "Apply complete."):
		return indent + bold(green(trimmed))
	case strings.HasPrefix(trimmed, "Nothing to do."):
		return indent + green(trimmed)
	case strings.HasPrefix(trimmed, "Plan: "):
		return indent + bold("Plan:") + trimmed[5:]
	case strings.Contains(line, " - skipped "), strings.HasPrefix(trimmed, "[no-systemd]"):
		return dim(line)
	case strings.HasPrefix(trimmed, "+ "):
		return indent + green("+") + trimmed[1:]
	case strings.HasPrefix(trimmed, "- "):
		return indent + red("-") + trimmed[1:]
	case strings.HasPrefix(trimmed, "~ "):
		return indent + yellow("~") + trimmed[1:]
	case indent == "" && strings.HasSuffix(trimmed, ":"):
		return bold(trimmed) // "service foo:" headers in a plan
	}
	r := strings.NewReplacer(
		"FAILED:", bold(red("FAILED:")),
		"WARNING:", bold(yellow("WARNING:")),
		": + ", ": "+green("+")+" ",
		": - ", ": "+red("-")+" ",
		": ~ ", ": "+yellow("~")+" ",
		"up to date", green("up to date"),
		"not in spec", yellow("not in spec"),
		"is running again", green("is running again"),
		": live on release", ": "+green("live")+" on release",
		"restoring previous", yellow("restoring previous"),
		"cleaning up", yellow("cleaning up"),
		"already built", dim("already built"),
	)
	return r.Replace(line)
}

// logCmd announces a command about to run: "    prefix $ command".
func logCmd(prefix, line string) {
	fmt.Println("    " + dim(prefix) + " " + bold(green("$")) + " " + line)
}

var tableWords = map[string]func(string) string{
	"active": green, "ok": green, "inactive": red, "missing": red,
	"modified": yellow, "files-only": dim,
}

var tableCell = regexp.MustCompile(`(^|  )(active|inactive|ok|missing|modified|files-only)(  |$)`)

// paintTable colors an already aligned (tabwriter) table: a bold header and
// state words. It runs after alignment so escape codes cannot skew columns.
func paintTable(s string) string {
	if !colorOut {
		return s
	}
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		if i == 0 {
			lines[i] = bold(l)
			continue
		}
		lines[i] = tableCell.ReplaceAllStringFunc(l, func(m string) string {
			sub := tableCell.FindStringSubmatch(m)
			return sub[1] + tableWords[sub[2]](sub[2]) + sub[3]
		})
	}
	return strings.Join(lines, "\n") + "\n"
}

// ---- failed commands ---------------------------------------------------

const tailLines = 8

// cmdError is a command that ran and failed (or could not start). Its text is
// the same as before it was a type; the extra fields feed formatError.
type cmdError struct {
	Prefix string   // "command failed: " or ""
	Cmd    string   // the command line
	Err    error    // usually *exec.ExitError
	Tail   []string // last lines of its output
}

func (e *cmdError) Error() string { return e.Prefix + e.Cmd + ": " + e.Err.Error() }
func (e *cmdError) Unwrap() error { return e.Err }

func (e *cmdError) exitCode() (int, bool) {
	var ee *exec.ExitError
	if errors.As(e.Err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 0, false
		}
		return ee.ExitCode(), true
	}
	return 0, false
}

// ---- error formatting --------------------------------------------------

// errFrames splits a wrapped error into its context frames (outermost first)
// and the innermost error. Each frame is the text a layer added in front of
// the error it wraps, e.g. "task env-files failed".
func errFrames(err error) (frames []string, leaf error) {
	cur := err
	for {
		if _, ok := cur.(*cmdError); ok {
			return frames, cur
		}
		next := errors.Unwrap(cur)
		if next == nil {
			return frames, cur
		}
		msg, inner := cur.Error(), next.Error()
		if !strings.HasSuffix(msg, inner) {
			return frames, cur
		}
		if p := strings.TrimRight(strings.TrimSuffix(msg, inner), ": "); p != "" {
			frames = append(frames, p)
		}
		cur = next
	}
}

func hintFor(leaf error) string {
	ce, ok := leaf.(*cmdError)
	if !ok {
		return ""
	}
	if code, ok := ce.exitCode(); ok {
		switch code {
		case 127:
			return "command not found; install it first (for example via packages = [...] in the spec)"
		case 126:
			return "command found but not executable; check its file mode and interpreter line"
		}
	}
	if noInput || !stdinIsTerminal() {
		for _, l := range ce.Tail {
			low := strings.ToLower(l)
			if strings.Contains(low, "terminal") || strings.Contains(low, "tty") || strings.Contains(low, "interactive") {
				return "this step wants a terminal and deployable has none (piped input or --no-input); run `deployable apply` directly in a terminal"
			}
		}
	}
	return ""
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

// formatError renders an error as a short, labelled block for stderr.
func formatError(err error) string {
	st := func(code, s string) string { return sgr(colorErr, code, s) }
	label := func(s string) string { return st("2", fmt.Sprintf("  %-10s", s+":")) }
	indentLines := func(s string, n int) string {
		return strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n"+strings.Repeat(" ", n))
	}

	frames, leaf := errFrames(err)
	var b strings.Builder
	b.WriteString("\n" + st("1;31", "error:") + " ")
	ce, isCmd := leaf.(*cmdError)

	switch {
	case isCmd:
		title := "command failed"
		if len(frames) > 0 {
			title, frames = frames[0], frames[1:]
		}
		b.WriteString(st("1", title) + "\n")
		if len(frames) > 0 {
			b.WriteString(label("context") + strings.Join(frames, " > ") + "\n")
		}
		b.WriteString(label("command") + indentLines(ce.Cmd, 12) + "\n")
		result := ce.Err.Error()
		if code, ok := ce.exitCode(); ok {
			result = fmt.Sprintf("exited with status %d", code)
		}
		b.WriteString(label("result") + st("31", result) + "\n")
		if len(ce.Tail) > 0 {
			b.WriteString(label("output") + st("2", "(last lines)") + "\n")
			for _, l := range ce.Tail {
				b.WriteString("    " + st("2", "|") + " " + ansiRe.ReplaceAllString(l, "") + "\n")
			}
		}
	case len(frames) > 0:
		b.WriteString(st("1", frames[0]) + "\n")
		if len(frames) > 1 {
			b.WriteString(label("context") + strings.Join(frames[1:], " > ") + "\n")
		}
		b.WriteString(label("cause") + indentLines(leaf.Error(), 12) + "\n")
	default:
		b.WriteString(st("1", indentLines(leaf.Error(), 7)) + "\n")
	}
	if h := hintFor(leaf); h != "" {
		b.WriteString(label("hint") + st("33", h) + "\n")
	}
	return b.String()
}
