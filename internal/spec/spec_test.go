package spec

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateCycleAndUnknownDep(t *testing.T) {
	sp := &Spec{Services: []Service{
		{Name: "a", Repo: "r", After: []string{"b"}},
		{Name: "b", Repo: "r", After: []string{"a"}},
	}}
	if err := sp.Validate(); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("want cycle error, got %v", err)
	}
	sp = &Spec{Services: []Service{{Name: "a", Repo: "r", After: []string{"zzz"}}}}
	if err := sp.Validate(); err == nil {
		t.Fatal("want unknown dependency error")
	}
}
func TestValidateRejectsBadNames(t *testing.T) {
	for _, n := range []string{"", "Web", "a.b", "../x", "a b"} {
		sp := &Spec{Services: []Service{{Name: n, Repo: "r"}}}
		if sp.Validate() == nil {
			t.Errorf("name %q should be rejected", n)
		}
	}
}
func TestOrderedPutsDependenciesFirst(t *testing.T) {
	sp := &Spec{Services: []Service{
		{Name: "web", Repo: "r", After: []string{"db"}},
		{Name: "db", Repo: "r"},
	}}
	o, err := sp.Ordered()
	if err != nil || o[0].Name != "db" {
		t.Fatalf("got %v %v", o, err)
	}
}
func TestExampleSpecParses(t *testing.T) {
	if _, err := Load("../../examples/example.toml"); err != nil {
		t.Fatal(err)
	}
}
func strp(s string) *string { return &s }

func TestFileValidation(t *testing.T) {
	svc := []Service{{Name: "api", Repo: "r"}}
	bad := map[string]File{
		"relative path":       {Path: "etc/x.conf", Content: strp("x")},
		"unclean path":        {Path: "/etc/../x.conf", Content: strp("x")},
		"no content/source":   {Path: "/etc/x.conf"},
		"both":                {Path: "/etc/x.conf", Content: strp("x"), Source: "api:a"},
		"unknown source svc":  {Path: "/etc/x.conf", Source: "nope:a"},
		"escaping source":     {Path: "/etc/x.conf", Source: "api:../a"},
		"bad mode":            {Path: "/etc/x.conf", Content: strp("x"), Mode: "rw"},
		"unknown after":       {Path: "/etc/x.conf", Content: strp("x"), After: []string{"zz"}},
		"unknown placeholder": {Path: "/etc/x.conf", Content: strp("{{current.zz}}"), Template: true},
	}
	for name, f := range bad {
		sp := &Spec{Services: svc, Files: []File{f}}
		if err := sp.Validate(); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}
	dup := &Spec{Services: svc, Files: []File{{Path: "/etc/x", Content: strp("a")}, {Path: "/etc/x", Content: strp("b")}}}
	if dup.Validate() == nil {
		t.Error("duplicate paths must be rejected")
	}
	ok := &Spec{Services: svc, Files: []File{{Path: "/etc/x.conf", Source: "api:deploy/x.conf", Mode: "0640"}}}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	if d := ok.Files[0].Deps(); len(d) != 1 || d[0] != "api" {
		t.Errorf("source service must be a dependency, got %v", d)
	}
	if ok.Files[0].FileMode() != 0o640 || (File{}).FileMode() != 0o644 {
		t.Error("file mode parsing")
	}
}
func TestDeployKeySelection(t *testing.T) {
	for repo, want := range map[string]bool{
		"git@github.com:a/b.git": true, "ssh://git@host/a/b": true, "host:a/b": true,
		"https://github.com/a/b.git": false, "/srv/git/a": false, "./a:b": false, "file:///a": false,
	} {
		if IsSSHRepo(repo) != want {
			t.Errorf("isSSHRepo(%q) != %v", repo, want)
		}
	}
	sp := &Spec{
		Services: []Service{{Name: "a", Repo: "git@h:a"}, {Name: "b", Repo: "git@h:b"}, {Name: "c", Repo: "https://h/c"}},
		Keys:     []DeployKey{{}, {Name: "bee", Services: []string{"b"}}},
	}
	if err := sp.validateKeys(); err != nil {
		t.Fatal(err)
	}
	u := sp.KeyUsers()
	if len(u[0]) != 1 || u[0][0].Name != "a" || len(u[1]) != 1 || u[1][0].Name != "b" {
		t.Errorf("users = %v", u)
	}
	sp.Keys = []DeployKey{{Services: []string{"c"}}}
	if sp.validateKeys() == nil {
		t.Error("https service accepted in services")
	}
}
func loadText(t *testing.T, text string) (*Spec, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "spec.toml")
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return Load(p)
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
func TestNormalizePaths(t *testing.T) {
	s := Service{Name: "r", Repo: "x", Paths: []string{"/router/", "lib", "router"}}
	if err := s.normalizePaths(); err != nil || strings.Join(s.Paths, ",") != "lib,router" {
		t.Fatalf("got %v %v", s.Paths, err)
	}
	for _, bad := range []string{"/", "..", "a/../..", "app/*", ".git"} {
		b := Service{Name: "r", Repo: "x", Paths: []string{bad}}
		if b.normalizePaths() == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
}

func TestTimerValidation(t *testing.T) {
	s := Service{Name: "job", Exec: "./run", Timer: map[string]string{"OnCalendar": "daily"}}
	if err := s.validateTimer(); err != nil {
		t.Error(err)
	}
	s.Timer = map[string]string{"Persistent": "true"}
	if s.validateTimer() == nil {
		t.Error("timer without a trigger accepted")
	}
}

func TestAutoUpdateIsOptIn(t *testing.T) {
	sp := mustLoad(t, "[[service]]\nname=\"a\"\nrepo=\"r\"\n")
	if sp.AutoUpdate != nil || len(sp.Followers()) != 0 {
		t.Fatal("auto-update must be off unless asked for")
	}
}

func TestAutoUpdateSpec(t *testing.T) {
	sp := mustLoad(t, `
[[setup_deploykey]]

[auto_update]
on   = "tag"
repo = "git@h:o/app.git"

[[service]]
name = "follows"
repo = "git@h:o/app"

[[service]]
name = "pinned"
repo = "git@h:o/app.git"
ref  = "v1"

[[service]]
name = "other"
repo = "git@h:o/lib.git"
`)
	a := sp.AutoUpdate
	if a.Tags != "v*" || a.File != "deployable.toml" || a.Every() != 5*time.Minute {
		t.Errorf("defaults: %+v", a)
	}
	if f := sp.Followers(); len(f) != 1 || f[0] != 0 {
		t.Errorf("followers = %v", f)
	}
	u := sp.KeyUsers()[0]
	if u[len(u)-1].Name != AutoUpdateKeyUser {
		t.Errorf("the checker needs the deploy key, users = %v", u)
	}
	for name, body := range map[string]string{
		"no on":          `repo = "r"`,
		"no repo":        `on = "tag"`,
		"no branch":      "on = \"branch\"\nrepo = \"r\"",
		"both":           "on = \"tag\"\nrepo = \"r\"\nbranch = \"main\"",
		"escaping file":  "on = \"tag\"\nrepo = \"r\"\nfile = \"../x\"",
		"short interval": "on = \"tag\"\nrepo = \"r\"\ninterval = \"5s\"",
		"unknown key":    "on = \"tag\"\nrepo = \"r\"\nkey = \"nope\"",
	} {
		if _, err := loadText(t, "[auto_update]\n"+body+"\n"); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}
