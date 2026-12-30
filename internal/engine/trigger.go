package engine

import (
	"fmt"
	"path"
	"strings"

	"deployable/internal/spec"
)

// Trigger is what an auto-update follows right now: the branch head or the
// newest matching tag. Rev is empty if no tag matches yet.
type Trigger struct {
	Name string
	Rev  string
}

func latestTrigger(a spec.AutoUpdate, gitEnv []string) (Trigger, error) {
	args := []string{"ls-remote", a.Repo, "refs/heads/" + a.Branch}
	if a.On == "tag" {
		args = []string{"ls-remote", "--tags", a.Repo}
	}
	out, err := gitOutput(gitEnv, args...)
	if err != nil {
		return Trigger{}, fmt.Errorf("git ls-remote %s: %w", a.Repo, err)
	}
	if a.On == "branch" {
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) == 2 && f[1] == "refs/heads/"+a.Branch {
				return Trigger{Name: a.Branch, Rev: f[0]}, nil
			}
		}
		return Trigger{}, fmt.Errorf("branch %q not found in %s", a.Branch, a.Repo)
	}
	return newestTag(out, a.Tags), nil
}

// newestTag picks the highest version among the matching tags of ls-remote
// output. git does not record when a tag was pushed, so "newest" means highest.
func newestTag(lsRemote, pattern string) Trigger {
	revs := map[string]string{}
	for _, line := range strings.Split(lsRemote, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || !strings.HasPrefix(f[1], "refs/tags/") {
			continue
		}
		name, peeled := strings.CutSuffix(strings.TrimPrefix(f[1], "refs/tags/"), "^{}")
		if peeled || revs[name] == "" { // an annotated tag's commit wins
			revs[name] = f[0]
		}
	}
	var best Trigger
	for name, rev := range revs {
		if ok, _ := path.Match(pattern, name); ok && (best.Name == "" || compareVersions(name, best.Name) > 0) {
			best = Trigger{Name: name, Rev: rev}
		}
	}
	return best
}

// follow pins the spec's follower services to the trigger. With t == nil the
// trigger is looked up first, so a manual apply deploys what a timer run would.
func (c *Ctx) follow(sp *spec.Spec, t *Trigger) error {
	followers := sp.Followers()
	if len(followers) == 0 {
		return nil
	}
	if t == nil {
		latest, err := latestTrigger(*sp.AutoUpdate, c.gitEnv(spec.AutoUpdateKeyUser))
		if err != nil {
			return fmt.Errorf("auto_update: %w", err)
		}
		t = &latest
	}
	if t.Rev == "" {
		return fmt.Errorf("auto_update: no tag matches %q in %s yet", sp.AutoUpdate.Tags, sp.AutoUpdate.Repo)
	}
	for _, i := range followers {
		sp.Services[i].Ref = t.Rev
	}
	return nil
}
