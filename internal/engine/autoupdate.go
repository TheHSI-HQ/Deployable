package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"deployable/internal/fsutil"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

// "_" keeps these apart from service units, which are all "deployable-<name>".
const (
	autoService = "deployable_auto-update.service"
	autoTimer   = "deployable_auto-update.timer"
)

// maxAttempts bounds the retries of a commit that fails to apply.
const maxAttempts = 3

// autoState is <state-dir>/auto-update.json. It exists while auto-update is on.
type autoState struct {
	Config  spec.AutoUpdate `json:"config"`
	KeyPath string          `json:"key_path,omitempty"`

	Name     string `json:"name,omitempty"` // branch or tag last applied
	Rev      string `json:"rev,omitempty"`  // ... and its commit
	Failed   string `json:"failed_rev,omitempty"`
	Failures int    `json:"failures,omitempty"`
}

// sameSource reports whether progress recorded for a still means something for b.
func sameSource(a, b spec.AutoUpdate) bool {
	return a.On == b.On && a.Repo == b.Repo && a.Branch == b.Branch && a.Tags == b.Tags && a.File == b.File
}

func (c *Ctx) autoPath() string { return filepath.Join(c.StateDir, "auto-update.json") }

// loadAuto returns nil if auto-update is off.
func (c *Ctx) loadAuto() (*autoState, error) {
	b, err := os.ReadFile(c.autoPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	a := &autoState{}
	if err := json.Unmarshal(b, a); err != nil {
		return nil, fmt.Errorf("corrupt %s: %w", c.autoPath(), err)
	}
	return a, nil
}

func (c *Ctx) saveAuto(a *autoState) error {
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFileAtomic(c.autoPath(), b, 0o600)
}

func describe(a spec.AutoUpdate) string {
	what := "branch " + a.Branch
	if a.On == "tag" {
		what = "new tags " + a.Tags
	}
	return fmt.Sprintf("%s of %s, %s, every %s", what, a.Repo, a.File, a.Interval)
}

// autoUnits renders the service and timer that run "auto-update run".
func (c *Ctx) autoUnits(a spec.AutoUpdate) (service, timer string, err error) {
	exe, err := os.Executable()
	if err != nil {
		return "", "", err
	}
	quote := func(s string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "%", "%%", "$", "$$").Replace(s) + `"`
	}
	stateDir, err := filepath.Abs(c.StateDir)
	if err != nil {
		return "", "", err
	}
	args := []string{quote(exe), "auto-update", "run",
		"--opt-dir", quote(c.OptDir), "--state-dir", quote(stateDir), "--unit-dir", quote(c.UnitDir),
		"--settle", strconv.Itoa(c.SettleSec)}
	if c.NoSystemd {
		args = append(args, "--no-systemd")
	}
	const header = "# Managed by deployable. Do not edit; changes are overwritten on apply.\n"
	service = header + "[Unit]\nDescription=deployable auto-update\n" +
		"After=network-online.target\nWants=network-online.target\n\n" +
		"[Service]\nType=oneshot\nEnvironment=HOME=/root\nExecStart=" + strings.Join(args, " ") + "\n"
	secs := int(a.Every().Seconds())
	timer = header + fmt.Sprintf("[Unit]\nDescription=deployable auto-update timer\n\n"+
		"[Timer]\nOnActiveSec=%ds\nOnUnitActiveSec=%ds\n\n[Install]\nWantedBy=timers.target\n", secs, secs)
	return service, timer, nil
}

func (c *Ctx) unitIs(name, content string) bool {
	b, err := os.ReadFile(filepath.Join(c.UnitDir, name))
	return err == nil && string(b) == content
}

// planAutoUpdate returns the plan line for auto-update, "" if nothing changes.
func (c *Ctx) planAutoUpdate(sp *spec.Spec) (string, error) {
	cur, err := c.loadAuto()
	if err != nil {
		return "", err
	}
	if sp.AutoUpdate == nil {
		if cur != nil {
			return "- disable (no [auto_update] in the spec)", nil
		}
		return "", nil
	}
	if cur == nil {
		return "+ enable: " + describe(*sp.AutoUpdate), nil
	}
	service, timer, err := c.autoUnits(*sp.AutoUpdate)
	if err != nil {
		return "", err
	}
	if cur.Config != *sp.AutoUpdate || cur.KeyPath != c.SSHKeys[spec.AutoUpdateKeyUser] ||
		!c.unitIs(autoService, service) || !c.unitIs(autoTimer, timer) || !c.Init.IsActive(autoTimer) {
		return "~ update: " + describe(*sp.AutoUpdate), nil
	}
	return "", nil
}

// syncAutoUpdate installs, updates or removes the timer to match the spec.
func (c *Ctx) syncAutoUpdate(sp *spec.Spec) error {
	change, err := c.planAutoUpdate(sp)
	if err != nil || change == "" {
		return err
	}
	if sp.AutoUpdate == nil {
		return c.DisableAutoUpdate()
	}
	ui.Logf("==> auto-update: %s", describe(*sp.AutoUpdate))
	next := &autoState{Config: *sp.AutoUpdate, KeyPath: c.SSHKeys[spec.AutoUpdateKeyUser]}
	if cur, err := c.loadAuto(); err != nil {
		return err
	} else if cur != nil && sameSource(cur.Config, next.Config) {
		next.Name, next.Rev, next.Failed, next.Failures = cur.Name, cur.Rev, cur.Failed, cur.Failures
	}
	service, timer, err := c.autoUnits(next.Config)
	if err != nil {
		return err
	}
	restart := !c.unitIs(autoTimer, timer) || !c.Init.IsActive(autoTimer)
	for name, content := range map[string]string{autoService: service, autoTimer: timer} {
		if err := fsutil.WriteFileAtomic(filepath.Join(c.UnitDir, name), []byte(content), 0o644); err != nil {
			return err
		}
	}
	if err := c.saveAuto(next); err != nil {
		return err
	}
	if err := c.Init.DaemonReload(); err != nil {
		return err
	}
	if err := c.Init.Enable(autoTimer); err != nil {
		return err
	}
	if restart {
		return c.Init.Restart(autoTimer)
	}
	return nil
}

