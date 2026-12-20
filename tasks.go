package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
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
func (t Task) selfConverging() bool {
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
func (t Task) deps() []string {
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
	return sortedKeys(set)
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (t Task) validate(services, all map[string]bool) error {
	if !nameRe.MatchString(t.Name) {
		return fmt.Errorf("task name %q must match %s", t.Name, nameRe)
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
func (t Task) hash() string {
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
	for _, l := range t.Run.hashLines() {
		fmt.Fprintf(h, "%s\n", l)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// TaskState is what deployable remembers about a task between runs.
type TaskState struct {
	Hash string            `json:"hash"`
	Seen map[string]string `json:"seen,omitempty"` // watched service -> release id at the last run
	At   time.Time         `json:"at"`
}

type taskPlan struct {
	T       Task
	Due     bool
	Changes []string // plan lines when due
	Skip    string   // why it is up to date when not due
}

func (c *Ctx) taskDir(t Task, ids map[string]string) string {
	if t.In == "" {
		return "/"
	}
	if id := ids[t.In]; id != "" && c.releaseComplete(t.In, id) {
		return c.releaseDir(t.In, id)
	}
	return "/"
}

func (c *Ctx) taskEnv(t Task, ids map[string]string) []string {
	env := os.Environ()
	if os.Getenv("HOME") == "" {
		env = append(env, "HOME=/root")
	}
	keys := make([]string, 0, len(t.Env))
	for k := range t.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+t.Env[k])
	}
	env = append(env, "ONEBOX_TASK="+t.Name)
	if t.In != "" {
		env = append(env, "ONEBOX_SERVICE="+t.In, "ONEBOX_RELEASE_DIR="+c.releaseDir(t.In, ids[t.In]))
	}
	return env
}

// taskDue decides whether a task should run now, and why or why not.
// It evaluates guards, so it runs commands: guards must be read-only.
//
// The trigger depends on how the task is declared:
//
//	watch           -> due when a watched service has a new release (or the task changed)
//	task guards     -> the guards alone decide, every time
//	all steps guarded -> due when at least one step's guards let it run
//	otherwise       -> due once, and again only when its definition changes
//
// With watch, guards still apply as a filter on top.
func (c *Ctx) taskDue(t Task, st *State, ids map[string]string) (bool, string, error) {
	ts := st.Tasks[t.Name]
	guarded := t.When != "" || t.Unless != ""
	trigger := ""
	switch {
	case len(t.Watch) > 0:
		var changed []string
		for _, w := range t.Watch {
			if ts == nil || ts.Seen[w] != ids[w] {
				changed = append(changed, w)
			}
		}
		if ts != nil && ts.Hash != t.hash() {
			changed = append(changed, "the task definition")
		}
		if len(changed) == 0 {
			return false, "watched releases unchanged since the last run", nil
		}
		trigger = "changed: " + strings.Join(changed, ", ")
	case guarded:
		// the guards are the trigger
	case t.selfConverging():
		for _, st := range t.Run {
			shell := st.Shell
			if shell == "" {
				shell = t.Shell
			}
			run, _, err := guardVerdict(shell, "task "+t.Name, c.taskDir(t, ids), c.taskEnv(t, ids), st.When, st.Unless)
			if err != nil {
				return false, "", fmt.Errorf("task %s: %w", t.Name, err)
			}
			if run {
				return true, "needed: " + st.label(), nil
			}
		}
		return false, "every step is already satisfied", nil
	default:
		switch {
		case ts == nil:
			return true, "first run", nil
		case ts.Hash != t.hash():
			return true, "definition changed", nil
		}
		return false, "already ran, definition unchanged", nil
	}
	run, why, err := guardVerdict(t.Shell, "task "+t.Name, c.taskDir(t, ids), c.taskEnv(t, ids), t.When, t.Unless)
	if err != nil {
		return false, "", fmt.Errorf("task %s: %w", t.Name, err)
	}
	if !run {
		return false, why, nil
	}
	if trigger != "" {
		return true, trigger, nil
	}
	if t.Unless != "" {
		return true, "unless: " + oneLine(t.Unless) + " (not satisfied)", nil
	}
	return true, "when: " + oneLine(t.When) + " (met)", nil
}

func (c *Ctx) planTask(t Task, st *State, ids map[string]string) (taskPlan, error) {
	tp := taskPlan{T: t}
	due, why, err := c.taskDue(t, st, ids)
	if err != nil {
		return tp, err
	}
	if due {
		tp.Due = true
		tp.Changes = []string{"+ run: " + why}
	} else {
		tp.Skip = why
	}
	return tp, nil
}

// runTask executes a task (re-deciding at run time, since earlier steps of
// this same apply may have changed the answer) and records it.
func (c *Ctx) runTask(t Task, st *State, ids map[string]string) error {
	due, why, err := c.taskDue(t, st, ids)
	if err != nil {
		return err
	}
	if !due {
		logf("==> task %s: nothing to do (%s)", t.Name, why)
		return nil
	}
	logf("==> task %s (%s)", t.Name, why)
	dir := c.taskDir(t, ids)
	if t.In != "" {
		dir = c.currentLink(t.In)
	}
	if err := runSteps("task "+t.Name, dir, c.taskEnv(t, ids), t.Run, t.Shell); err != nil {
		return fmt.Errorf("task %s failed: %w", t.Name, err)
	}
	ts := &TaskState{Hash: t.hash(), At: time.Now().UTC()}
	if len(t.Watch) > 0 {
		ts.Seen = map[string]string{}
		for _, w := range t.Watch {
			ts.Seen[w] = ids[w]
		}
	}
	st.Tasks[t.Name] = ts
	return c.SaveState(st)
}
