package engine

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"deployable/internal/fsutil"
	"deployable/internal/shell"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

// ResolveRev pins the source to an immutable identity: a commit sha for
// git sources, the declared sha256 for artifacts.
func ResolveRev(s spec.Service, gitEnv ...string) (string, error) {
	if s.Artifact != "" {
		return s.SHA256, nil
	}
	if spec.CommitRe.MatchString(s.Ref) {
		return s.Ref, nil
	}
	var args []string
	if s.Ref == "HEAD" {
		args = []string{"ls-remote", s.Repo, "HEAD"}
	} else {
		args = []string{"ls-remote", s.Repo, "refs/heads/" + s.Ref, "refs/tags/" + s.Ref, "refs/tags/" + s.Ref + "^{}"}
	}
	out, err := gitOutput(gitEnv, args...)
	if err != nil {
		return "", fmt.Errorf("git ls-remote %s: %w", s.Repo, err)
	}
	var head, tag, peeled string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		switch {
		case strings.HasSuffix(f[1], "^{}"):
			peeled = f[0]
		case strings.HasPrefix(f[1], "refs/tags/"):
			tag = f[0]
		default:
			head = f[0]
		}
	}
	for _, c := range []string{peeled, head, tag} {
		if c != "" {
			return c, nil
		}
	}
	return "", fmt.Errorf("ref %q not found in %s (tip: for a commit use the full 40-char sha)", s.Ref, s.Repo)
}

// ReleaseID identifies a built release: same source + same build recipe
// => same id => same directory => nothing to redo.
func ReleaseID(s spec.Service, rev string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%v\x00%d\x00", rev, s.Repo, s.Artifact, s.Submodules, s.StripComponents)
	if len(s.Paths) > 0 { // only when set, so existing release ids stay the same
		fmt.Fprintf(h, "paths=%s\x00", strings.Join(s.Paths, "\x00"))
	}
	for _, b := range s.Build.HashLines() {
		fmt.Fprintf(h, "%s\n", b)
	}
	return hex.EncodeToString(h.Sum(nil))[:10]
}

const markerFile = ".deployable"

func (c *Ctx) releaseComplete(svc, id string) bool {
	b, err := os.ReadFile(filepath.Join(c.releaseDir(svc, id), markerFile))
	return err == nil && strings.TrimSpace(string(b)) == "complete"
}

func buildEnv(s spec.Service, dir string) []string {
	env := os.Environ()
	if os.Getenv("HOME") == "" {
		env = append(env, "HOME=/root")
	}
	keys := make([]string, 0, len(s.Env))
	for k := range s.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		env = append(env, k+"="+s.Env[k])
	}
	return append(env, "ONEBOX_RELEASE_DIR="+dir, "ONEBOX_SERVICE="+s.Name)
}

// PrepareRelease fetches and builds a release in its final directory (so
// absolute paths baked in by builds, e.g. Python venvs, stay valid). The
// marker file is written last; a directory without it is considered
// incomplete and is rebuilt. The live release is never touched.
func (c *Ctx) PrepareRelease(s spec.Service, rev, id string) error {
	dir := c.releaseDir(s.Name, id)
	if c.releaseComplete(s.Name, id) {
		ui.Logf("  %s: release %s already built", s.Name, id)
		return nil
	}
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, markerFile), []byte("building\n"), 0o644); err != nil {
		return err
	}
	ui.Logf("  %s: building release %s (%s)", s.Name, id, short(rev))
	var err error
	if s.Artifact != "" {
		err = fetchArtifact(s, dir)
	} else {
		err = fetchGit(s, rev, dir, c.gitEnv(s.Name))
	}
	if err != nil {
		os.RemoveAll(dir)
		return err
	}
	env := buildEnv(s, dir)
	if err := runSteps(s.Name, dir, env, s.Build, ""); err != nil {
		os.RemoveAll(dir)
		return fmt.Errorf("build failed (old release untouched): %w", err)
	}
	return os.WriteFile(filepath.Join(dir, markerFile), []byte("complete\n"), 0o644)
}

