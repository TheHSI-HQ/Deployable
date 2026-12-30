package spec

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// LoadSpec loads a spec from a local file, an http(s) URL pointing at a TOML
// file, or a git repo: "https://host/org/repo.git//path/app.toml#ref"
// (path defaults to deployable.toml, ref defaults to the default branch).
func Load(src string) (*Spec, error) {
	data, err := readSpecBytes(src)
	if err != nil {
		return nil, err
	}
	return Parse(data, src)
}

// Parse decodes and validates spec text. src only names it in errors.
func Parse(data []byte, src string) (*Spec, error) {
	text, err := expandVars(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	var sp Spec
	md, err := toml.Decode(text, &sp)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", src, err)
	}
	var unknown []string
	for _, k := range md.Undecoded() {
		if insideSteps(k) { // validated by Steps.UnmarshalTOML itself
			continue
		}
		unknown = append(unknown, k.String())
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("unknown keys in spec: %s", strings.Join(unknown, ", "))
	}
	if err := sp.applyTemplates(); err != nil {
		return nil, err
	}
	if err := sp.Validate(); err != nil {
		return nil, err
	}
	return &sp, nil
}

// insideSteps reports whether a key lies inside a Steps value (build,
// pre_start, a task's run), which the TOML library cannot see into.
func insideSteps(k toml.Key) bool {
	switch {
	case len(k) >= 3 && k[0] == "service" && (k[1] == "build" || k[1] == "pre_start"):
		return true
	case len(k) >= 3 && k[0] == "task" && k[1] == "run":
		return true
	case len(k) >= 4 && k[0] == "template" && (k[2] == "build" || k[2] == "pre_start"):
		return true
	}
	return false
}

var varRefRe = regexp.MustCompile(`\{\{\s*vars\.([A-Za-z0-9_-]+)\s*\}\}`)

// expandVars replaces {{vars.NAME}} with the value from [vars] throughout the
// spec text, before it is parsed (except on full-line comments). Values are restricted to characters that
// cannot break out of a TOML string.
func expandVars(text string) (string, error) {
	var head struct {
		Vars map[string]string `toml:"vars"`
	}
	if _, err := toml.Decode(text, &head); err != nil {
		return "", fmt.Errorf("parse: %w", err)
	}
	for k, v := range head.Vars {
		if !varNameRe.MatchString(k) {
			return "", fmt.Errorf("vars.%s: name must match %s", k, varNameRe)
		}
		if strings.ContainsAny(v, "\"'\\{}") || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 }) >= 0 {
			return "", fmt.Errorf("vars.%s: value must not contain quotes, backslashes, braces or control characters", k)
		}
	}
	var missing string
	expand := func(line string) string {
		return varRefRe.ReplaceAllStringFunc(line, func(m string) string {
			name := varRefRe.FindStringSubmatch(m)[1]
			v, ok := head.Vars[name]
			if !ok && missing == "" {
				missing = name
			}
			return v
		})
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		// Full-line comments are left alone, so they can mention the syntax.
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		lines[i] = expand(l)
	}
	if missing != "" {
		return "", fmt.Errorf("{{vars.%s}} is used but not defined in [vars]", missing)
	}
	return strings.Join(lines, "\n"), nil
}

var varNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func readSpecBytes(src string) ([]byte, error) {
	if strings.Contains(src, ".git") && (strings.HasSuffix(src, ".git") || strings.Contains(src, ".git//") || strings.Contains(src, ".git#")) {
		return readSpecFromGit(src)
	}
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		c := &http.Client{Timeout: 60 * time.Second}
		resp, err := c.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
		}
		return io.ReadAll(resp.Body)
	}
	return os.ReadFile(src)
}

func readSpecFromGit(src string) ([]byte, error) {
	ref := ""
	if i := strings.LastIndex(src, "#"); i >= 0 {
		src, ref = src[:i], src[i+1:]
	}
	path := "deployable.toml"
	if i := strings.Index(src, ".git//"); i >= 0 {
		path = src[i+len(".git//"):]
		src = src[:i+len(".git")]
	}
	tmp, err := os.MkdirTemp("", "deployable-spec-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	args := []string{"clone", "-q", "--depth", "1"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, src, tmp)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git clone %s: %v\n%s", src, err, out)
	}
	return os.ReadFile(filepath.Join(tmp, path))
}
