package engine

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"text/tabwriter"
	"time"

	"deployable/internal/fsutil"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

type svcPlan struct {
	Svc     spec.Service
	Rev, ID string
	Unit    string
	Timer   string
	Live    *Deployment
	Changes []string
}

func (c *Ctx) deploy(p svcPlan, st *State, keep int) error {
	s := p.Svc
	ui.Logf("==> %s", s.Name)
	if s.EnvFile != "" && !s.IsFilesOnly() && !fsutil.PathExists(s.EnvFile) {
		return fmt.Errorf("env_file %s does not exist (create it, mode 0600, before deploying)", s.EnvFile)
	}
	if err := c.PrepareRelease(s, p.Rev, p.ID); err != nil {
		return err
	}
	releaseChanged := p.Live == nil || p.Live.ID != p.ID
	if releaseChanged && len(s.PreStart) > 0 {
		dir := c.releaseDir(s.Name, p.ID)
		if err := runSteps(s.Name, dir, buildEnv(s, dir), s.PreStart, ""); err != nil {
			return fmt.Errorf("pre_start failed (old release still running): %w", err)
		}
	}
	target := &Deployment{ID: p.ID, Rev: p.Rev, Unit: p.Unit, Timer: p.Timer, At: time.Now().UTC(),
		HealthURL: s.HealthURL, HealthTimeout: s.HealthTimeout}
	ui.Logf("  %s: activating release %s", s.Name, p.ID)
	if err := c.activate(s.Name, target, p.Live); err != nil {
		ui.Logf("  %s: FAILED: %v", s.Name, err)
		c.restore(s.Name, p.Live, target)
		return err
	}
	ss := st.Services[s.Name]
	if ss == nil {
		ss = &SvcState{}
		st.Services[s.Name] = ss
	}
	if p.Live != nil && p.Live.ID == target.ID && p.Live.Unit == target.Unit && p.Live.Timer == target.Timer {
		ss.History[len(ss.History)-1] = *target
	} else {
		ss.History = append(ss.History, *target)
	}
	if n := keep + 1; len(ss.History) > n {
		ss.History = ss.History[len(ss.History)-n:]
	}
	ui.Logf("  %s: live on release %s", s.Name, p.ID)
	return c.SaveState(st)
}

// activate makes target the live deployment: write unit, flip the symlink
// atomically, restart, wait for health. prev is only used to know whether a
// previously installed unit must be removed.
func (c *Ctx) activate(svc string, t, prev *Deployment) error {
	u := unitName(svc)
	switch {
	case t.Timer != "" && prev != nil && prev.Timer == "" && prev.Unit != "":
		// long-running service -> job: stop it while its unit still has [Install]
		_ = c.Init.Stop(u)
		_ = c.Init.Disable(u)
	case t.Timer == "" && prev != nil && prev.Timer != "":
		c.removeTimer(svc)
	}
	if t.Unit != "" {
		if err := fsutil.WriteFileAtomic(filepath.Join(c.UnitDir, u), []byte(t.Unit), 0o644); err != nil {
			return err
		}
	} else if prev != nil && prev.Unit != "" {
		c.removeUnit(svc)
	}
	if t.Timer != "" {
		if err := fsutil.WriteFileAtomic(filepath.Join(c.UnitDir, timerName(svc)), []byte(t.Timer), 0o644); err != nil {
			return err
		}
	}
	if err := c.flipLink(svc, t.ID); err != nil {
		return err
	}
	if t.Unit == "" {
		return nil
	}
	if err := c.Init.DaemonReload(); err != nil {
		return err
	}
	if t.Timer != "" {
		// Only the timer is enabled and (re)started; deploying does not run the job.
		u = timerName(svc)
	}
	if err := c.Init.Enable(u); err != nil {
		return err
	}
	if err := c.Init.Restart(u); err != nil {
		return err
	}
	if t.Timer != "" {
		if !c.Init.IsActive(u) {
			c.Init.Diagnose(u)
			return fmt.Errorf("%s is not active (check the [service.timer] values)", u)
		}
		return nil
	}
	return c.waitHealthy(u, t)
}

