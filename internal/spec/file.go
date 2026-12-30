package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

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

var PlaceholderRe = regexp.MustCompile(`\{\{current\.([a-z0-9][a-z0-9_-]*)\}\}`)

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
			for _, m := range PlaceholderRe.FindAllStringSubmatch(*f.Content, -1) {
				if !services[m[1]] {
					return fmt.Errorf("file %s: placeholder {{current.%s}} references unknown service", f.Path, m[1])
				}
			}
		}
	}
	return nil
}
