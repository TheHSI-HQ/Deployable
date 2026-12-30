package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"

	"deployable/internal/fsutil"
)

// Task is a unit of work that is not tied to a release: create a user,
// provision a database, seed a config file. Unlike pre_start (which only runs
// when a release changes) a task is converged on every apply:
//
//   - with `when` / `unless` guards, it runs whenever the guards say so;
//   - if every step has its own guard, it runs whenever some step would;
//   - with `watch`, it runs when a watched service got a new release;
//   - otherwise it runs once, and again only if its definition changes.
//
// Tasks take part in `after` ordering like services do. A task with no
// dependencies runs before any service is deployed.
type Task struct {
	Name   string            `toml:"name"`
	Run    Steps             `toml:"run"`
	When   string            `toml:"when"`   // run only if this exits 0
	Unless string            `toml:"unless"` // skip if this exits 0
	Shell  string            `toml:"shell"`  // default shell of the task's steps
	After  []string          `toml:"after"`
	Watch  []string          `toml:"watch"` // services whose new release re-triggers the task
	In     string            `toml:"in"`    // run inside this service's release directory
	Env    map[string]string `toml:"env"`
}

// selfConverging reports whether every step carries its own guard. Such a
// task needs no trigger of its own: it is due exactly when some step would run.
func (t Task) SelfConverging() bool {
	if len(t.Run) == 0 {
		return false
	}
	for _, st := range t.Run {
		if st.When == "" && st.Unless == "" {
			return false
		}
	}
	return true
}

// deps are the services/tasks that must be done before this task runs.
func (t Task) Deps() []string {
	set := map[string]bool{}
	for _, a := range t.After {
		set[a] = true
	}
	for _, w := range t.Watch {
		set[w] = true
	}
	if t.In != "" {
		set[t.In] = true
	}
	return fsutil.SortedKeys(set)
}

func (t Task) validate(services, all map[string]bool) error {
	if !NameRe.MatchString(t.Name) {
		return fmt.Errorf("task name %q must match %s", t.Name, NameRe)
	}
	if len(t.Run) == 0 {
		return fmt.Errorf("task %s: run is required", t.Name)
	}
	if !validShell(t.Shell) {
		return fmt.Errorf("task %s: shell %q must be \"sh\" or \"bash\"", t.Name, t.Shell)
	}
	if err := t.Run.validate("task " + t.Name + ":"); err != nil {
		return err
	}
	for _, a := range t.After {
		if !all[a] {
			return fmt.Errorf("task %s: after references unknown service or task %q", t.Name, a)
		}
	}
	for _, w := range t.Watch {
		if !services[w] {
			return fmt.Errorf("task %s: watch references unknown service %q", t.Name, w)
		}
	}
	if t.In != "" && !services[t.In] {
		return fmt.Errorf("task %s: in references unknown service %q", t.Name, t.In)
	}
	return nil
}

// hash is the task's definition identity. Changing what a task does makes a
// "run once" task run again; ordering (after) is not part of it.
func (t Task) Hash() string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00%v\x00", t.Name, t.When, t.Unless, t.Shell, t.In, t.Watch)
	keys := make([]string, 0, len(t.Env))
	for k := range t.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, t.Env[k])
	}
	for _, l := range t.Run.HashLines() {
		fmt.Fprintf(h, "%s\n", l)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
