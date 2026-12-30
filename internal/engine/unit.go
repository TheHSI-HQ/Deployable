package engine

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"deployable/internal/spec"
)

func unitName(svc string) string  { return "deployable-" + svc + ".service" }
func timerName(svc string) string { return "deployable-" + svc + ".timer" }

// mainUnit is the unit that represents a service: its timer if it has one.
// Depending on a job's .service instead would start the job.
func mainUnit(svc string, timer bool) string {
	if timer {
		return timerName(svc)
	}
	return unitName(svc)
}

func (c *Ctx) currentLink(svc string) string { return filepath.Join(c.OptDir, svc, "current") }
func (c *Ctx) releaseDir(svc, id string) string {
	return filepath.Join(c.OptDir, svc+"."+id)
}

func escEnv(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, "%", "%%")
	return s
}

// RenderUnit produces the systemd unit for a service. depUnits are the
// unit names of dependencies that actually have units (not files-only).
// Units reference <opt>/<name>/current so switching releases is a symlink flip.
func (c *Ctx) RenderUnit(s spec.Service, depUnits []string) string {
	if s.IsFilesOnly() {
		return ""
	}
	cur := c.currentLink(s.Name)
	execStart := strings.ReplaceAll(s.Exec, "{{current}}", cur)
	if strings.HasPrefix(execStart, "./") {
		execStart = filepath.Join(cur, execStart)
	}

	var b strings.Builder
	b.WriteString("# Managed by deployable. Do not edit; changes are overwritten on apply.\n")
	b.WriteString("[Unit]\n")
	fmt.Fprintf(&b, "Description=%s (deployable)\n", s.Name)
	after := append([]string{"network-online.target"}, depUnits...)
	sort.Strings(after[1:])
	fmt.Fprintf(&b, "After=%s\n", strings.Join(after, " "))
	fmt.Fprintf(&b, "Wants=%s\n", strings.Join(after, " "))

	b.WriteString("\n[Service]\n")
	// Defaults, overridable through [service.systemd].
	serviceType, restart := "simple", "on-failure"
	if len(s.Timer) > 0 {
		serviceType, restart = "oneshot", "no"
	}
	type kv struct{ k, v string }
	defaults := []kv{
		{"Type", serviceType},
		{"WorkingDirectory", cur},
		{"ExecStart", execStart},
		{"Restart", restart},
		{"RestartSec", "2"},
		{"StateDirectory", s.Name},
		{"NoNewPrivileges", "yes"},
		{"PrivateTmp", "yes"},
		{"ProtectHome", "yes"},
		{"ProtectSystem", "full"},
	}
	if s.User != "" {
		defaults = append(defaults, kv{"User", s.User})
	} else {
		defaults = append(defaults, kv{"DynamicUser", "yes"})
	}
	if s.EnvFile != "" {
		defaults = append(defaults, kv{"EnvironmentFile", s.EnvFile})
	}
	used := map[string]bool{}
	for _, d := range defaults {
		v := d.v
		if o, ok := s.Systemd[d.k]; ok {
			v = o
			used[d.k] = true
		}
		fmt.Fprintf(&b, "%s=%s\n", d.k, v)
	}
	envKeys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		envKeys = append(envKeys, k)
	}
	sort.Strings(envKeys)
	for _, k := range envKeys {
		fmt.Fprintf(&b, "Environment=\"%s=%s\"\n", k, escEnv(s.Env[k]))
	}
	extra := make([]string, 0)
	for k := range s.Systemd {
		if !used[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	for _, k := range extra {
		fmt.Fprintf(&b, "%s=%s\n", k, s.Systemd[k])
	}

	if len(s.Timer) == 0 { // a job is started by its timer, not at boot
		b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	}
	return b.String()
}

// checkCalendar rejects a bad OnCalendar before anything changes: systemd
// only logs and ignores it. Skipped where systemd-analyze is not available.
func checkCalendar(s spec.Service) error {
	v := s.Timer["OnCalendar"]
	tool, err := exec.LookPath("systemd-analyze")
	if v == "" || err != nil {
		return nil
	}
	if out, err := exec.Command(tool, "calendar", v).CombinedOutput(); err != nil {
		return fmt.Errorf("service %s: timer: bad OnCalendar %q: %s", s.Name, v, strings.TrimSpace(string(out)))
	}
	return nil
}

// RenderTimer produces the .timer unit of a scheduled service ("" if none).
func RenderTimer(s spec.Service) string {
	if s.IsFilesOnly() || len(s.Timer) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("# Managed by deployable. Do not edit; changes are overwritten on apply.\n")
	fmt.Fprintf(&b, "[Unit]\nDescription=%s timer (deployable)\n\n[Timer]\n", s.Name)
	keys := make([]string, 0, len(s.Timer))
	for k := range s.Timer {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%s\n", k, s.Timer[k])
	}
	b.WriteString("\n[Install]\nWantedBy=timers.target\n")
	return b.String()
}