func fetchGit(s spec.Service, rev, dir string, gitEnv []string) error {
	var env []string // nil: inherit ours
	if len(gitEnv) > 0 {
		env = append(os.Environ(), gitEnv...)
	}
	git := func(args ...string) error { return shell.Run(s.Name, dir, env, "git", args...) }
	steps := [][]string{{"init", "-q"}, {"remote", "add", "origin", s.Repo}}
	fetch := []string{"fetch", "-q", "--depth", "1"}
	if len(s.Paths) > 0 {
		// Cone mode: the listed directories plus the files at the repo root.
		// blob:none downloads file contents only for what gets checked out.
		steps = append(steps, append([]string{"sparse-checkout", "set", "--cone", "--"}, s.Paths...))
		fetch = append(fetch, "--filter=blob:none")
	}
	steps = append(steps, append(fetch, "origin", rev),
		[]string{"-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"})
	for _, a := range steps {
		if err := git(a...); err != nil {
			return err
		}
	}
	for _, p := range s.Paths { // a typo must not yield a silently empty release
		if fi, err := os.Stat(filepath.Join(dir, p)); err != nil || !fi.IsDir() {
			return fmt.Errorf("paths: %q is not a directory in %s at %s", p, s.Repo, short(rev))
		}
	}
	if s.Submodules {
		args := []string{"submodule", "update", "--init", "--recursive", "--depth", "1"}
		if len(s.Paths) > 0 {
			args = append(append(args, "--"), s.Paths...)
		}
		return git(args...)
	}
	return nil
}

func fetchArtifact(s spec.Service, dir string) error {
	ui.Logf("  %s: downloading %s", s.Name, s.Artifact)
	cl := &http.Client{Timeout: 15 * time.Minute}
	resp, err := cl.Get(s.Artifact)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("GET %s: %s", s.Artifact, resp.Status)
	}
	tmp, err := os.CreateTemp("", "deployable-artifact-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != s.SHA256 {
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", s.Artifact, got, s.SHA256)
	}
	u, _ := url.Parse(s.Artifact)
	base := path.Base(u.Path)
	if strings.HasSuffix(base, ".tar.gz") || strings.HasSuffix(base, ".tgz") {
		if _, err := tmp.Seek(0, 0); err != nil {
			return err
		}
		return extractTarGz(tmp, dir, s.StripComponents)
	}
	// Single file (e.g. a static binary).
	if _, err := tmp.Seek(0, 0); err != nil {
		return err
	}
	out, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = io.Copy(out, tmp)
	return err
}

func extractTarGz(r io.Reader, dir string, strip int) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		parts := strings.Split(strings.TrimPrefix(path.Clean(h.Name), "/"), "/")
		if len(parts) <= strip {
			continue
		}
		target := filepath.Join(dir, filepath.Join(parts[strip:]...))
		if !fsutil.Inside(dir, target) {
			return fmt.Errorf("archive entry escapes release dir: %s", h.Name)
		}
		mode := os.FileMode(h.Mode) & 0o777
		switch h.Typeflag {
		case tar.TypeDir:
			err = os.MkdirAll(target, 0o755)
		case tar.TypeReg:
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			var f *os.File
			f, err = os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
			if err == nil {
				_, err = io.Copy(f, tr)
				f.Close()
			}
		case tar.TypeSymlink:
			if !fsutil.Inside(dir, filepath.Join(filepath.Dir(target), h.Linkname)) {
				return fmt.Errorf("symlink escapes release dir: %s -> %s", h.Name, h.Linkname)
			}
			if err = os.MkdirAll(filepath.Dir(target), 0o755); err == nil {
				err = os.Symlink(h.Linkname, target)
			}
		}
		if err != nil {
			return err
		}
	}
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}
