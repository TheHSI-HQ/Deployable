package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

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

	s := Service{Name: "r", Repo: "file://" + repo, Ref: "HEAD", Paths: []string{"/router/", "lib"}}
	if err := s.normalizePaths(); err != nil {
		t.Fatal(err)
	}
	rev, err := ResolveRev(s)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := fetchGit(s, rev, dir, nil); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[string]bool{"go.mod": true, "router/a": true, "lib/b": true, "app": false, "worker": false} {
		if got := pathExists(filepath.Join(dir, f)); got != want {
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
	for _, bad := range []string{"/", "..", "a/../..", "app/*", ".git"} {
		b := Service{Name: "r", Repo: "x", Paths: []string{bad}}
		if b.normalizePaths() == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
}

func TestTimerUnits(t *testing.T) {
	s := Service{Name: "job", Exec: "./run", Timer: map[string]string{"OnCalendar": "daily", "Persistent": "true"}}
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
	if err := s.validateTimer(); err != nil {
		t.Error(err)
	}
	s.Timer = map[string]string{"Persistent": "true"}
	if s.validateTimer() == nil {
		t.Error("timer without a trigger accepted")
	}
}

func TestDeployKeySelection(t *testing.T) {
	for repo, want := range map[string]bool{
		"git@github.com:a/b.git": true, "ssh://git@host/a/b": true, "host:a/b": true,
		"https://github.com/a/b.git": false, "/srv/git/a": false, "./a:b": false, "file:///a": false,
	} {
		if isSSHRepo(repo) != want {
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
	u := sp.keyUsers()
	if len(u[0]) != 1 || u[0][0].Name != "a" || len(u[1]) != 1 || u[1][0].Name != "b" {
		t.Errorf("users = %v", u)
	}
	sp.Keys = []DeployKey{{Services: []string{"c"}}}
	if sp.validateKeys() == nil {
		t.Error("https service accepted in services")
	}
}
