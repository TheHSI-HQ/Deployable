package engine

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"deployable/internal/shell"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

// TaskState is what deployable remembers about a task between runs.
type TaskState struct {
	Hash string            `json:"hash"`
	Seen map[string]string `json:"seen,omitempty"` // watched service -> release id at the last run
	At   time.Time         `json:"at"`
}

type taskPlan struct {
	T       spec.Task
	Due     bool
	Changes []string // plan lines when due
	Skip    string   // why it is up to date when not due
}

func (c *Ctx) taskDir(t spec.Task, ids map[string]string) string {
	if t.In == "" {
		return "/"
	}
	if id := ids[t.In]; id != "" && c.releaseComplete(t.In, id) {
		return c.releaseDir(t.In, id)
	}
	return "/"
}

func (c *Ctx) taskEnv(t spec.Task, ids map[string]string) []string {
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
func (c *Ctx) taskDue(t spec.Task, st *State, ids map[string]string) (bool, string, error) {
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
		if ts != nil && ts.Hash != t.Hash() {
			changed = append(changed, "the task definition")
		}
		if len(changed) == 0 {
			return false, "watched releases unchanged since the last run", nil
		}
		trigger = "changed: " + strings.Join(changed, ", ")
	case guarded:
		// the guards are the trigger
	case t.SelfConverging():
		for _, st := range t.Run {
			sh := st.Shell
			if sh == "" {
				sh = t.Shell
			}
			run, _, err := shell.Guard(sh, "task "+t.Name, c.taskDir(t, ids), c.taskEnv(t, ids), st.When, st.Unless)
			if err != nil {
				return false, "", fmt.Errorf("task %s: %w", t.Name, err)
			}
			if run {
				return true, "needed: " + st.Label(), nil
			}
		}
		return false, "every step is already satisfied", nil
	default:
		switch {
		case ts == nil:
			return true, "first run", nil
		case ts.Hash != t.Hash():
			return true, "definition changed", nil
		}
		return false, "already ran, definition unchanged", nil
	}
	run, why, err := shell.Guard(t.Shell, "task "+t.Name, c.taskDir(t, ids), c.taskEnv(t, ids), t.When, t.Unless)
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
		return true, "unless: " + shell.OneLine(t.Unless) + " (not satisfied)", nil
	}
	return true, "when: " + shell.OneLine(t.When) + " (met)", nil
}

func (c *Ctx) planTask(t spec.Task, st *State, ids map[string]string) (taskPlan, error) {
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
func (c *Ctx) runTask(t spec.Task, st *State, ids map[string]string) error {
	due, why, err := c.taskDue(t, st, ids)
	if err != nil {
		return err
	}
	if !due {
		ui.Logf("==> task %s: nothing to do (%s)", t.Name, why)
		return nil
	}
	ui.Logf("==> task %s (%s)", t.Name, why)
	dir := c.taskDir(t, ids)
	if t.In != "" {
		dir = c.currentLink(t.In)
	}
	if err := runSteps("task "+t.Name, dir, c.taskEnv(t, ids), t.Run, t.Shell); err != nil {
		return fmt.Errorf("task %s failed: %w", t.Name, err)
	}
	ts := &TaskState{Hash: t.Hash(), At: time.Now().UTC()}
	if len(t.Watch) > 0 {
		ts.Seen = map[string]string{}
		for _, w := range t.Watch {
			ts.Seen[w] = ids[w]
		}
	}
	st.Tasks[t.Name] = ts
	return c.SaveState(st)
}
