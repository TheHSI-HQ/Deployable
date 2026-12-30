package engine

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"deployable/internal/spec"
	"deployable/internal/system"
	"deployable/internal/ui"
)

type Plan struct {
	Missing     []string
	Upgrade     []string // installed packages to upgrade (--upgrade-packages)
	Mgr         *system.PkgMgr
	Services    []svcPlan
	IDs         map[string]string // service -> planned release id
	Files       []filePlan
	Tasks       []taskPlan
	Orphans     []string // services in state but not in spec
	OrphanFiles []string // files in state but not in spec
	OrphanTasks []string // tasks in state but not in spec
	AutoUpdate  string   // change to the auto-update timer, "" if none
}

// Empty reports whether apply would do nothing. Orphans only count when
// --prune was given; otherwise they are merely reported.
func (p *Plan) Empty(prune bool) bool {
	if len(p.Missing) > 0 || len(p.Upgrade) > 0 || p.AutoUpdate != "" {
		return false
	}
	if prune && (len(p.Orphans) > 0 || len(p.OrphanFiles) > 0 || len(p.OrphanTasks) > 0) {
		return false
	}
	for _, s := range p.Services {
		if len(s.Changes) > 0 {
			return false
		}
	}
	for _, f := range p.Files {
		if len(f.Changes) > 0 {
			return false
		}
	}
	for _, t := range p.Tasks {
		if t.Due {
			return false
		}
	}
	return true
}

// BuildPlan diffs the spec against recorded state and the filesystem.
// It only reads (git ls-remote, file stats, is-active); it changes nothing.
func (c *Ctx) BuildPlan(sp *spec.Spec, st *State) (*Plan, error) {
	p := &Plan{IDs: map[string]string{}}
	var err error
	p.Missing, p.Mgr, err = system.MissingPackages(sp.Packages)
	if err != nil {
		return nil, err
	}
	if c.UpgradePackages && p.Mgr != nil {
		missing := map[string]bool{}
		for _, m := range p.Missing {
			missing[m] = true
		}
		for _, pk := range sp.Packages {
			if !missing[pk] {
				p.Upgrade = append(p.Upgrade, pk)
			}
		}
	}
	if p.AutoUpdate, err = c.planAutoUpdate(sp); err != nil {
		return nil, err
	}
	ordered, err := sp.Ordered()
	if err != nil {
		return nil, err
	}
	hasUnit := map[string]bool{}
	isJob := map[string]bool{}
	known := map[string]bool{}
	for _, s := range ordered {
		isJob[s.Name] = len(s.Timer) > 0
		hasUnit[s.Name] = !s.IsFilesOnly()
		known[s.Name] = true
	}
	for _, s := range ordered {
		rev, err := ResolveRev(s, c.gitEnv(s.Name)...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", s.Name, err)
		}
		id := ReleaseID(s, rev)
		p.IDs[s.Name] = id
		var deps []string
		for _, d := range s.After {
			if hasUnit[d] {
				deps = append(deps, mainUnit(d, isJob[d]))
			}
		}
		unit := c.RenderUnit(s, deps)
		if err := checkCalendar(s); err != nil {
			return nil, err
		}
		timer := RenderTimer(s)
		var live *Deployment
		if ss := st.Services[s.Name]; ss != nil {
			live = ss.Live()
		}
		pl := svcPlan{Svc: s, Rev: rev, ID: id, Unit: unit, Timer: timer, Live: live}

		if !c.releaseComplete(s.Name, id) {
			pl.Changes = append(pl.Changes, fmt.Sprintf("+ build release %s (%s)", id, short(rev)))
		}
		releaseChanged := live == nil || live.ID != id
		unitChanged := live == nil || live.Unit != unit
		linkOK := false
		if t, err := os.Readlink(c.currentLink(s.Name)); err == nil && t == c.releaseDir(s.Name, id) {
			linkOK = true
		}
		switch {
		case live == nil:
			pl.Changes = append(pl.Changes, "+ deploy new service")
		case releaseChanged:
			pl.Changes = append(pl.Changes, fmt.Sprintf("~ switch release %s -> %s", live.ID, id))
		case !linkOK:
			pl.Changes = append(pl.Changes, "~ repoint current symlink")
		}
		if unitChanged && live != nil {
			pl.Changes = append(pl.Changes, "~ update systemd unit")
		}
		if live != nil && live.Timer != timer {
			pl.Changes = append(pl.Changes, "~ update systemd timer")
		}
		if unit != "" && live != nil && !releaseChanged && !unitChanged && live.Timer == timer && linkOK &&
			!c.Init.IsActive(mainUnit(s.Name, timer != "")) {
			pl.Changes = append(pl.Changes, "~ restart (unit not active)")
		}
		p.Services = append(p.Services, pl)
	}
	for _, f := range sp.Files {
		fp, err := c.planFile(f, p.IDs, known)
		if err != nil {
			return nil, err
		}
		p.Files = append(p.Files, fp)
	}
	for _, t := range sp.Tasks {
		tp, err := c.planTask(t, st, p.IDs)
		if err != nil {
			return nil, err
		}
		p.Tasks = append(p.Tasks, tp)
	}
	inSpec := map[string]bool{}
	for _, s := range sp.Services {
		inSpec[s.Name] = true
	}
	for name := range st.Services {
		if !inSpec[name] {
			p.Orphans = append(p.Orphans, name)
		}
	}
	sort.Strings(p.Orphans)
	fileInSpec := map[string]bool{}
	for _, f := range sp.Files {
		fileInSpec[f.Path] = true
	}
	for path := range st.Files {
		if !fileInSpec[path] {
			p.OrphanFiles = append(p.OrphanFiles, path)
		}
	}
	sort.Strings(p.OrphanFiles)
	taskInSpec := map[string]bool{}
	for _, t := range sp.Tasks {
		taskInSpec[t.Name] = true
	}
	for name := range st.Tasks {
		if !taskInSpec[name] {
			p.OrphanTasks = append(p.OrphanTasks, name)
		}
	}
	sort.Strings(p.OrphanTasks)
	return p, nil
}

