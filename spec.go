package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// Spec is the desired state of one server.
type Spec struct {
	Settings Settings  `toml:"settings"`
	Packages []string  `toml:"packages"`
	Services []Service `toml:"service"`
	Files    []File    `toml:"file"`
}

// File is a managed file outside the release directories (e.g. an nginx
// config). It is written atomically, validated, and restored if validation
// or the reload hook fails.
type File struct {
	Path     string   `toml:"path"`
	Content  *string  `toml:"content"`   // inline content, OR
	Source   string   `toml:"source"`    // "<service>:<relative/path>" inside that service's release
	Template bool     `toml:"template"`  // expand {{current.<service>}} placeholders
	Mode     string   `toml:"mode"`      // octal, default 0644
	Validate string   `toml:"validate"`  // must succeed after the file is written, else it is reverted
	OnChange string   `toml:"on_change"` // runs after validation when the content changed
	After    []string `toml:"after"`
}

var placeholderRe = regexp.MustCompile(`\{\{current\.([a-z0-9][a-z0-9_-]*)\}\}`)
var modeRe = regexp.MustCompile(`^[0-7]{3,4}$`)

// FileMode returns the wanted permissions (default 0644).
func (f File) FileMode() os.FileMode {
	if f.Mode == "" {
		return 0o644
	}
	var m uint32
	fmt.Sscanf(f.Mode, "%o", &m)
	return os.FileMode(m)
}

// SourceParts splits "service:relative/path".
func (f File) SourceParts() (svc, rel string) {
	svc, rel, _ = strings.Cut(f.Source, ":")
	return
}