// restore puts prev back after a failed activation (or tears down a failed first deploy).
func (c *Ctx) restore(svc string, prev, failed *Deployment) {
	if prev == nil {
		ui.Logf("  %s: first deploy failed, cleaning up", svc)
		c.removeUnit(svc)
		os.RemoveAll(filepath.Join(c.OptDir, svc))
		return
	}
	ui.Logf("  %s: restoring previous release %s", svc, prev.ID)
	if err := c.activate(svc, prev, failed); err != nil {
		ui.Logf("  %s: WARNING: restore also failed: %v", svc, err)
		return
	}
	ui.Logf("  %s: previous release is running again", svc)
}

func (c *Ctx) waitHealthy(unit string, t *Deployment) error {
	timeout := 30 * time.Second
	if d, err := time.ParseDuration(t.HealthTimeout); err == nil && d > 0 {
		timeout = d
	}
	settle := time.Duration(c.SettleSec) * time.Second
	if settle > timeout/2 {
		settle = timeout / 2
	}
	deadline := time.Now().Add(timeout)
	var activeSince time.Time
	cl := &http.Client{Timeout: 3 * time.Second}
	for time.Now().Before(deadline) {
		if !c.Init.IsActive(unit) {
			activeSince = time.Time{}
		} else if activeSince.IsZero() {
			activeSince = time.Now()
		}
		if !activeSince.IsZero() && time.Since(activeSince) >= settle {
			if t.HealthURL == "" {
				return nil
			}
			if resp, err := cl.Get(t.HealthURL); err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 400 {
					return nil
				}
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	c.Init.Diagnose(unit)
	if t.HealthURL != "" {
		return fmt.Errorf("%s not healthy within %s (checking %s)", unit, timeout, t.HealthURL)
	}
	return fmt.Errorf("%s did not stay active within %s", unit, timeout)
}

func (c *Ctx) flipLink(svc, id string) error {
	dir := filepath.Join(c.OptDir, svc)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".current.tmp")
	os.Remove(tmp)
	if err := os.Symlink(c.releaseDir(svc, id), tmp); err != nil {
		return err
	}
	return os.Rename(tmp, c.currentLink(svc)) // atomic replace
}

func (c *Ctx) removeTimer(svc string) {
	u := timerName(svc)
	path := filepath.Join(c.UnitDir, u)
	if !fsutil.PathExists(path) {
		return
	}
	_ = c.Init.Stop(u)
	_ = c.Init.Disable(u)
	os.Remove(path)
	_ = c.Init.DaemonReload()
}

func (c *Ctx) removeUnit(svc string) {
	c.removeTimer(svc)
	u := unitName(svc)
	path := filepath.Join(c.UnitDir, u)
	if !fsutil.PathExists(path) {
		return
	}
	_ = c.Init.Stop(u)
	_ = c.Init.Disable(u)
	os.Remove(path)
	_ = c.Init.DaemonReload()
}

// Rollback switches a service back to its previous deployment.
func (c *Ctx) Rollback(svc string, st *State) error {
	ss := st.Services[svc]
	if ss == nil || ss.Previous() == nil {
		return fmt.Errorf("service %s has no previous deployment to roll back to", svc)
	}
	live, prev := ss.Live(), ss.Previous()
	if !c.releaseComplete(svc, prev.ID) {
		return fmt.Errorf("previous release %s is no longer on disk", prev.ID)
	}
	liveCopy, prevCopy := *live, *prev
	ui.Logf("==> %s: rolling back %s -> %s", svc, liveCopy.ID, prevCopy.ID)
	if err := c.activate(svc, &prevCopy, &liveCopy); err != nil {
		c.restore(svc, &liveCopy, &prevCopy)
		return err
	}
	ss.History = ss.History[:len(ss.History)-1]
	ui.Logf("  %s: now on release %s", svc, prevCopy.ID)
	return c.SaveState(st)
}

// GC keeps each service's live release plus keep older ones.
func (c *Ctx) GC(keep int) error {
	st, err := c.LoadState()
	if err != nil {
		return err
	}
	for name, ss := range st.Services {
		if n := keep + 1; len(ss.History) > n {
			ss.History = ss.History[len(ss.History)-n:]
		}
		c.gcService(name, ss)
	}
	return c.SaveState(st)
}

// gcService removes release dirs of this service that are not in its history.
func (c *Ctx) gcService(svc string, ss *SvcState) {
	keep := map[string]bool{}
	if ss != nil {
		for _, d := range ss.History {
			keep[d.ID] = true
		}
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(svc) + `\.([0-9a-f]{10})$`)
	matches, _ := filepath.Glob(filepath.Join(c.OptDir, svc+".*"))
	for _, m := range matches {
		sub := re.FindStringSubmatch(filepath.Base(m))
		// Only touch directories we created (they carry our marker file).
		if sub == nil || keep[sub[1]] || !fsutil.PathExists(filepath.Join(m, markerFile)) {
			continue
		}
		ui.Logf("  gc: removing old release %s", filepath.Base(m))
		os.RemoveAll(m)
	}
}

func (c *Ctx) removeService(svc string, st *State) {
	ui.Logf("==> removing %s", svc)
	c.removeUnit(svc)
	os.RemoveAll(filepath.Join(c.OptDir, svc))
	c.gcService(svc, nil)
	ui.Logf("  note: data in /var/lib/%s (if any) was kept", svc)
	delete(st.Services, svc)
	_ = c.SaveState(st)
}

func (c *Ctx) Status(st *State) {
	names := make([]string, 0, len(st.Services))
	for n := range st.Services {
		names = append(names, n)
	}
	sort.Strings(names)
	var tbuf bytes.Buffer
	tw := tabwriter.NewWriter(&tbuf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "SERVICE\tRELEASE\tREV\tSTATE\tDEPLOYED\tHISTORY")
	for _, n := range names {
		l := st.Services[n].Live()
		if l == nil {
			continue
		}
		state := "files-only"
		if l.Unit != "" {
			state = "inactive"
			if c.Init.IsActive(mainUnit(n, l.Timer != "")) {
				state = "active"
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n", n, l.ID, short(l.Rev), state,
			l.At.Local().Format("2006-01-02 15:04"), len(st.Services[n].History))
	}
	tw.Flush()
	fmt.Print(ui.PaintTable(tbuf.String()))
}

func (c *Ctx) StatusFiles(st *State) {
	if len(st.Files) == 0 {
		return
	}
	paths := make([]string, 0, len(st.Files))
	for p := range st.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	fmt.Println()
	var tbuf bytes.Buffer
	tw := tabwriter.NewWriter(&tbuf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "FILE\tSHA256\tSTATE")
	for _, p := range paths {
		state := "ok"
		if b, err := os.ReadFile(p); err != nil {
			state = "missing"
		} else if fsutil.SHA256Hex(b) != st.Files[p].SHA256 {
			state = "modified"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", p, short(st.Files[p].SHA256), state)
	}
	tw.Flush()
	fmt.Print(ui.PaintTable(tbuf.String()))
}

func (c *Ctx) StatusTasks(st *State) {
	if len(st.Tasks) == 0 {
		return
	}
	names := make([]string, 0, len(st.Tasks))
	for n := range st.Tasks {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Println()
	var tbuf bytes.Buffer
	tw := tabwriter.NewWriter(&tbuf, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "TASK\tDEFINITION\tLAST RUN")
	for _, n := range names {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", n, short(st.Tasks[n].Hash), st.Tasks[n].At.Local().Format("2006-01-02 15:04"))
	}
	tw.Flush()
	fmt.Print(ui.PaintTable(tbuf.String()))
}
