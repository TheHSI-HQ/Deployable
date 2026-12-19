package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

func unitName(svc string) string { return "deployable-" + svc + ".service" }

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
func (c *Ctx) RenderUnit(s Service, depUnits []string) string {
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
	type kv struct{ k, v string }
	defaults := []kv{
		{"Type", "simple"},
		{"WorkingDirectory", cur},
		{"ExecStart", execStart},
		{"Restart", "on-failure"},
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

	b.WriteString("\n[Install]\nWantedBy=multi-user.target\n")
	return b.String()
}
