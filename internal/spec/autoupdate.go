package spec

import (
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// AutoUpdate is the [auto_update] table: check a git repo on a timer and apply
// the spec found there when a branch moves or a newer tag appears.
type AutoUpdate struct {
	On       string `toml:"on" json:"on"` // "branch" or "tag"
	Repo     string `toml:"repo" json:"repo"`
	Branch   string `toml:"branch" json:"branch,omitempty"` // on = "branch"
	Tags     string `toml:"tags" json:"tags,omitempty"`     // on = "tag": glob, default "v*"
	File     string `toml:"file" json:"file"`               // spec path in the repo
	Interval string `toml:"interval" json:"interval"`       // default 5m, at least 1m
	Key      string `toml:"key" json:"key,omitempty"`       // a setup_deploykey name
	Prune    bool   `toml:"prune" json:"prune,omitempty"`   // like apply --prune
}

// AutoUpdateKeyUser stands for the update checker among the users of a deploy
// key. It cannot collide with a service: names never start with "_".
const AutoUpdateKeyUser = "_auto_update"

// Every returns the check interval.
func (a AutoUpdate) Every() time.Duration {
	d, _ := time.ParseDuration(a.Interval)
	return d
}

// SameRepo compares repo addresses, ignoring a trailing "/" or ".git".
func SameRepo(a, b string) bool {
	norm := func(r string) string { return strings.TrimSuffix(strings.TrimRight(r, "/"), ".git") }
	return norm(a) == norm(b)
}

// Followers are the services deployed from the auto-update repo without a ref
// of their own. They are pinned to the commit that triggered the update.
func (sp *Spec) Followers() []int {
	var out []int
	for i, s := range sp.Services {
		if sp.AutoUpdate != nil && s.Repo != "" && s.Ref == "HEAD" && SameRepo(s.Repo, sp.AutoUpdate.Repo) {
			out = append(out, i)
		}
	}
	return out
}

func (sp *Spec) validateAutoUpdate() error {
	a := sp.AutoUpdate
	if a == nil {
		return nil
	}
	bad := func(format string, args ...any) error {
		return fmt.Errorf("auto_update: "+format, args...)
	}
	if a.Repo == "" || strings.HasPrefix(a.Repo, "-") {
		return bad("repo is required")
	}
	switch a.On {
	case "branch":
		if a.Branch == "" || strings.HasPrefix(a.Branch, "-") || strings.ContainsAny(a.Branch, "*?[ \n") {
			return bad("on = \"branch\" needs branch = \"<name>\"")
		}
		if a.Tags != "" {
			return bad("tags only applies to on = \"tag\"")
		}
	case "tag":
		if a.Branch != "" {
			return bad("branch only applies to on = \"branch\"")
		}
		if a.Tags == "" {
			a.Tags = "v*"
		}
		if _, err := path.Match(a.Tags, ""); err != nil {
			return bad("tags: bad pattern %q", a.Tags)
		}
	default:
		return bad("on must be \"branch\" or \"tag\"")
	}
	if a.File == "" {
		a.File = "deployable.toml"
	}
	if filepath.IsAbs(a.File) || strings.HasPrefix(filepath.Clean(a.File), "..") {
		return bad("file must be a relative path inside the repo")
	}
	if a.Interval == "" {
		a.Interval = "5m"
	}
	if d, err := time.ParseDuration(a.Interval); err != nil || d < time.Minute {
		return bad("interval %q must be a duration of at least 1m", a.Interval)
	}
	if a.Key != "" {
		found := false
		for _, k := range sp.Keys {
			found = found || k.Name == a.Key || (k.Name == "" && a.Key == "default")
		}
		if !found || !IsSSHRepo(a.Repo) {
			return bad("key needs an ssh repo and a matching [[setup_deploykey]] name")
		}
	}
	return nil
}
