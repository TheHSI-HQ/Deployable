package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
func isSSHRepo(repo string) bool {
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
		if !nameRe.MatchString(k.Name) || names[k.Name] {
			return fmt.Errorf("setup_deploykey: name %q must be unique and match %s", k.Name, nameRe)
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
			if !isSSHRepo(repos[n]) {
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
func (sp *Spec) keyUsers() [][]Service {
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
		if !isSSHRepo(s.Repo) {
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
	return out
}

// gitEnv is the extra environment for git commands of one service.
func (c *Ctx) gitEnv(svc string) []string {
	key := c.SSHKeys[svc]
	if key == "" {
		return nil
	}
	quoted := "'" + strings.ReplaceAll(key, "'", `'\''`) + "'"
	// accept-new: a fresh server has no known_hosts; changed host keys are still refused.
	return []string{"GIT_SSH_COMMAND=ssh -i " + quoted + " -o IdentitiesOnly=yes -o BatchMode=yes -o StrictHostKeyChecking=accept-new"}
}

// gitOutput runs git and, unlike output, keeps git's own message on failure.
func gitOutput(env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	if len(env) > 0 {
		cmd.Env = append(os.Environ(), env...)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if msg := strings.TrimSpace(stderr.String()); err != nil && msg != "" {
		err = fmt.Errorf("%w: %s", err, msg)
	}
	return strings.TrimSpace(string(out)), err
}

// pendingSuffix marks a generated key that has not been shown to work yet, so
// an interrupted or unattended run shows the public key again next time.
const pendingSuffix = ".unconfirmed"

// SetupDeployKeys prepares the keys of [[setup_deploykey]] and records which
// service uses which. With create=false (plan) nothing is written, and ready
// is false if planning cannot continue because a key does not exist yet.
func (c *Ctx) SetupDeployKeys(sp *Spec, create bool) (ready bool, err error) {
	c.SSHKeys = map[string]string{}
	ready = true
	for i, users := range sp.keyUsers() {
		k := sp.Keys[i]
		if len(users) == 0 {
			continue // no ssh repos: nothing to do
		}
		path := k.Path
		if path == "" {
			// absolute: git runs ssh from inside the release directory
			if path, err = filepath.Abs(filepath.Join(c.StateDir, "keys", k.Name)); err != nil {
				return false, err
			}
		}
		for _, s := range users {
			c.SSHKeys[s.Name] = path
		}
		exists := pathExists(path)
		if !create {
			if !exists {
				logf("deploy key %s: + create %s (run apply; the rest of the plan needs repo access)", k.Name, path)
				ready = false
			}
			continue
		}
		pending := pathExists(path + pendingSuffix)
		if exists && !pending {
			continue
		}
		if !exists {
			if err := generateKey(path); err != nil {
				return false, fmt.Errorf("deploy key %s: %w", k.Name, err)
			}
		}
		if err := c.confirmKey(k.Name, path, users); err != nil {
			return false, err
		}
		if err := os.Remove(path + pendingSuffix); err != nil && !errors.Is(err, os.ErrNotExist) {
			return false, err
		}
	}
	return ready, nil
}

func generateKey(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(path+pendingSuffix, nil, 0o600); err != nil {
		return err
	}
	host, _ := os.Hostname()
	logf("==> creating deploy key %s", path)
	out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "deployable@"+host, "-f", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("ssh-keygen (is openssh-client installed?): %v %s", err, out)
	}
	return nil
}

// checkAccess tries to list every repo with the key.
func (c *Ctx) checkAccess(users []Service) error {
	for _, s := range users {
		if _, err := gitOutput(c.gitEnv(s.Name), "ls-remote", s.Repo, "HEAD"); err != nil {
			return fmt.Errorf("%s (%s): %w", s.Name, s.Repo, err)
		}
	}
	return nil
}

// confirmKey shows the public key and waits until it gives access.
func (c *Ctx) confirmKey(name, path string, users []Service) error {
	if c.checkAccess(users) == nil {
		return nil // already added, e.g. since an unattended first run
	}
	pub, err := os.ReadFile(path + ".pub")
	if err != nil {
		// only the private key is there: derive the public half
		if pub, err = exec.Command("ssh-keygen", "-y", "-f", path).Output(); err != nil {
			return fmt.Errorf("deploy key %s: cannot read the public key of %s: %w", name, path, err)
		}
	}
	logf("\nAdd this public key to your git host (read access is enough):\n")
	fmt.Println(strings.TrimSpace(string(pub)))
	logf("")
	repos := map[string]bool{}
	for _, s := range users {
		repos[s.Repo] = true
	}
	for _, r := range sortedKeys(repos) {
		logf("  used for %s", r)
	}
	if len(repos) > 1 {
		logf("  note: GitHub accepts a deploy key on one repo only. Use one [[setup_deploykey]] per repo\n" +
			"  (with services = [...]), or add this key to a machine user that can read all of them.")
	}
	if !interactive() {
		return fmt.Errorf("deploy key %s is not authorized yet: add the public key above, then run apply again", name)
	}
	for {
		fmt.Print("\nPress Enter once it is added (q to abort): ")
		line, err := readLine(os.Stdin)
		if err != nil || strings.EqualFold(strings.TrimSpace(line), "q") {
			return fmt.Errorf("aborted; the key is kept and apply will show it again")
		}
		err = c.checkAccess(users)
		if err == nil {
			logf("deploy key %s: access confirmed", name)
			return nil
		}
		logf("no access yet: %v", err)
	}
}

// readLine reads one line byte by byte, leaving the rest of stdin for steps
// that prompt later.
func readLine(r io.Reader) (string, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := r.Read(b); err != nil {
			return string(line), err
		}
		if b[0] == '\n' {
			return string(line), nil
		}
		line = append(line, b[0])
	}
}
