package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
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
	seen := map[string]bool{} // services
	all := map[string]bool{}  // services and tasks share one namespace
	for i := range sp.Services {
		s := &sp.Services[i]
		if !nameRe.MatchString(s.Name) {
			return fmt.Errorf("service #%d: name %q must match %s", i+1, s.Name, nameRe)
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
		if !nameRe.MatchString(t.Name) {
			return fmt.Errorf("task #%d: name %q must match %s", i+1, t.Name, nameRe)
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
	s.Paths = sortedKeys(set)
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

func (sp *Spec) validateFiles(services, all map[string]bool) error {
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
			if !all[a] {
				return fmt.Errorf("file %s: after references unknown service or task %q", f.Path, a)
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

// node is one schedulable unit of an apply: a service or a task.
type node struct {
	Task bool
	Name string
}

// OrderedNodes returns services and tasks in dependency order. Tasks come
// first (in declaration order) and pull in whatever they depend on; then the
// services, in declaration order. A task with no dependencies therefore runs
// before any service is deployed.
func (sp *Spec) OrderedNodes() ([]node, error) {
	services := map[string]Service{}
	tasks := map[string]Task{}
	for _, s := range sp.Services {
		services[s.Name] = s
	}
	for _, t := range sp.Tasks {
		tasks[t.Name] = t
	}
	var out []node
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
		var deps []string
		n := node{Name: name}
		if t, ok := tasks[name]; ok {
			n.Task = true
			deps = t.deps()
		} else {
			deps = append(deps, services[name].After...)
			sort.Strings(deps)
		}
		for _, d := range deps {
			if err := visit(d, append(path, name)); err != nil {
				return err
			}
		}
		state[name] = 2
		out = append(out, n)
		return nil
	}
	for _, t := range sp.Tasks {
		if err := visit(t.Name, nil); err != nil {
			return nil, err
		}
	}
	for _, s := range sp.Services {
		if err := visit(s.Name, nil); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Ordered returns the services in dependency order (After first), stable otherwise.
func (sp *Spec) Ordered() ([]Service, error) {
	nodes, err := sp.OrderedNodes()
	if err != nil {
		return nil, err
	}
	byName := map[string]Service{}
	for _, s := range sp.Services {
		byName[s.Name] = s
	}
	var out []Service
	for _, n := range nodes {
		if !n.Task {
			out = append(out, byName[n.Name])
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
	text, err := expandVars(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src, err)
	}
	var sp Spec
	md, err := toml.Decode(text, &sp)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", src, err)
	}
	var unknown []string
	for _, k := range md.Undecoded() {
		if insideSteps(k) { // validated by Steps.UnmarshalTOML itself
			continue
		}
		unknown = append(unknown, k.String())
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("unknown keys in spec: %s", strings.Join(unknown, ", "))
	}
	if err := sp.applyTemplates(); err != nil {
		return nil, err
	}
	if err := sp.Validate(); err != nil {
		return nil, err
	}
	return &sp, nil
}

// insideSteps reports whether a key lies inside a Steps value (build,
// pre_start, a task's run), which the TOML library cannot see into.
func insideSteps(k toml.Key) bool {
	switch {
	case len(k) >= 3 && k[0] == "service" && (k[1] == "build" || k[1] == "pre_start"):
		return true
	case len(k) >= 3 && k[0] == "task" && k[1] == "run":
		return true
	case len(k) >= 4 && k[0] == "template" && (k[2] == "build" || k[2] == "pre_start"):
		return true
	}
	return false
}

var varRefRe = regexp.MustCompile(`\{\{\s*vars\.([A-Za-z0-9_-]+)\s*\}\}`)

// expandVars replaces {{vars.NAME}} with the value from [vars] throughout the
// spec text, before it is parsed (except on full-line comments). Values are restricted to characters that
// cannot break out of a TOML string.
func expandVars(text string) (string, error) {
	var head struct {
		Vars map[string]string `toml:"vars"`
	}
	if _, err := toml.Decode(text, &head); err != nil {
		return "", fmt.Errorf("parse: %w", err)
	}
	for k, v := range head.Vars {
		if !varNameRe.MatchString(k) {
			return "", fmt.Errorf("vars.%s: name must match %s", k, varNameRe)
		}
		if strings.ContainsAny(v, "\"'\\{}") || strings.IndexFunc(v, func(r rune) bool { return r < 0x20 }) >= 0 {
			return "", fmt.Errorf("vars.%s: value must not contain quotes, backslashes, braces or control characters", k)
		}
	}
	var missing string
	expand := func(line string) string {
		return varRefRe.ReplaceAllStringFunc(line, func(m string) string {
			name := varRefRe.FindStringSubmatch(m)[1]
			v, ok := head.Vars[name]
			if !ok && missing == "" {
				missing = name
			}
			return v
		})
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		// Full-line comments are left alone, so they can mention the syntax.
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		lines[i] = expand(l)
	}
	if missing != "" {
		return "", fmt.Errorf("{{vars.%s}} is used but not defined in [vars]", missing)
	}
	return strings.Join(lines, "\n"), nil
}

var varNameRe = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// applyTemplates fills each service that says `extends = "x"` from
// [template.x]: scalar keys the service leaves unset are inherited, tables
// (env, systemd) are merged with the service winning, and lists (build,
// pre_start, after) are concatenated, template first, so a service adds its
// own steps after the shared ones. Booleans cannot be switched back to false
// by a service.
func (sp *Spec) applyTemplates() error {
	for name, t := range sp.Templates {
		if !nameRe.MatchString(name) {
			return fmt.Errorf("template name %q must match %s", name, nameRe)
		}
		if t.Name != "" || t.Extends != "" {
			return fmt.Errorf("template %s: name and extends are not allowed in a template", name)
		}
	}
	for i := range sp.Services {
		s := &sp.Services[i]
		if s.Extends == "" {
			continue
		}
		t, ok := sp.Templates[s.Extends]
		if !ok {
			return fmt.Errorf("service %s: extends unknown template %q", s.Name, s.Extends)
		}
		mergeService(s, t)
	}
	return nil
}

func mergeService(dst *Service, tpl Service) {
	dv, tv := reflect.ValueOf(dst).Elem(), reflect.ValueOf(tpl)
	for i := 0; i < dv.NumField(); i++ {
		switch dv.Type().Field(i).Name {
		case "Name", "Extends":
			continue
		}
		d, t := dv.Field(i), tv.Field(i)
		switch d.Kind() {
		case reflect.Map:
			if t.Len() == 0 {
				continue
			}
			m := reflect.MakeMapWithSize(d.Type(), t.Len()+d.Len())
			for _, k := range t.MapKeys() {
				m.SetMapIndex(k, t.MapIndex(k))
			}
			for _, k := range d.MapKeys() {
				m.SetMapIndex(k, d.MapIndex(k))
			}
			d.Set(m)
		case reflect.Slice:
			if t.Len() == 0 {
				continue
			}
			m := reflect.AppendSlice(reflect.AppendSlice(reflect.MakeSlice(d.Type(), 0, t.Len()+d.Len()), t), d)
			if d.Type().Elem().Kind() == reflect.String { // e.g. after: no duplicates
				seen := map[string]bool{}
				u := reflect.MakeSlice(d.Type(), 0, m.Len())
				for j := 0; j < m.Len(); j++ {
					if k := m.Index(j).String(); !seen[k] {
						seen[k] = true
						u = reflect.Append(u, m.Index(j))
					}
				}
				m = u
			}
			d.Set(m)
		default:
			if d.IsZero() {
				d.Set(t)
			}
		}
	}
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