// Deps are the services that must be deployed before this file is applied.
func (f File) Deps() []string {
	set := map[string]bool{}
	for _, a := range f.After {
		set[a] = true
	}
	if f.Source != "" {
		svc, _ := f.SourceParts()
		set[svc] = true
	}
	out := make([]string, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

type Settings struct {
	// KeepReleases is how many previous deployments (besides the live one)
	// are kept on disk for rollback.
	KeepReleases int `toml:"keep_releases"`
}

// Service is one deployable component: a source (git repo or artifact),
// an optional build, and optionally a systemd service that runs it.
type Service struct {
	Name string `toml:"name"`

	// Source: either a git repo (+ref) or a prebuilt artifact (+sha256).
	Repo       string `toml:"repo"`
	Ref        string `toml:"ref"`
	Submodules bool   `toml:"submodules"`

	Artifact        string `toml:"artifact"`
	SHA256          string `toml:"sha256"`
	StripComponents int    `toml:"strip_components"`

	Build    []string `toml:"build"`     // run in the release dir after checkout
	PreStart []string `toml:"pre_start"` // run in the new release dir before switching (migrations)

	// Runtime. If Exec is empty the service is "files only" (no unit).
	Exec    string            `toml:"exec"`
	User    string            `toml:"user"` // empty => systemd DynamicUser
	Env     map[string]string `toml:"env"`
	EnvFile string            `toml:"env_file"`
	After   []string          `toml:"after"`
	Systemd map[string]string `toml:"systemd"` // extra keys for the [Service] section

	HealthURL     string `toml:"health_url"`
	HealthTimeout string `toml:"health_timeout"` // default 30s
}

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
var shaRe = regexp.MustCompile(`^[0-9a-f]{40}$`)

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
	seen := map[string]bool{}
	for i := range sp.Services {
		s := &sp.Services[i]
		if !nameRe.MatchString(s.Name) {
			return fmt.Errorf("service #%d: name %q must match %s", i+1, s.Name, nameRe)
		}
		if seen[s.Name] {
			return fmt.Errorf("duplicate service name %q", s.Name)
		}
		seen[s.Name] = true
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
		if s.HealthURL != "" && s.IsFilesOnly() {
			return fmt.Errorf("service %s: health_url needs exec", s.Name)
		}
	}
	for _, s := range sp.Services {
		for _, a := range s.After {
			if !seen[a] {
				return fmt.Errorf("service %s: after references unknown service %q", s.Name, a)
			}
		}
	}
	if _, err := sp.Ordered(); err != nil {
		return err
	}
	return sp.validateFiles(seen)
}

func (sp *Spec) validateFiles(services map[string]bool) error {
	paths := map[string]bool{}
	for i, f := range sp.Files {
		if !filepath.IsAbs(f.Path) || filepath.Clean(f.Path) != f.Path || f.Path == "/" {
			return fmt.Errorf("file #%d: path %q must be an absolute, clean path", i+1, f.Path)
		}
		if paths[f.Path] {
			return fmt.Errorf("duplicate file path %s", f.Path)
		}
		paths[f.Path] = true
		if (f.Content == nil) == (f.Source == "") {
			return fmt.Errorf("file %s: set exactly one of content or source", f.Path)
		}
		if f.Source != "" {
			svc, rel := f.SourceParts()
			if !services[svc] {
				return fmt.Errorf("file %s: source references unknown service %q (format: service:relative/path)", f.Path, svc)
			}
			if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(filepath.Clean(rel), "..") {
				return fmt.Errorf("file %s: source path %q must be relative and stay inside the release", f.Path, rel)
			}
		}
		if f.Mode != "" && !modeRe.MatchString(f.Mode) {
			return fmt.Errorf("file %s: mode %q must be octal like 0644", f.Path, f.Mode)
		}
		for _, a := range f.After {
			if !services[a] {
				return fmt.Errorf("file %s: after references unknown service %q", f.Path, a)
			}
		}
		if f.Template && f.Content != nil {
			for _, m := range placeholderRe.FindAllStringSubmatch(*f.Content, -1) {
				if !services[m[1]] {
					return fmt.Errorf("file %s: placeholder {{current.%s}} references unknown service", f.Path, m[1])
				}
			}
		}
	}
	return nil
}

var shaRe64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Ordered returns services in dependency order (After first), stable otherwise.
func (sp *Spec) Ordered() ([]Service, error) {
	byName := map[string]Service{}
	for _, s := range sp.Services {
		byName[s.Name] = s
	}
	var out []Service
	state := map[string]int{} // 1 = visiting, 2 = done
	var visit func(name string, path []string) error
	visit = func(name string, path []string) error {
		switch state[name] {
		case 2:
			return nil
		case 1:
			return fmt.Errorf("dependency cycle: %s -> %s", strings.Join(path, " -> "), name)
		}
		state[name] = 1
		s := byName[name]
		deps := append([]string(nil), s.After...)
		sort.Strings(deps)
		for _, d := range deps {
			if err := visit(d, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		out = append(out, s)
		return nil
	}
	for _, s := range sp.Services {
		if err := visit(s.Name, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LoadSpec loads a spec from a local file, an http(s) URL pointing at a TOML
// file, or a git repo: "https://host/org/repo.git//path/app.toml#ref"
// (path defaults to deployable.toml, ref defaults to the default branch).
func LoadSpec(src string) (*Spec, error) {
	data, err := readSpecBytes(src)
	if err != nil {
		return nil, err
	}
	var sp Spec
	md, err := toml.Decode(string(data), &sp)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", src, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = k.String()
		}
		return nil, fmt.Errorf("unknown keys in spec: %s", strings.Join(keys, ", "))
	}
	if err := sp.Validate(); err != nil {
		return nil, err
	}
	return &sp, nil
}

func readSpecBytes(src string) ([]byte, error) {
	if strings.Contains(src, ".git") && (strings.HasSuffix(src, ".git") || strings.Contains(src, ".git//") || strings.Contains(src, ".git#")) {
		return readSpecFromGit(src)
	}
	if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
		c := &http.Client{Timeout: 60 * time.Second}
		resp, err := c.Get(src)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("GET %s: %s", src, resp.Status)
		}
		return io.ReadAll(resp.Body)
	}
	return os.ReadFile(src)
}

func readSpecFromGit(src string) ([]byte, error) {
	ref := ""
	if i := strings.LastIndex(src, "#"); i >= 0 {
		src, ref = src[:i], src[i+1:]
	}
	path := "deployable.toml"
	if i := strings.Index(src, ".git//"); i >= 0 {
		path = src[i+len(".git//"):]
		src = src[:i+len(".git")]
	}
	tmp, err := os.MkdirTemp("", "deployable-spec-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	args := []string{"clone", "-q", "--depth", "1"}
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, src, tmp)
	if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git clone %s: %v\n%s", src, err, out)
	}
	return os.ReadFile(filepath.Join(tmp, path))
}
