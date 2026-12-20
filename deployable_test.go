package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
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

func TestReleaseIDStableAndSensitive(t *testing.T) {
	s := Service{Name: "a", Repo: "r", Build: Steps{{Run: "make"}}}
	if ReleaseID(s, "abc") != ReleaseID(s, "abc") {
		t.Fatal("id must be deterministic")
	}
	if ReleaseID(s, "abc") == ReleaseID(s, "abd") {
		t.Fatal("id must depend on rev")
	}
	s2 := s
	s2.Build = Steps{{Run: "make all"}}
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
	s := Service{Name: "web", Exec: "./bin/web --x", Env: map[string]string{"A": `v"1%`},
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
	if (&Ctx{OptDir: "/opt"}).RenderUnit(Service{Name: "x"}, nil) != "" {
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

func TestExampleSpecParses(t *testing.T) {
	if _, err := LoadSpec("example.toml"); err != nil {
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

func TestTemplateExpansion(t *testing.T) {
	c := &Ctx{OptDir: "/opt"}
	f := File{Path: "/etc/x", Content: strp("root {{current.api}}/public; {{unrelated}}"), Template: true}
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

func TestPrefixWriterStreamsPartialLines(t *testing.T) {
	r, wp, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = wp
	w := &prefixWriter{prefix: "> "}
	w.Write([]byte("Name: "))  // a prompt, no newline yet
	w.Write([]byte("a\nb\nc")) // finishes the line, then a partial one
	w.Flush()
	wp.Close()
	os.Stdout = old
	got, _ := io.ReadAll(r)
	if want := "> Name: a\n> b\n> c\n"; string(got) != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestFormatErrorCommandFailure(t *testing.T) {
	colorErr = false
	ee := exec.Command("sh", "-c", "exit 3").Run()
	inner := &cmdError{Prefix: "command failed: ", Cmd: "false-ish", Err: ee, Tail: []string{"boom", "bang"}}
	err := fmt.Errorf("service web: %w", fmt.Errorf("pre_start failed: %w", inner))
	if !strings.Contains(err.Error(), "command failed: false-ish: exit status 3") {
		t.Fatalf("message changed: %s", err)
	}
	got := formatError(err)
	for _, want := range []string{"error: service web", "context:  pre_start failed", "command:  false-ish", "exited with status 3", "| boom", "| bang"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

func TestFormatErrorPlainChainAndHint(t *testing.T) {
	colorErr = false
	err := fmt.Errorf("task t failed: %w", fmt.Errorf("read spec: %w", os.ErrNotExist))
	got := formatError(err)
	if !strings.Contains(got, "error: task t failed") || !strings.Contains(got, "cause:") || !strings.Contains(got, "context:  read spec") {
		t.Fatalf("unexpected:\n%s", got)
	}
	ee := exec.Command("sh", "-c", "exit 127").Run()
	if h := hintFor(&cmdError{Cmd: "x", Err: ee}); !strings.Contains(h, "not found") {
		t.Fatalf("hint = %q", h)
	}
}

func TestPaintOnlyWhenEnabled(t *testing.T) {
	colorOut = false
	if got := paint("==> task a (first run)"); got != "==> task a (first run)" {
		t.Fatalf("colors off must not change text, got %q", got)
	}
	colorOut = true
	defer func() { colorOut = false }()
	if got := paint("  + run: first run"); !strings.Contains(got, "\x1b[32m+") {
		t.Fatalf("plus not green: %q", got)
	}
	if got := paint("    web | hello"); got != "    web | hello" {
		t.Fatalf("plain output line changed: %q", got)
	}
}
