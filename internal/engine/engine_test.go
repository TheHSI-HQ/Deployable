package engine

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"deployable/internal/fsutil"
	"deployable/internal/spec"
)

func TestReleaseIDStableAndSensitive(t *testing.T) {
	s := spec.Service{Name: "a", Repo: "r", Build: spec.Steps{{Run: "make"}}}
	if ReleaseID(s, "abc") != ReleaseID(s, "abc") {
		t.Fatal("id must be deterministic")
	}
	if ReleaseID(s, "abc") == ReleaseID(s, "abd") {
		t.Fatal("id must depend on rev")
	}
	s2 := s
	s2.Build = spec.Steps{{Run: "make all"}}
	if ReleaseID(s, "abc") == ReleaseID(s2, "abc") {
		t.Fatal("id must depend on build")
	}
	s3 := s
	s3.Env = map[string]string{"X": "1"} // runtime env must NOT force a rebuild
	if ReleaseID(s, "abc") != ReleaseID(s3, "abc") {
		t.Fatal("env must not change release id")
	}
}
func TestRenderUnit(t *testing.T) {
	c := &Ctx{OptDir: "/opt"}
	s := spec.Service{Name: "web", Exec: "./bin/web --x", Env: map[string]string{"A": `v"1%`},
		Systemd: map[string]string{"RestartSec": "9", "LimitNOFILE": "65535"}}
	u := c.RenderUnit(s, []string{"deployable-db.service"})
	for _, want := range []string{
		"ExecStart=/opt/web/current/bin/web --x",
		"DynamicUser=yes",
		"RestartSec=9",
		"LimitNOFILE=65535",
		`Environment="A=v\"1%%"`,
		"After=network-online.target deployable-db.service",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit missing %q:\n%s", want, u)
		}
	}
	if strings.Count(u, "RestartSec=") != 1 {
		t.Error("override must replace the default, not duplicate it")
	}
	s.User = "app"
	if u := c.RenderUnit(s, nil); strings.Contains(u, "DynamicUser") || !strings.Contains(u, "User=app") {
		t.Errorf("User should replace DynamicUser:\n%s", u)
	}
	if (&Ctx{OptDir: "/opt"}).RenderUnit(spec.Service{Name: "x"}, nil) != "" {
		t.Error("files-only service must render no unit")
	}
}
func TestExtractRejectsTraversal(t *testing.T) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: "../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg})
	tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	if err := extractTarGz(&buf, t.TempDir(), 0); err == nil {
		t.Fatal("path traversal must be rejected")
	}
}
func TestTemplateExpansion(t *testing.T) {
	c := &Ctx{OptDir: "/opt"}
	f := spec.File{Path: "/etc/x", Content: strp("root {{current.api}}/public; {{unrelated}}"), Template: true}
	b, ready, err := c.desiredContent(f, nil, map[string]bool{"api": true})
	if err != nil || !ready || string(b) != "root /opt/api/current/public; {{unrelated}}" {
		t.Fatalf("got %q ready=%v err=%v", b, ready, err)
	}
	f.Template = false
	b, _, _ = c.desiredContent(f, nil, nil)
	if !strings.Contains(string(b), "{{current.api}}") {
		t.Error("without template=true the content must be verbatim")
	}
}
func TestSparsePaths(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for _, f := range []string{"go.mod", "router/a", "lib/b", "app/c", "worker/d"} {
		os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755)
		os.WriteFile(filepath.Join(repo, f), []byte(f), 0o644)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "x")
	git("config", "uploadpack.allowFilter", "true")

	s := spec.Service{Name: "r", Repo: "file://" + repo, Ref: "HEAD", Paths: []string{"lib", "router"}}
	rev, err := ResolveRev(s)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := fetchGit(s, rev, dir, nil); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{"go.mod": true, "router/a": true, "lib/b": true, "app": false, "worker": false} {
		if got := fsutil.PathExists(filepath.Join(dir, f)); got != want {
			t.Errorf("%s: exists=%v, want %v", f, got, want)
		}
	}

	s.Paths = []string{"ruoter"}
	if err := fetchGit(s, rev, t.TempDir(), nil); err == nil {
		t.Error("a missing directory must fail")
	}
	all := s
	all.Paths = nil
	if ReleaseID(s, rev) == ReleaseID(all, rev) {
		t.Error("paths must be part of the release id")
	}
}

