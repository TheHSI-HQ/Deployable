package engine

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"deployable/internal/shell"
	"deployable/internal/spec"
	"deployable/internal/ui"
)

// runSteps executes steps in order in dir. defShell is the default shell
// (a task's own `shell`); a step's own shell wins.
func runSteps(prefix, dir string, env []string, steps spec.Steps, defShell string) error {
	for _, st := range steps {
		sh := st.Shell
		if sh == "" {
			sh = defShell
		}
		run, why, err := shell.Guard(sh, prefix, dir, env, st.When, st.Unless)
		if err != nil {
			return err
		}
		if !run {
			ui.Logf("    %s - skipped %q, %s", prefix, st.Label(), why)
			continue
		}
		if st.Name != "" {
			ui.Logf("    %s -- %s", prefix, st.Name)
		}
		if st.Replace != "" {
			if err := replaceInFiles(prefix, dir, st); err != nil {
				return err
			}
			continue
		}
		if err := shell.RunShellAs(sh, prefix, dir, env, st.Run); err != nil {
			return err
		}
	}
	return nil
}

// replaceInFiles is a verified `sed s/a/b/g`: unlike sed it fails loudly when
// a file is missing or does not contain the text, so a silent no-op (upstream
// moved the path) cannot slip through.
func replaceInFiles(prefix, dir string, st spec.Step) error {
	var files []string
	for _, pat := range st.In {
		m, _ := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pat)))
		sort.Strings(m)
		if len(m) == 0 {
			if st.Optional {
				ui.Logf("    %s ~ %s: no file, skipped (optional)", prefix, pat)
				continue
			}
			return fmt.Errorf("replace %q: no file matches %q", st.Replace, pat)
		}
		files = append(files, m...)
	}
	for _, f := range files {
		rel, _ := filepath.Rel(dir, f)
		fi, err := os.Lstat(f)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("replace: %s is not a regular file", rel)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		n := bytes.Count(b, []byte(st.Replace))
		if n == 0 {
			if st.Optional {
				ui.Logf("    %s ~ %s: text not found, skipped (optional)", prefix, rel)
				continue
			}
			return fmt.Errorf("replace: %q not found in %s (did upstream change it?)", st.Replace, rel)
		}
		out := bytes.ReplaceAll(b, []byte(st.Replace), []byte(st.With))
		if err := os.WriteFile(f, out, fi.Mode().Perm()); err != nil {
			return err
		}
		ui.Logf("    %s ~ %s: replaced %d occurrence(s) of %q", prefix, rel, n, st.Replace)
	}
	return nil
}
