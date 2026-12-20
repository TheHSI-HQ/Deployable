package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func loadText(t *testing.T, text string) (*Spec, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spec.toml")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return LoadSpec(p)
}

func mustLoad(t *testing.T, text string) *Spec {
	t.Helper()
	sp, err := loadText(t, text)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return sp
}

func TestStepsMixedArrayDecodes(t *testing.T) {
	sp := mustLoad(t, `
[[service]]
name = "a"
repo = "r"
build = [
  "make",
  { name = "init", unless = "test -f x", run = "./init.sh", shell = "bash" },
  { replace = "/opt/web", with = "/mnt/web", in = ["a.py", "b/*.conf"], optional = true },
]
pre_start = "echo single string is fine"
`)
	b := sp.Services[0].Build
	if len(b) != 3 || b[0].Run != "make" || !b[0].plain() {
		t.Fatalf("plain step: %+v", b)
	}
	if b[1].Name != "init" || b[1].Unless != "test -f x" || b[1].Shell != "bash" || b[1].Run != "./init.sh" {
		t.Fatalf("guarded step: %+v", b[1])
	}
	if b[2].Replace != "/opt/web" || b[2].With != "/mnt/web" || len(b[2].In) != 2 || !b[2].Optional {
		t.Fatalf("replace step: %+v", b[2])
	}
	if len(sp.Services[0].PreStart) != 1 {
		t.Fatalf("single string pre_start: %+v", sp.Services[0].PreStart)
	}
}

