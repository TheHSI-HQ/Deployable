package main

import (
	"fmt"
	"os/exec"
)

// Init abstracts the init system so the deploy logic can be tested and
// dry-run without a real systemd.
type Init interface {
	DaemonReload() error
	Enable(unit string) error
	Disable(unit string) error
	Restart(unit string) error
	Stop(unit string) error
	IsActive(unit string) bool
	Diagnose(unit string)
}

type systemd struct{}

func (systemd) ctl(args ...string) error {
	if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %v: %v: %s", args, err, out)
	}
	return nil
}
func (s systemd) DaemonReload() error    { return s.ctl("daemon-reload") }
func (s systemd) Enable(u string) error  { return s.ctl("enable", u) }
func (s systemd) Disable(u string) error { return s.ctl("disable", u) }
func (s systemd) Restart(u string) error { return s.ctl("restart", u) }
func (s systemd) Stop(u string) error    { return s.ctl("stop", u) }
func (s systemd) IsActive(u string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", u).Run() == nil
}
func (s systemd) Diagnose(u string) {
	_ = run("journal", "", nil, "journalctl", "-u", u, "-n", "25", "--no-pager")
}

// noopInit is used with --no-systemd: it only logs what would happen.
type noopInit struct{}

func (noopInit) DaemonReload() error    { logf("    [no-systemd] daemon-reload"); return nil }
func (noopInit) Enable(u string) error  { logf("    [no-systemd] enable %s", u); return nil }
func (noopInit) Disable(u string) error { logf("    [no-systemd] disable %s", u); return nil }
func (noopInit) Restart(u string) error { logf("    [no-systemd] restart %s", u); return nil }
func (noopInit) Stop(u string) error    { logf("    [no-systemd] stop %s", u); return nil }
func (noopInit) IsActive(string) bool   { return true }
func (noopInit) Diagnose(string)        {}
