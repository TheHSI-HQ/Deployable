package system

import (
	"fmt"
	"os/exec"

	"deployable/internal/shell"
	"deployable/internal/ui"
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

type Systemd struct{}

func (Systemd) ctl(args ...string) error {
	if out, err := exec.Command("systemctl", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("systemctl %v: %v: %s", args, err, out)
	}
	return nil
}
func (s Systemd) DaemonReload() error    { return s.ctl("daemon-reload") }
func (s Systemd) Enable(u string) error  { return s.ctl("enable", u) }
func (s Systemd) Disable(u string) error { return s.ctl("disable", u) }
func (s Systemd) Restart(u string) error { return s.ctl("restart", u) }
func (s Systemd) Stop(u string) error    { return s.ctl("stop", u) }
func (s Systemd) IsActive(u string) bool {
	return exec.Command("systemctl", "is-active", "--quiet", u).Run() == nil
}
func (s Systemd) Diagnose(u string) {
	_ = shell.Run("journal", "", nil, "journalctl", "-u", u, "-n", "25", "--no-pager")
}

// noopInit is used with --no-systemd: it only logs what would happen.
type Noop struct{}

func (Noop) DaemonReload() error    { ui.Logf("    [no-systemd] daemon-reload"); return nil }
func (Noop) Enable(u string) error  { ui.Logf("    [no-systemd] enable %s", u); return nil }
func (Noop) Disable(u string) error { ui.Logf("    [no-systemd] disable %s", u); return nil }
func (Noop) Restart(u string) error { ui.Logf("    [no-systemd] restart %s", u); return nil }
func (Noop) Stop(u string) error    { ui.Logf("    [no-systemd] stop %s", u); return nil }
func (Noop) IsActive(string) bool   { return true }
func (Noop) Diagnose(string)        {}
