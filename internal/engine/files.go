package engine

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"deployable/internal/fsutil"
	"deployable/internal/shell"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

type filePlan struct {
	F       spec.File
	Changes []string
}

// desiredContent returns what the file should contain. ready is false when
// the content comes from a service release that has not been built yet.
func (c *Ctx) desiredContent(f spec.File, ids map[string]string, known map[string]bool) (data []byte, ready bool, err error) {
	if f.Content != nil {
		data = []byte(*f.Content)
	} else {
		svc, rel := f.SourceParts()
		id := ids[svc]
		if !c.releaseComplete(svc, id) {
			return nil, false, nil
		}
		data, err = os.ReadFile(filepath.Join(c.releaseDir(svc, id), filepath.FromSlash(rel)))
		if err != nil {
			return nil, false, fmt.Errorf("source %s: %w", f.Source, err)
		}
	}
	if f.Template {
		var terr error
		data = spec.PlaceholderRe.ReplaceAllFunc(data, func(m []byte) []byte {
			name := spec.PlaceholderRe.FindSubmatch(m)[1]
			if !known[string(name)] {
				terr = fmt.Errorf("placeholder %s references unknown service", m)
				return m
			}
			return []byte(c.currentLink(string(name)))
		})
		if terr != nil {
			return nil, false, terr
		}
	}
	return data, true, nil
}

func (c *Ctx) planFile(f spec.File, ids map[string]string, known map[string]bool) (filePlan, error) {
	fp := filePlan{F: f}
	data, ready, err := c.desiredContent(f, ids, known)
	if err != nil {
		return fp, fmt.Errorf("file %s: %w", f.Path, err)
	}
	old, rerr := os.ReadFile(f.Path)
	exists := rerr == nil
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return fp, fmt.Errorf("file %s: %w", f.Path, rerr)
	}
	switch {
	case !ready:
		svc, rel := f.SourceParts()
		fp.Changes = append(fp.Changes, fmt.Sprintf("~ re-render from %s:%s once release %s is built", svc, rel, ids[svc]))
	case !exists:
		fp.Changes = append(fp.Changes, "+ create file")
	case !bytes.Equal(old, data):
		fp.Changes = append(fp.Changes, "~ update file (content differs)")
	}
	if exists && ready {
		if fi, err := os.Stat(f.Path); err == nil && fi.Mode().Perm() != f.FileMode() {
			fp.Changes = append(fp.Changes, fmt.Sprintf("~ chmod %04o -> %04o", fi.Mode().Perm(), f.FileMode()))
		}
	}
	if len(fp.Changes) > 0 && f.Validate != "" {
		fp.Changes = append(fp.Changes, "  then validate: "+f.Validate)
	}
	if len(fp.Changes) > 0 && f.OnChange != "" {
		fp.Changes = append(fp.Changes, "  then run: "+f.OnChange)
	}
	return fp, nil
}

func fileEnv(path string) []string { return append(os.Environ(), "ONEBOX_FILE="+path) }

func recordFile(st *State, f spec.File, sum string) bool {
	fs := FileState{SHA256: sum, OnChange: f.OnChange}
	if cur := st.Files[f.Path]; cur != nil && *cur == fs {
		return false
	}
	st.Files[f.Path] = &fs
	return true
}

// applyFile writes the file transactionally: write atomically, run
// validate, run on_change (only if content changed). Any failure restores
// the previous content.
func (c *Ctx) applyFile(f spec.File, ids map[string]string, known map[string]bool, st *State) error {
	data, ready, err := c.desiredContent(f, ids, known)
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("source release is not built")
	}
	mode := f.FileMode()
	old, rerr := os.ReadFile(f.Path)
	if rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return rerr
	}
	existed := rerr == nil
	var oldMode os.FileMode
	if existed {
		if fi, err := os.Stat(f.Path); err == nil {
			oldMode = fi.Mode().Perm()
		}
	}
	sum := fsutil.SHA256Hex(data)
	if existed && bytes.Equal(old, data) && oldMode == mode {
		if recordFile(st, f, sum) {
			return c.SaveState(st)
		}
		return nil
	}

	if existed {
		ui.Logf("==> file %s: updating", f.Path)
	} else {
		ui.Logf("==> file %s: creating", f.Path)
	}
	restore := func() {
		if existed {
			_ = fsutil.WriteFileAtomic(f.Path, old, oldMode)
		} else {
			os.Remove(f.Path)
		}
	}
	if err := fsutil.WriteFileAtomic(f.Path, data, mode); err != nil {
		return err
	}
	env := fileEnv(f.Path)
	if f.Validate != "" {
		if err := shell.RunShell("file", "/", env, f.Validate); err != nil {
			restore()
			return fmt.Errorf("validation failed, previous content restored: %w", err)
		}
	}
	if f.OnChange != "" && (!existed || !bytes.Equal(old, data)) {
		if err := shell.RunShell("file", "/", env, f.OnChange); err != nil {
			restore()
			ui.Logf("  re-running on_change with the restored file")
			_ = shell.RunShell("file", "/", env, f.OnChange)
			return fmt.Errorf("on_change failed, previous content restored: %w", err)
		}
	}
	recordFile(st, f, sum)
	return c.SaveState(st)
}

// removeManagedFile deletes a file that left the spec, but only if it is
// still exactly what deployable wrote. The recorded on_change hook runs afterwards
// (e.g. to reload nginx); on failure the file is restored. validate is not
// re-run: it checks the file's content, which no longer exists.
func (c *Ctx) removeManagedFile(path string, st *State) error {
	fs := st.Files[path]
	if fs == nil {
		return nil
	}
	forget := func() error { delete(st.Files, path); return c.SaveState(st) }
	old, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return forget()
	}
	if err != nil {
		return err
	}
	if fsutil.SHA256Hex(old) != fs.SHA256 {
		ui.Logf("==> file %s: modified outside deployable, leaving it in place and forgetting it", path)
		return forget()
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	ui.Logf("==> removing file %s", path)
	if err := os.Remove(path); err != nil {
		return err
	}
	env := fileEnv(path)
	restore := func() { _ = fsutil.WriteFileAtomic(path, old, mode) }
	if fs.OnChange != "" {
		if err := shell.RunShell("file", "/", env, fs.OnChange); err != nil {
			restore()
			_ = shell.RunShell("file", "/", env, fs.OnChange)
			return fmt.Errorf("on_change failed after removal, file restored: %w", err)
		}
	}
	return forget()
}