func (p *Plan) Print(prune bool) {
	if len(p.Missing) > 0 {
		ui.Logf("packages: + install %s", strings.Join(p.Missing, ", "))
	}
	if len(p.Upgrade) > 0 {
		ui.Logf("packages: ~ upgrade %s (if newer versions are available)", strings.Join(p.Upgrade, ", "))
	}
	changed := 0
	for _, s := range p.Services {
		if len(s.Changes) == 0 {
			ui.Logf("service %s: up to date (release %s)", s.Svc.Name, s.ID)
			continue
		}
		changed++
		ui.Logf("service %s:", s.Svc.Name)
		for _, c := range s.Changes {
			ui.Logf("  %s", c)
		}
	}
	for _, f := range p.Files {
		if len(f.Changes) == 0 {
			ui.Logf("file %s: up to date", f.F.Path)
			continue
		}
		changed++
		ui.Logf("file %s:", f.F.Path)
		for _, c := range f.Changes {
			ui.Logf("  %s", c)
		}
	}
	for _, t := range p.Tasks {
		if !t.Due {
			ui.Logf("task %s: up to date (%s)", t.T.Name, t.Skip)
			continue
		}
		changed++
		ui.Logf("task %s:", t.T.Name)
		for _, c := range t.Changes {
			ui.Logf("  %s", c)
		}
	}
	for _, o := range p.Orphans {
		if prune {
			ui.Logf("service %s: - remove (not in spec)", o)
		} else {
			ui.Logf("service %s: not in spec (kept; use --prune to remove)", o)
		}
	}
	for _, o := range p.OrphanFiles {
		if prune {
			ui.Logf("file %s: - remove (not in spec)", o)
		} else {
			ui.Logf("file %s: not in spec (kept; use --prune to remove)", o)
		}
	}
	for _, o := range p.OrphanTasks {
		if prune {
			ui.Logf("task %s: - forget (not in spec)", o)
		} else {
			ui.Logf("task %s: not in spec (history kept; use --prune to forget)", o)
		}
	}
	unchanged := len(p.Services) + len(p.Files) + len(p.Tasks) - changed
	if p.AutoUpdate != "" {
		changed++
		ui.Logf("auto-update:")
		ui.Logf("  %s", p.AutoUpdate)
	}
	ui.Logf("\nPlan: %d resource(s) to change, %d unchanged.", changed, unchanged)
}

// Apply runs: packages -> files without dependencies -> tasks and services in
// dependency order, each followed by the files that were waiting on it.
func (c *Ctx) Apply(sp *spec.Spec, st *State, p *Plan, prune bool) error {
	if len(p.Missing) > 0 {
		ui.Logf("==> installing packages: %s", strings.Join(p.Missing, " "))
		if err := p.Mgr.Install(p.Missing); err != nil {
			return fmt.Errorf("package install: %w", err)
		}
	}
	if len(p.Upgrade) > 0 {
		ui.Logf("==> upgrading packages: %s", strings.Join(p.Upgrade, " "))
		if err := p.Mgr.Upgrade(p.Upgrade); err != nil {
			return fmt.Errorf("package upgrade: %w", err)
		}
	}
	known := map[string]bool{}
	for _, s := range sp.Services {
		known[s.Name] = true
	}
	done := map[string]bool{}
	applied := map[string]bool{}
	runFiles := func() error {
		for _, fp := range p.Files {
			if applied[fp.F.Path] {
				continue
			}
			ready := true
			for _, d := range fp.F.Deps() {
				if !done[d] {
					ready = false
					break
				}
			}
			if !ready {
				continue
			}
			applied[fp.F.Path] = true
			if err := c.applyFile(fp.F, p.IDs, known, st); err != nil {
				return fmt.Errorf("file %s: %w", fp.F.Path, err)
			}
		}
		return nil
	}
	if err := runFiles(); err != nil {
		return err
	}
	nodes, err := sp.OrderedNodes()
	if err != nil {
		return err
	}
	svcPlans := map[string]svcPlan{}
	for _, s := range p.Services {
		svcPlans[s.Svc.Name] = s
	}
	tasks := map[string]spec.Task{}
	for _, t := range sp.Tasks {
		tasks[t.Name] = t
	}
	for _, n := range nodes {
		if n.Task {
			if err := c.runTask(tasks[n.Name], st, p.IDs); err != nil {
				return err
			}
		} else {
			s := svcPlans[n.Name]
			if len(s.Changes) > 0 {
				if err := c.deploy(s, st, sp.Settings.KeepReleases); err != nil {
					return fmt.Errorf("service %s: %w", s.Svc.Name, err)
				}
			}
			c.gcService(s.Svc.Name, st.Services[s.Svc.Name])
		}
		done[n.Name] = true
		if err := runFiles(); err != nil {
			return err
		}
	}
	if prune {
		if len(p.OrphanTasks) > 0 {
			for _, name := range p.OrphanTasks {
				ui.Logf("==> forgetting task %s", name)
				delete(st.Tasks, name)
			}
			if err := c.SaveState(st); err != nil {
				return err
			}
		}
		for _, o := range p.Orphans {
			c.removeService(o, st)
		}
		for _, path := range p.OrphanFiles {
			if err := c.removeManagedFile(path, st); err != nil {
				return fmt.Errorf("file %s: %w", path, err)
			}
		}
	}
	return nil
}