// DisableAutoUpdate stops the timer and forgets the configuration. It does not
// stop the service unit: that may be the very process calling this.
func (c *Ctx) DisableAutoUpdate() error {
	if !fsutil.PathExists(c.autoPath()) {
		ui.Logf("auto-update is not enabled")
		return nil
	}
	ui.Logf("==> disabling auto-update")
	_ = c.Init.Stop(autoTimer)
	_ = c.Init.Disable(autoTimer)
	for _, f := range []string{filepath.Join(c.UnitDir, autoTimer), filepath.Join(c.UnitDir, autoService), c.autoPath()} {
		if err := os.Remove(f); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return c.Init.DaemonReload()
}

// RunAutoUpdate is one timer tick: apply the spec from the repo if the branch
// moved or a newer tag appeared.
func (c *Ctx) RunAutoUpdate() error {
	ui.NoInput = true
	unlock, err := c.Lock()
	if errors.Is(err, ErrLocked) {
		ui.Logf("auto-update: %v; trying again next time", err)
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()

	a, err := c.loadAuto()
	if err != nil {
		return err
	}
	if a == nil {
		return fmt.Errorf("auto-update is not enabled: add [auto_update] to the spec and run apply")
	}
	cfg := a.Config
	c.SSHKeys = map[string]string{spec.AutoUpdateKeyUser: a.KeyPath}
	env := c.gitEnv(spec.AutoUpdateKeyUser)
	t, err := latestTrigger(cfg, env)
	if err != nil {
		return err // e.g. network down: not the commit's fault
	}
	switch {
	case t.Rev == "":
		ui.Logf("auto-update: no tag matches %q yet", cfg.Tags)
		return nil
	case t.Rev == a.Rev:
		ui.Logf("auto-update: up to date (%s, %s)", t.Name, short(t.Rev))
		return nil
	case cfg.On == "tag" && a.Name != "" && compareVersions(t.Name, a.Name) < 0:
		ui.Logf("auto-update: newest tag %s is older than the applied %s; not downgrading", t.Name, a.Name)
		return nil
	case t.Rev == a.Failed && a.Failures >= maxAttempts:
		ui.Logf("auto-update: %s (%s) failed %d times; waiting for a new commit or tag", t.Name, short(t.Rev), a.Failures)
		return nil
	}

	ui.Logf("==> auto-update: applying %s (%s)", t.Name, short(t.Rev))
	applyErr := c.applyAt(cfg, env, t)

	// The apply may have rewritten or removed the configuration.
	now, err := c.loadAuto()
	if err != nil || now == nil || !sameSource(now.Config, cfg) {
		return errors.Join(applyErr, err)
	}
	if applyErr == nil {
		now.Name, now.Rev, now.Failed, now.Failures = t.Name, t.Rev, "", 0
	} else {
		if now.Failed != t.Rev {
			now.Failed, now.Failures = t.Rev, 0
		}
		now.Failures++
	}
	if err := c.saveAuto(now); err != nil {
		return errors.Join(applyErr, err)
	}
	return applyErr
}

// applyAt loads the spec file as of commit t.Rev and applies it.
func (c *Ctx) applyAt(a spec.AutoUpdate, env []string, t Trigger) error {
	dir, err := os.MkdirTemp("", "deployable-auto-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	for _, args := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", "1", a.Repo, t.Rev},
		{"-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"},
	} {
		if _, err := gitOutput(env, append([]string{"-C", dir}, args...)...); err != nil {
			return fmt.Errorf("fetching %s: %w", a.Repo, err)
		}
	}
	file, err := filepath.EvalSymlinks(filepath.Join(dir, a.File))
	if err != nil {
		return fmt.Errorf("%s at %s: %w", a.File, t.Name, err)
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	if !fsutil.Inside(root, file) {
		return fmt.Errorf("%s is a symlink that leaves the repo", a.File)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	sp, err := spec.Parse(data, a.File+"@"+t.Name)
	if err != nil {
		return err
	}
	return c.Converge(sp, Options{Apply: true, Prune: a.Prune, Trigger: &t})
}

// StatusAutoUpdate prints one line about auto-update, if it is on.
func (c *Ctx) StatusAutoUpdate() error {
	a, err := c.loadAuto()
	if err != nil || a == nil {
		return err
	}
	ui.Logf("\nauto-update: %s", describe(a.Config))
	if a.Rev != "" {
		ui.Logf("  last applied: %s (%s)", a.Name, short(a.Rev))
	}
	if a.Failures > 0 {
		ui.Logf("  WARNING: %s failed %d time(s); see journalctl -u %s", short(a.Failed), a.Failures, autoService)
	}
	return nil
}
