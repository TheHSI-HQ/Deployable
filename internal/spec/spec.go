package spec

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"deployable/internal/fsutil"
)

// Spec is the desired state of one server.
type Spec struct {
	Vars      map[string]string  `toml:"vars"` // {{vars.NAME}} is replaced everywhere in the spec text
	Settings  Settings           `toml:"settings"`
	Packages  []string           `toml:"packages"`
	Templates map[string]Service `toml:"template"` // reusable service defaults, used via extends
	Services  []Service          `toml:"service"`
	Tasks     []Task             `toml:"task"`
	Files     []File             `toml:"file"`
	Keys      []DeployKey        `toml:"setup_deploykey"`
	// AutoUpdate is opt-in: nil means deployable only runs when you run it.
	AutoUpdate *AutoUpdate `toml:"auto_update"`
}

type Settings struct {
	// KeepReleases is how many previous deployments (besides the live one)
	// are kept on disk for rollback.
	KeepReleases int `toml:"keep_releases"`
}

// Service is one deployable component: a source (git repo or artifact),
// an optional build, and optionally a systemd service that runs it.
type Service struct {
	Name    string `toml:"name"`
	Extends string `toml:"extends"` // name of a [template.x] to inherit unset keys from

	// Source: either a git repo (+ref) or a prebuilt artifact (+sha256).
	Repo       string `toml:"repo"`
	Ref        string `toml:"ref"`
	Submodules bool   `toml:"submodules"`
	// Paths limits the checkout to these directories (git sparse checkout).
	Paths []string `toml:"paths"`

	Artifact        string `toml:"artifact"`
	SHA256          string `toml:"sha256"`
	StripComponents int    `toml:"strip_components"`

	Build    Steps `toml:"build"`     // run in the release dir after checkout
	PreStart Steps `toml:"pre_start"` // run in the new release dir before switching (migrations)

	// Runtime. If Exec is empty the service is "files only" (no unit).
	Exec    string            `toml:"exec"`
	User    string            `toml:"user"` // empty => systemd DynamicUser
	Env     map[string]string `toml:"env"`
	EnvFile string            `toml:"env_file"`
	After   []string          `toml:"after"`
	Systemd map[string]string `toml:"systemd"` // extra keys for the [Service] section
	Timer   map[string]string `toml:"timer"`   // [Timer] keys; makes this a scheduled oneshot job

	HealthURL     string `toml:"health_url"`
	HealthTimeout string `toml:"health_timeout"` // default 30s
}

var NameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var CommitRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Service) IsFilesOnly() bool { return s.Exec == "" }

func (s *Service) healthTimeout() time.Duration {
	d, err := time.ParseDuration(s.HealthTimeout)
	if err != nil || d <= 0 {
		return 30 * time.Second
	}
	return d
}

func (sp *Spec) Validate() error {
	if sp.Settings.KeepReleases <= 0 {
		sp.Settings.KeepReleases = 3
	}
	seen := map[string]bool{} // services
	all := map[string]bool{}  // services and tasks share one namespace
	for i := range sp.Services {
		s := &sp.Services[i]
		if !NameRe.MatchString(s.Name) {
			return fmt.Errorf("service #%d: name %q must match %s", i+1, s.Name, NameRe)
		}
		if all[s.Name] {
			return fmt.Errorf("duplicate service name %q", s.Name)
		}
		seen[s.Name], all[s.Name] = true, true
		switch {
		case s.Repo != "" && s.Artifact != "":
			return fmt.Errorf("service %s: set either repo or artifact, not both", s.Name)
		case s.Repo == "" && s.Artifact == "":
			return fmt.Errorf("service %s: one of repo or artifact is required", s.Name)
		case s.Repo != "" && s.Ref == "":
			s.Ref = "HEAD"
		case s.Artifact != "" && !shaRe64.MatchString(s.SHA256):
			return fmt.Errorf("service %s: artifact requires a 64-hex sha256", s.Name)
		}
		if s.HealthTimeout != "" {
			if _, err := time.ParseDuration(s.HealthTimeout); err != nil {
				return fmt.Errorf("service %s: bad health_timeout: %v", s.Name, err)
			}
		}
		if err := s.normalizePaths(); err != nil {
			return err
		}
		if err := s.validateTimer(); err != nil {
			return err
		}
		if s.HealthURL != "" && s.IsFilesOnly() {
			return fmt.Errorf("service %s: health_url needs exec", s.Name)
		}
		if err := s.Build.validate("service " + s.Name + ": build"); err != nil {
			return err
		}
		if err := s.PreStart.validate("service " + s.Name + ": pre_start"); err != nil {
			return err
		}
	}
	for i, t := range sp.Tasks {
		if !NameRe.MatchString(t.Name) {
			return fmt.Errorf("task #%d: name %q must match %s", i+1, t.Name, NameRe)
		}
		if all[t.Name] {
			return fmt.Errorf("duplicate name %q (services and tasks share one namespace)", t.Name)
		}
		all[t.Name] = true
	}
	for _, s := range sp.Services {
		for _, a := range s.After {
			if !all[a] {
				return fmt.Errorf("service %s: after references unknown service or task %q", s.Name, a)
			}
		}
	}
	for _, t := range sp.Tasks {
		if err := t.validate(seen, all); err != nil {
			return err
		}
	}
	if _, err := sp.OrderedNodes(); err != nil {
		return err
	}
	if err := sp.validateAutoUpdate(); err != nil {
		return err
	}
	if err := sp.validateKeys(); err != nil {
		return err
	}
	return sp.validateFiles(seen, all)
}

// normalizePaths cleans, sorts and de-duplicates paths. "/router" and
// "router/" both mean the router directory at the repo root.
func (s *Service) normalizePaths() error {
	if len(s.Paths) == 0 {
		return nil
	}
	if s.Repo == "" {
		return fmt.Errorf("service %s: paths needs a repo (it does not apply to artifacts)", s.Name)
	}
	set := map[string]bool{}
	for _, p := range s.Paths {
		c := filepath.Clean(strings.Trim(p, "/"))
		if c == "." || c == ".." || strings.HasPrefix(c, "../") || strings.HasPrefix(c, "-") ||
			c == ".git" || strings.HasPrefix(c, ".git/") || strings.ContainsAny(c, "*?[]!\\\n") {
			return fmt.Errorf("service %s: paths: %q must be a directory inside the repo (no wildcards)", s.Name, p)
		}
		set[c] = true
	}
	s.Paths = fsutil.SortedKeys(set)
	return nil
}

func (s *Service) validateTimer() error {
	if len(s.Timer) == 0 {
		return nil
	}
	if s.IsFilesOnly() {
		return fmt.Errorf("service %s: timer needs exec", s.Name)
	}
	if s.HealthURL != "" || s.HealthTimeout != "" {
		return fmt.Errorf("service %s: health_url / health_timeout do not apply to a timer job", s.Name)
	}
	trigger := false
	for k, v := range s.Timer {
		if !timerKeyRe.MatchString(k) || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("service %s: timer: bad key or value for %q", s.Name, k)
		}
		if strings.HasPrefix(k, "On") && v != "" {
			trigger = true
		}
	}
	if !trigger {
		return fmt.Errorf("service %s: timer needs a trigger such as OnCalendar or OnUnitActiveSec", s.Name)
	}
	return nil
}

var timerKeyRe = regexp.MustCompile(`^[A-Za-z]+$`)

var shaRe64 = regexp.MustCompile(`^[0-9a-f]{64}$`)
