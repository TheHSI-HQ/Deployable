package spec

import (
	"fmt"
	"path/filepath"
	"strings"
)

// DeployKey is a [[setup_deploykey]] entry: an SSH key that deployable creates
// on the server and uses to reach ssh repos.
type DeployKey struct {
	Name     string   `toml:"name"`     // default "default"
	Services []string `toml:"services"` // default: every ssh repo no other entry lists
	Path     string   `toml:"path"`     // private key; default <state-dir>/keys/<name>
}

// isSSHRepo reports whether git would use ssh: ssh:// URLs and the scp-like
// [user@]host:path form.
func IsSSHRepo(repo string) bool {
	if i := strings.Index(repo, "://"); i >= 0 {
		switch repo[:i] {
		case "ssh", "git+ssh", "ssh+git":
			return true
		}
		return false
	}
	colon := strings.IndexByte(repo, ':')
	slash := strings.IndexByte(repo, '/')
	return colon > 0 && (slash < 0 || colon < slash)
}

func (sp *Spec) validateKeys() error {
	repos := map[string]string{}
	for _, s := range sp.Services {
		repos[s.Name] = s.Repo
	}
	names, claimed := map[string]bool{}, map[string]bool{}
	catchAll := false
	for i := range sp.Keys {
		k := &sp.Keys[i]
		if k.Name == "" {
			k.Name = "default"
		}
		if !NameRe.MatchString(k.Name) || names[k.Name] {
			return fmt.Errorf("setup_deploykey: name %q must be unique and match %s", k.Name, NameRe)
		}
		names[k.Name] = true
		if k.Path != "" && !filepath.IsAbs(k.Path) {
			return fmt.Errorf("setup_deploykey %s: path must be absolute", k.Name)
		}
		if len(k.Services) == 0 {
			if catchAll {
				return fmt.Errorf("setup_deploykey: only one entry may omit services")
			}
			catchAll = true
		}
		for _, n := range k.Services {
			if !IsSSHRepo(repos[n]) {
				return fmt.Errorf("setup_deploykey %s: %q is not a service with an ssh repo", k.Name, n)
			}
			if claimed[n] {
				return fmt.Errorf("setup_deploykey: service %q is listed twice", n)
			}
			claimed[n] = true
		}
	}
	return nil
}

// keyUsers returns the services each entry of sp.Keys applies to.
func (sp *Spec) KeyUsers() [][]Service {
	owner := map[string]int{}
	catchAll := -1
	for i, k := range sp.Keys {
		if len(k.Services) == 0 {
			catchAll = i
		}
		for _, n := range k.Services {
			owner[n] = i
		}
	}
	out := make([][]Service, len(sp.Keys))
	for _, s := range sp.Services {
		if !IsSSHRepo(s.Repo) {
			continue
		}
		i, ok := owner[s.Name]
		if !ok {
			i = catchAll
		}
		if i >= 0 {
			out[i] = append(out[i], s)
		}
	}
	if a := sp.AutoUpdate; a != nil && IsSSHRepo(a.Repo) {
		// The update checker needs a key too: the named one, else the one of a
		// service on the same repo, else the catch-all.
		i := catchAll
		for _, s := range sp.Services {
			if o, ok := owner[s.Name]; ok && SameRepo(s.Repo, a.Repo) {
				i = o
				break
			}
		}
		for j, k := range sp.Keys {
			if k.Name == a.Key {
				i = j
			}
		}
		if i >= 0 {
			out[i] = append(out[i], Service{Name: AutoUpdateKeyUser, Repo: a.Repo})
		}
	}
	return out
}
