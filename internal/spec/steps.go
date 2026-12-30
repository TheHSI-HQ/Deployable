package spec

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Step is one entry of build, pre_start or a task's run list. In a spec it is
// either a plain string (just a command) or an inline table that adds guards:
//
//	pre_start = [
//	  "echo plain command",
//	  { name = "init db", unless = "psql -lqt | grep -q mydb", run = "./deploy/init_db.sh" },
//	  { replace = "/opt/web", with = "/mnt/web", in = ["app/config.py"] },
//	]
type Step struct {
	Name     string   // label shown in the log
	Run      string   // shell command (exactly one of Run / Replace)
	When     string   // guard: run the step only if this exits 0
	Unless   string   // guard: skip the step if this exits 0
	Shell    string   // "sh" (default) or "bash"
	Replace  string   // literal text to find ...
	With     string   // ... and its replacement
	In       []string // files (globs, relative to the working dir) to patch
	Optional bool     // replace: a missing file or missing text is not an error
}

// Steps is a list of steps. A single string is accepted as a one-step list.
type Steps []Step

var stepKeys = []string{"in", "name", "optional", "replace", "run", "shell", "unless", "when", "with"}

// UnmarshalTOML accepts a string, or an array whose items are strings or
// inline tables. It validates keys itself (the TOML library cannot see inside
// a custom unmarshaler), so typos are still errors.
func (ss *Steps) UnmarshalTOML(data any) error {
	var items []any
	switch v := data.(type) {
	case string:
		items = []any{v}
	case []any:
		items = v
	case []map[string]any:
		for _, m := range v {
			items = append(items, m)
		}
	default:
		return fmt.Errorf("must be a command string or an array of steps, got %T", data)
	}
	out := make(Steps, 0, len(items))
	for i, it := range items {
		st, err := parseStep(it)
		if err != nil {
			return fmt.Errorf("step #%d: %w", i+1, err)
		}
		out = append(out, st)
	}
	*ss = out
	return nil
}

func parseStep(it any) (Step, error) {
	var st Step
	switch v := it.(type) {
	case string:
		st.Run = v
		return st, nil
	case map[string]any:
		for k, val := range v {
			str, isStr := val.(string)
			switch k {
			case "name":
				st.Name, _ = str, isStr
			case "run":
				st.Run, _ = str, isStr
			case "when":
				st.When, _ = str, isStr
			case "unless":
				st.Unless, _ = str, isStr
			case "shell":
				st.Shell, _ = str, isStr
			case "replace":
				st.Replace, _ = str, isStr
			case "with":
				st.With, _ = str, isStr
			case "optional":
				b, ok := val.(bool)
				if !ok {
					return st, fmt.Errorf("key %q must be true or false", k)
				}
				st.Optional = b
				continue
			case "in":
				switch iv := val.(type) {
				case string:
					st.In = []string{iv}
				case []any:
					for _, e := range iv {
						s, ok := e.(string)
						if !ok {
							return st, fmt.Errorf("key \"in\" must be a string or an array of strings")
						}
						st.In = append(st.In, s)
					}
				default:
					return st, fmt.Errorf("key \"in\" must be a string or an array of strings")
				}
				continue
			default:
				return st, fmt.Errorf("unknown key %q (valid: %s)", k, strings.Join(stepKeys, ", "))
			}
			if !isStr {
				return st, fmt.Errorf("key %q must be a string", k)
			}
		}
		return st, nil
	}
	return st, fmt.Errorf("must be a string or an inline table, got %T", it)
}

func validShell(s string) bool { return s == "" || s == "sh" || s == "bash" }

func (s Step) validate() error {
	if !validShell(s.Shell) {
		return fmt.Errorf("shell %q must be \"sh\" or \"bash\"", s.Shell)
	}
	switch {
	case s.Run != "" && s.Replace != "":
		return fmt.Errorf("set either run or replace, not both")
	case s.Run == "" && s.Replace == "":
		return fmt.Errorf("a step needs run (a command) or replace (text to patch)")
	case s.Replace != "" && len(s.In) == 0:
		return fmt.Errorf("replace needs in = [files]")
	case s.Run != "" && (s.With != "" || len(s.In) > 0 || s.Optional):
		return fmt.Errorf("with, in and optional only apply to replace steps")
	}
	for _, f := range s.In {
		if filepath.IsAbs(f) || strings.HasPrefix(filepath.Clean(f), "..") {
			return fmt.Errorf("in: %q must be relative and stay inside the release", f)
		}
	}
	return nil
}

func (ss Steps) validate(where string) error {
	for i, s := range ss {
		if err := s.validate(); err != nil {
			return fmt.Errorf("%s step #%d: %w", where, i+1, err)
		}
	}
	return nil
}

// plain reports whether the step is just a command with no extras.
func (s Step) plain() bool {
	return s.Replace == "" && s.When == "" && s.Unless == "" && s.Shell == "" && s.With == "" && len(s.In) == 0 && !s.Optional
}

// canonical is the step's identity for hashing. A plain command hashes to its
// own text, so release ids of specs that only use plain strings never change.
// The display name is deliberately not part of it.
func (s Step) canonical() string {
	if s.plain() {
		return s.Run
	}
	return fmt.Sprintf("step\x00run=%q\x00when=%q\x00unless=%q\x00shell=%q\x00replace=%q\x00with=%q\x00in=%q\x00optional=%v",
		s.Run, s.When, s.Unless, s.Shell, s.Replace, s.With, s.In, s.Optional)
}

// label is how a step is described in plan output and logs.
func (s Step) Label() string {
	switch {
	case s.Name != "":
		return s.Name
	case s.Replace != "":
		return fmt.Sprintf("replace %q in %s", s.Replace, strings.Join(s.In, ", "))
	}
	return s.Run
}

func (ss Steps) HashLines() []string {
	out := make([]string, len(ss))
	for i, s := range ss {
		out[i] = s.canonical()
	}
	return out
}