func TestStepsRejectMistakes(t *testing.T) {
	cases := map[string]string{
		"typo in step key":    `build = [{ run = "x", unles = "y" }]`,
		"no run or replace":   `build = [{ name = "x" }]`,
		"run and replace":     `build = [{ run = "x", replace = "a", in = ["f"] }]`,
		"replace without in":  `build = [{ replace = "a", with = "b" }]`,
		"bad shell":           `build = [{ run = "x", shell = "zsh" }]`,
		"escaping in":         `build = [{ replace = "a", with = "b", in = ["../x"] }]`,
		"with on a run step":  `build = [{ run = "x", with = "b" }]`,
		"wrong type":          `build = [{ run = 5 }]`,
		"number as a step":    `build = [5]`,
		"typo in service key": `buidl = ["x"]`,
	}
	for name, body := range cases {
		_, err := loadText(t, "[[service]]\nname = \"a\"\nrepo = \"r\"\n"+body+"\n")
		if err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestReleaseIDOfPlainStepsIsUnchanged(t *testing.T) {
	// The id used to be computed from plain strings; existing releases must not
	// be rebuilt just because steps became a richer type.
	s := Service{Name: "a", Repo: "r", Build: Steps{{Run: "make"}, {Run: "make install"}}}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%v\x00%d\x00", "abc", "r", "", false, 0)
	fmt.Fprintf(h, "%s\n", "make")
	fmt.Fprintf(h, "%s\n", "make install")
	want := hex.EncodeToString(h.Sum(nil))[:10]
	if got := ReleaseID(s, "abc"); got != want {
		t.Fatalf("release id changed for plain steps: got %s want %s", got, want)
	}
	g := s
	g.Build = Steps{{Run: "make", Unless: "true"}, {Run: "make install"}}
	if ReleaseID(g, "abc") == want {
		t.Fatal("a guard must change the release id")
	}
	n := s
	n.Build = Steps{{Run: "make", Name: "label only"}, {Run: "make install"}}
	if ReleaseID(n, "abc") != want {
		t.Fatal("a step name must not change the release id")
	}
}

func TestVars(t *testing.T) {
	sp := mustLoad(t, `
[vars]
root = "/mnt/web"

[[service]]
name = "a"
repo = "r"
build = [{ replace = "/opt/web", with = "{{vars.root}}", in = ["c.py"] }]
[service.systemd]
ReadWritePaths = "{{ vars.root }}"
`)
	if sp.Services[0].Build[0].With != "/mnt/web" || sp.Services[0].Systemd["ReadWritePaths"] != "/mnt/web" {
		t.Fatalf("vars not expanded: %+v", sp.Services[0])
	}
	if _, err := loadText(t, "[[service]]\nname=\"a\"\nrepo=\"{{vars.nope}}\"\n"); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("undefined var must be an error, got %v", err)
	}
	if _, err := loadText(t, "[vars]\nx = 'a\"b'\n[[service]]\nname=\"a\"\nrepo=\"r\"\n"); err == nil {
		t.Fatal("quotes in var values must be rejected")
	}
	// Full-line comments may mention the syntax; trailing comments are still text.
	mustLoad(t, "# use {{vars.whatever}} like this\n[[service]]\nname=\"a\"\nrepo=\"r\"\n")
	// {{current}} placeholders are not vars and must survive.
	sp = mustLoad(t, "[[service]]\nname=\"a\"\nrepo=\"r\"\nexec=\"{{current}}/x\"\n")
	if sp.Services[0].Exec != "{{current}}/x" {
		t.Fatal("{{current}} must not be touched")
	}
}

func TestTemplates(t *testing.T) {
	sp := mustLoad(t, `
[template.py]
repo  = "git@x:app.git"
ref   = "main"
build = ["python3 -m venv .venv"]
user  = "app"
[template.py.env]
A = "1"
B = "2"
[template.py.systemd]
Group = "web"

[[service]]
name    = "one"
extends = "py"
exec    = "./run"
[service.env]
B = "override"

[[service]]
name    = "two"
extends = "py"
ref     = "dev"
build   = ["other"]
`)
	one, two := sp.Services[0], sp.Services[1]
	if one.Repo != "git@x:app.git" || one.Ref != "main" || one.User != "app" || one.Exec != "./run" {
		t.Fatalf("inherit: %+v", one)
	}
	if one.Env["A"] != "1" || one.Env["B"] != "override" || one.Systemd["Group"] != "web" {
		t.Fatalf("maps must merge with the service winning: %+v %+v", one.Env, one.Systemd)
	}
	if two.Ref != "dev" || len(two.Build) != 2 || two.Build[0].Run != "python3 -m venv .venv" || two.Build[1].Run != "other" {
		t.Fatalf("scalars: service wins; lists: template first, then the service's own: %+v", two)
	}
	if len(one.Build) != 1 {
		t.Fatalf("a service without its own build inherits the template's: %+v", one.Build)
	}
	if one.Name != "one" || two.Name != "two" {
		t.Fatal("name must never be inherited")
	}
	for name, body := range map[string]string{
		"unknown template":   "[[service]]\nname=\"a\"\nextends=\"nope\"\n",
		"name in a template": "[template.t]\nname=\"x\"\nrepo=\"r\"\n[[service]]\nname=\"a\"\nextends=\"t\"\n",
		"typo in a template": "[template.t]\nrepoo=\"r\"\n[[service]]\nname=\"a\"\nextends=\"t\"\n",
	} {
		if _, err := loadText(t, body); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestTemplateListsAppendWithoutDuplicates(t *testing.T) {
	sp := mustLoad(t, `
[template.t]
repo  = "r"
after = ["x", "y"]
[[service]]
name = "x"
repo = "r"
[[service]]
name = "y"
repo = "r"
[[service]]
name    = "z"
extends = "t"
after   = ["y", "x"]
`)
	if got := strings.Join(sp.Services[2].After, ","); got != "x,y" {
		t.Fatalf("after must be template-first and deduplicated, got %s", got)
	}
}

func TestSelfConvergingTask(t *testing.T) {
	c := &Ctx{OptDir: t.TempDir()}
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	due := func(task Task) (bool, string) {
		t.Helper()
		d, why, err := c.taskDue(task, st, nil)
		if err != nil {
			t.Fatal(err)
		}
		return d, why
	}
	all := Task{Name: "a", Run: Steps{{Run: "x", Unless: "true"}, {Run: "y", When: "false"}}}
	if !all.selfConverging() {
		t.Fatal("every step guarded => self-converging")
	}
	if d, _ := due(all); d {
		t.Fatal("all steps satisfied => not due")
	}
	all.Run = append(all.Run, Step{Run: "z", Unless: "false", Name: "make z"})
	if d, why := due(all); !d || !strings.Contains(why, "make z") {
		t.Fatalf("one step needed => due and say which: %v %q", d, why)
	}
	// One unguarded step makes it a plain run-once task again.
	mixed := Task{Name: "m", Run: Steps{{Run: "x", Unless: "false"}, {Run: "y"}}}
	if mixed.selfConverging() {
		t.Fatal("an unguarded step disables self-converging")
	}
	if d, why := due(mixed); !d || why != "first run" {
		t.Fatalf("mixed task is run-once: %v %q", d, why)
	}
}

func TestTasksOrderingAndValidation(t *testing.T) {
	sp := mustLoad(t, `
[[service]]
name  = "web"
repo  = "r"
after = ["setup"]

[[service]]
name = "free"
repo = "r"

[[task]]
name = "setup"
run  = "true"

[[task]]
name  = "later"
run   = "true"
after = ["web"]
`)
	nodes, err := sp.OrderedNodes()
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, n := range nodes {
		got = append(got, n.Name)
	}
	if strings.Join(got, ",") != "setup,web,later,free" {
		t.Fatalf("order: %v", got)
	}
	if o, _ := sp.Ordered(); len(o) != 2 || o[0].Name != "web" || o[1].Name != "free" {
		t.Fatalf("services-only order: %v", o)
	}

	bad := map[string]string{
		"cycle through a task":    "[[service]]\nname=\"a\"\nrepo=\"r\"\nafter=[\"t\"]\n[[task]]\nname=\"t\"\nrun=\"x\"\nafter=[\"a\"]\n",
		"name clash":              "[[service]]\nname=\"a\"\nrepo=\"r\"\n[[task]]\nname=\"a\"\nrun=\"x\"\n",
		"no run":                  "[[task]]\nname=\"t\"\n",
		"unknown after":           "[[task]]\nname=\"t\"\nrun=\"x\"\nafter=[\"zz\"]\n",
		"watch needs a service":   "[[task]]\nname=\"t\"\nrun=\"x\"\nwatch=[\"zz\"]\n",
		"watch a task":            "[[task]]\nname=\"t\"\nrun=\"x\"\n[[task]]\nname=\"u\"\nrun=\"x\"\nwatch=[\"t\"]\n",
		"in needs a service":      "[[task]]\nname=\"t\"\nrun=\"x\"\nin=\"zz\"\n",
		"task key typo":           "[[task]]\nname=\"t\"\nrun=\"x\"\nwatsh=[\"a\"]\n",
		"file after unknown":      "[[file]]\npath=\"/etc/x\"\ncontent=\"x\"\nafter=[\"zz\"]\n",
		"service after unknown":   "[[service]]\nname=\"a\"\nrepo=\"r\"\nafter=[\"zz\"]\n",
		"file source from a task": "[[task]]\nname=\"t\"\nrun=\"x\"\n[[file]]\npath=\"/etc/x\"\nsource=\"t:a\"\n",
	}
	for name, body := range bad {
		if _, err := loadText(t, body); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	// A file may wait for a task.
	mustLoad(t, "[[task]]\nname=\"t\"\nrun=\"x\"\n[[file]]\npath=\"/etc/x\"\ncontent=\"x\"\nafter=[\"t\"]\n")
}

func TestRunStepsGuards(t *testing.T) {
	dir := t.TempDir()
	env := os.Environ()
	steps := Steps{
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
	if err := runSteps("t", dir, env, Steps{{Run: "false"}, {Run: "echo z >> out"}}, ""); err == nil {
		t.Fatal("failing step must abort")
	}
	b, _ = os.ReadFile(filepath.Join(dir, "out"))
	if strings.Contains(string(b), "z") {
		t.Fatal("steps after a failure must not run")
	}
	// A guard that cannot even start is an error, not a silent skip.
	if err := runSteps("t", dir, env, Steps{{Run: "true", Unless: "true", Shell: "bash"}}, ""); err != nil {
		t.Fatal(err)
	}
	if err := runSteps("t", dir, env, Steps{{Run: "true", When: "true", Shell: "no-such-shell"}}, ""); err == nil {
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

	ok := Steps{{Replace: "/opt/web", With: "/mnt/web", In: []string{"a.py", "sub/b.conf"}}}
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
	if err := runSteps("t", dir, env, Steps{{Replace: "/opt/web", With: "x", In: []string{"sub/c.conf"}}}, ""); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing text must fail, got %v", err)
	}
	if err := runSteps("t", dir, env, Steps{{Replace: "x", With: "y", In: []string{"missing.py"}}}, ""); err == nil {
		t.Fatal("missing file must fail")
	}
	opt := Steps{{Replace: "/opt/web", With: "x", In: []string{"sub/c.conf", "missing.py"}, Optional: true}}
	if err := runSteps("t", dir, env, opt, ""); err != nil {
		t.Fatalf("optional must not fail: %v", err)
	}
}

func TestTaskDueLogic(t *testing.T) {
	c := &Ctx{OptDir: t.TempDir()}
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	ids := map[string]string{"web": "id1"}
	due := func(task Task) bool {
		t.Helper()
		d, _, err := c.taskDue(task, st, ids)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}

	// Once: no guard, no watch.
	once := Task{Name: "once", Run: Steps{{Run: "true"}}}
	if !due(once) {
		t.Fatal("once: must be due the first time")
	}
	st.Tasks["once"] = &TaskState{Hash: once.hash()}
	if due(once) {
		t.Fatal("once: must not repeat")
	}
	once.Run = Steps{{Run: "true; true"}}
	if !due(once) {
		t.Fatal("once: a changed definition must run again")
	}

	// Guards decide on their own, every time.
	if !due(Task{Name: "g1", Run: Steps{{Run: "true"}}, Unless: "false"}) {
		t.Fatal("unless failing => run")
	}
	if due(Task{Name: "g2", Run: Steps{{Run: "true"}}, Unless: "true"}) {
		t.Fatal("unless passing => skip")
	}
	if !due(Task{Name: "g3", Run: Steps{{Run: "true"}}, When: "true"}) {
		t.Fatal("when passing => run")
	}
	if due(Task{Name: "g4", Run: Steps{{Run: "true"}}, When: "false"}) {
		t.Fatal("when failing => skip")
	}
	// A guarded task keeps running while its guard says so (state is irrelevant).
	g := Task{Name: "g5", Run: Steps{{Run: "true"}}, Unless: "false"}
	st.Tasks["g5"] = &TaskState{Hash: g.hash()}
	if !due(g) {
		t.Fatal("guarded task must be re-evaluated even after a run")
	}

	// Watch: due when the release changed, guard still filters.
	w := Task{Name: "w", Run: Steps{{Run: "true"}}, Watch: []string{"web"}}
	if !due(w) {
		t.Fatal("watch: first run")
	}
	st.Tasks["w"] = &TaskState{Hash: w.hash(), Seen: map[string]string{"web": "id1"}}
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
	task := Task{Name: "t", Run: Steps{{Run: "echo x >> " + marker}}, Watch: []string{"web"}}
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
	bad := Task{Name: "bad", Run: Steps{{Run: "false"}}}
	if err := c.runTask(bad, st, ids); err == nil {
		t.Fatal("expected failure")
	}
	if st.Tasks["bad"] != nil {
		t.Fatal("a failed task must not be recorded")
	}
}

func TestMergeServiceCoversEveryField(t *testing.T) {
	// If someone adds a Service field of a kind mergeService mishandles, fail loudly.
	tpl := Service{Repo: "r", Ref: "m", Submodules: true, Artifact: "a", SHA256: "s", StripComponents: 2,
		Build: Steps{{Run: "b"}}, PreStart: Steps{{Run: "p"}}, Exec: "e", User: "u", EnvFile: "f",
		After: []string{"x"}, HealthURL: "h", HealthTimeout: "1s",
		Env: map[string]string{"k": "v"}, Systemd: map[string]string{"k": "v"}}
	var s Service
	mergeService(&s, tpl)
	s.Name, tpl.Name = "", ""
	if fmt.Sprintf("%+v", s) != fmt.Sprintf("%+v", tpl) {
		t.Fatalf("not every field inherited:\n got %+v\nwant %+v", s, tpl)
	}
}
