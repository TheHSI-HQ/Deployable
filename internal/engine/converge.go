package engine

import (
	"deployable/internal/spec"
	"deployable/internal/ui"
)

// Options selects what Converge does.
type Options struct {
	Apply bool // false: only plan
	Prune bool
	// Trigger is set for auto-update runs; nil looks it up if needed.
	Trigger *Trigger
}

// Converge plans and, with opt.Apply, applies the spec. For an apply the
// caller must hold c.Lock.
func (c *Ctx) Converge(sp *spec.Spec, opt Options) error {
	// Before the plan: planning already needs access to the repos.
	ready, err := c.SetupDeployKeys(sp, opt.Apply)
	if err != nil || !ready {
		return err
	}
	if err := c.follow(sp, opt.Trigger); err != nil {
		return err
	}
	st, err := c.LoadState()
	if err != nil {
		return err
	}
	p, err := c.BuildPlan(sp, st)
	if err != nil {
		return err
	}
	p.Print(opt.Prune)
	if !opt.Apply {
		return nil
	}
	if p.Empty(opt.Prune) {
		ui.Logf("Nothing to do.")
	} else {
		ui.Logf("")
		if err := c.Apply(sp, st, p, opt.Prune); err != nil {
			return err
		}
	}
	// Last, so a failed first apply never leaves a timer behind.
	if err := c.syncAutoUpdate(sp); err != nil {
		return err
	}
	ui.Logf("\nApply complete.")
	return nil
}