func TestTimerUnits(t *testing.T) {
	s := spec.Service{Name: "job", Exec: "./run", Timer: map[string]string{"OnCalendar": "daily", "Persistent": "true"}}
	u := (&Ctx{OptDir: "/opt"}).RenderUnit(s, nil)
	if !strings.Contains(u, "Type=oneshot") || !strings.Contains(u, "Restart=no") || strings.Contains(u, "[Install]") {
		t.Errorf("service unit:\n%s", u)
	}
	tm := RenderTimer(s)
	for _, want := range []string{"OnCalendar=daily", "Persistent=true", "WantedBy=timers.target"} {
		if !strings.Contains(tm, want) {
			t.Errorf("timer lacks %s:\n%s", want, tm)
		}
	}
}

func TestReleaseIDOfPlainStepsIsUnchanged(t *testing.T) {
	// The id used to be computed from plain strings; existing releases must not
	// be rebuilt just because steps became a richer type.
	s := spec.Service{Name: "a", Repo: "r", Build: spec.Steps{{Run: "make"}, {Run: "make install"}}}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%v\x00%d\x00", "abc", "r", "", false, 0)
	fmt.Fprintf(h, "%s\n", "make")
	fmt.Fprintf(h, "%s\n", "make install")
	want := hex.EncodeToString(h.Sum(nil))[:10]
	if got := ReleaseID(s, "abc"); got != want {
		t.Fatalf("release id changed for plain steps: got %s want %s", got, want)
	}
	g := s
	g.Build = spec.Steps{{Run: "make", Unless: "true"}, {Run: "make install"}}
	if ReleaseID(g, "abc") == want {
		t.Fatal("a guard must change the release id")
	}
	n := s
	n.Build = spec.Steps{{Run: "make", Name: "label only"}, {Run: "make install"}}
	if ReleaseID(n, "abc") != want {
		t.Fatal("a step name must not change the release id")
	}
}
func TestSelfConvergingTask(t *testing.T) {
	c := &Ctx{OptDir: t.TempDir()}
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	due := func(task spec.Task) (bool, string) {
		t.Helper()
		d, why, err := c.taskDue(task, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d, why
	}
	all := spec.Task{Name: "a", Run: spec.Steps{{Run: "x", Unless: "true"}, {Run: "y", When: "false"}}}
	if !all.SelfConverging() {
		t.Fatal("every step guarded => self-converging")
	}
	if d, _ := due(all); d {
		t.Fatal("all steps satisfied => not due")
	}
	all.Run = append(all.Run, spec.Step{Run: "z", Unless: "false", Name: "make z"})
	if d, why := due(all); !d || !strings.Contains(why, "make z") {
		t.Fatalf("one step needed => due and say which: %v %q", d, why)
	}
	// One unguarded step makes it a plain run-once task again.
	mixed := spec.Task{Name: "m", Run: spec.Steps{{Run: "x", Unless: "false"}, {Run: "y"}}}
	if mixed.SelfConverging() {
		t.Fatal("an unguarded step disables self-converging")
	}
	if d, why := due(mixed); !d || why != "first run" {
		t.Fatalf("mixed task is run-once: %v %q", d, why)
	}
}
func TestRunStepsGuards(t *testing.T) {
	dir := t.TempDir()
	env := os.Environ()
	steps := spec.Steps{
		{Run: "echo a >> out"},
		{Run: "echo b >> out", Unless: "true"},               // satisfied: skipped
		{Run: "echo c >> out", Unless: "false"},              // not satisfied: runs
		{Run: "echo d >> out", When: "false"},                // not met: skipped
		{Run: "echo e >> out", When: "test -f out"},          // met: runs
		{Run: "echo f >> out", When: "true", Unless: "true"}, // unless wins: skipped
		{Run: "[ -n \"$BASH_VERSION\" ] && echo g >> out", Shell: "bash"},
	}
	if err := runSteps("t", dir, env, steps, ""); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "out"))
	if got := strings.Fields(string(b)); strings.Join(got, "") != "aceg" {
		t.Fatalf("ran steps %v, want a c e g", got)
	}
	// A failing command still aborts.
	if err := runSteps("t", dir, env, spec.Steps{{Run: "false"}, {Run: "echo z >> out"}}, ""); err == nil {
		t.Fatal("failing step must abort")
	}
	b, _ = os.ReadFile(filepath.Join(dir, "out"))
	if strings.Contains(string(b), "z") {
		t.Fatal("steps after a failure must not run")
	}
	// A guard that cannot even start is an error, not a silent skip.
	if err := runSteps("t", dir, env, spec.Steps{{Run: "true", Unless: "true", Shell: "bash"}}, ""); err != nil {
		t.Fatal(err)
	}
	if err := runSteps("t", dir, env, spec.Steps{{Run: "true", When: "true", Shell: "no-such-shell"}}, ""); err == nil {
		t.Fatal("unstartable guard must be an error")
	}
}
func TestReplaceInFiles(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	os.WriteFile(filepath.Join(dir, "a.py"), []byte("root=/opt/web\nalt=/opt/web/x\n"), 0o640)
	os.WriteFile(filepath.Join(dir, "sub", "b.conf"), []byte("root /opt/web;\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "sub", "c.conf"), []byte("nothing here\n"), 0o644)
	env := os.Environ()

	ok := spec.Steps{{Replace: "/opt/web", With: "/mnt/web", In: []string{"a.py", "sub/b.conf"}}}
	if err := runSteps("t", dir, env, ok, ""); err != nil {
		t.Fatal(err)
	}
	a, _ := os.ReadFile(filepath.Join(dir, "a.py"))
	if string(a) != "root=/mnt/web\nalt=/mnt/web/x\n" {
		t.Fatalf("a.py: %q", a)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "a.py")); fi.Mode().Perm() != 0o640 {
		t.Fatal("file mode must be preserved")
	}

	// The failure mode sed hides: a file that no longer contains the text.
	if err := runSteps("t", dir, env, spec.Steps{{Replace: "/opt/web", With: "x", In: []string{"sub/c.conf"}}}, ""); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing text must fail, got %v", err)
	}
	if err := runSteps("t", dir, env, spec.Steps{{Replace: "x", With: "y", In: []string{"missing.py"}}}, ""); err == nil {
		t.Fatal("missing file must fail")
	}
	opt := spec.Steps{{Replace: "/opt/web", With: "x", In: []string{"sub/c.conf", "missing.py"}, Optional: true}}
	if err := runSteps("t", dir, env, opt, ""); err != nil {
		t.Fatalf("optional must not fail: %v", err)
	}
}
func TestTaskDueLogic(t *testing.T) {
	c := &Ctx{OptDir: t.TempDir()}
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	ids := map[string]string{"web": "id1"}
	due := func(task spec.Task) bool {
		t.Helper()
		d, _, err := c.taskDue(task, st, ids)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	// Once: no guard, no watch.
	once := spec.Task{Name: "once", Run: spec.Steps{{Run: "true"}}}
	if !due(once) {
		t.Fatal("once: must be due the first time")
	}
	st.Tasks["once"] = &TaskState{Hash: once.Hash()}
	if due(once) {
		t.Fatal("once: must not repeat")
	}
	once.Run = spec.Steps{{Run: "true; true"}}
	if !due(once) {
		t.Fatal("once: a changed definition must run again")
	}

	// Guards decide on their own, every time.
	if !due(spec.Task{Name: "g1", Run: spec.Steps{{Run: "true"}}, Unless: "false"}) {
		t.Fatal("unless failing => run")
	}
	if due(spec.Task{Name: "g2", Run: spec.Steps{{Run: "true"}}, Unless: "true"}) {
		t.Fatal("unless passing => skip")
	}
	if !due(spec.Task{Name: "g3", Run: spec.Steps{{Run: "true"}}, When: "true"}) {
		t.Fatal("when passing => run")
	}
	if due(spec.Task{Name: "g4", Run: spec.Steps{{Run: "true"}}, When: "false"}) {
		t.Fatal("when failing => skip")
	}
	// A guarded task keeps running while its guard says so (state is irrelevant).
	g := spec.Task{Name: "g5", Run: spec.Steps{{Run: "true"}}, Unless: "false"}
	st.Tasks["g5"] = &TaskState{Hash: g.Hash()}
	if !due(g) {
		t.Fatal("guarded task must be re-evaluated even after a run")
	}

	// Watch: due when the release changed, guard still filters.
	w := spec.Task{Name: "w", Run: spec.Steps{{Run: "true"}}, Watch: []string{"web"}}
	if !due(w) {
		t.Fatal("watch: first run")
	}
	st.Tasks["w"] = &TaskState{Hash: w.Hash(), Seen: map[string]string{"web": "id1"}}
	if due(w) {
		t.Fatal("watch: unchanged release must not trigger")
	}
	ids["web"] = "id2"
	if !due(w) {
		t.Fatal("watch: new release must trigger")
	}
	w.When = "false"
	if due(w) {
		t.Fatal("watch: a failing guard still filters")
	}
}
func TestTaskRunRecordsState(t *testing.T) {
	dir := t.TempDir()
	c := &Ctx{OptDir: t.TempDir(), StateDir: t.TempDir()}
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	ids := map[string]string{"web": "id1"}
	marker := filepath.Join(dir, "ran")
	task := spec.Task{Name: "t", Run: spec.Steps{{Run: "echo x >> " + marker}}, Watch: []string{"web"}}
	for i := 0; i < 3; i++ {
		if err := c.runTask(task, st, ids); err != nil {
			t.Fatal(err)
		}
	}
	b, _ := os.ReadFile(marker)
	if strings.Count(string(b), "x") != 1 {
		t.Fatalf("task must run once per release, ran %d times", strings.Count(string(b), "x"))
	}
	if st.Tasks["t"].Seen["web"] != "id1" {
		t.Fatal("state must record the watched release")
	}
	ids["web"] = "id2"
	if err := c.runTask(task, st, ids); err != nil {
		t.Fatal(err)
	}
	b, _ = os.ReadFile(marker)
	if strings.Count(string(b), "x") != 2 {
		t.Fatal("task must run again for a new release")
	}
	// A failing task records nothing, so it is retried.
	bad := spec.Task{Name: "bad", Run: spec.Steps{{Run: "false"}}}
	if err := c.runTask(bad, st, ids); err == nil {
		t.Fatal("expected failure")
	}
	if st.Tasks["bad"] != nil {
		t.Fatal("a failed task must not be recorded")
	}
}
func TestNewestTag(t *testing.T) {
	ls := "aaa\trefs/tags/v1.9.0\n" +
		"bbb\trefs/tags/v1.10.0\n" +
		"ccc\trefs/tags/v1.10.0^{}\n" +
		"ddd\trefs/tags/v1.11.0-rc1\n" +
		"eee\trefs/tags/nightly\n"
	if got := newestTag(ls, "v*"); got.Name != "v1.11.0-rc1" {
		t.Errorf("got %+v", got)
	}
	if got := newestTag(ls, "v1.10.*"); got.Name != "v1.10.0" || got.Rev != "ccc" {
		t.Errorf("annotated tag must resolve to its commit, got %+v", got)
	}
	if got := newestTag(ls, "x*"); got.Rev != "" {
		t.Errorf("no match must be empty, got %+v", got)
	}
	if compareVersions("v2.0.0-rc1", "v2.0.0") >= 0 {
		t.Error("a pre-release is older than its release")
	}
}

func strp(s string) *string { return &s }
