package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

var version = "dev"

const usage = `deployable - deploy an application onto this server from one command

Usage:
  deployable plan     [-f spec]            show what apply would change
  deployable apply    [-f spec] [--prune] [--upgrade-packages] [--no-input] [--no-color]
                                       make the server match the spec
  deployable status                        show live releases and service state
  deployable rollback <service>            switch back to the previous release
  deployable gc       [--keep N]           delete old releases not needed for rollback
  deployable version

The spec (-f) is a local file, an http(s) URL, or a git repo:
  https://github.com/you/infra.git//path/deployable.toml#ref
Default: ./deployable.toml
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	if err := dispatch(cmd, args); err != nil {
		fmt.Fprint(os.Stderr, formatError(err))
		os.Exit(1)
	}
}

type flags struct {
	ctx        *Ctx
	file       string
	prune      bool
	keep       int
	positional []string
}

func parse(name string, args []string, extra func(*flag.FlagSet, *flags)) (*flags, error) {
	f := &flags{ctx: &Ctx{}}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.StringVar(&f.ctx.OptDir, "opt-dir", "/opt", "directory holding releases")
	fs.StringVar(&f.ctx.StateDir, "state-dir", "/var/lib/deployable", "directory for deployable state")
	fs.StringVar(&f.ctx.UnitDir, "unit-dir", "/etc/systemd/system", "systemd unit directory")
	fs.BoolVar(&f.ctx.NoSystemd, "no-systemd", false, "don't call systemctl (log only)")
	fs.IntVar(&f.ctx.SettleSec, "settle", 3, "seconds a unit must stay active to count as healthy")
	if extra != nil {
		extra(fs, f)
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	f.positional = fs.Args()
	var err error
	if f.ctx.OptDir, err = filepath.Abs(f.ctx.OptDir); err != nil {
		return nil, err
	}
	if f.ctx.NoSystemd {
		f.ctx.Init = noopInit{}
	} else {
		f.ctx.Init = systemd{}
	}
	return f, nil
}

func (f *flags) specSource() string {
	if f.file != "" {
		return f.file
	}
	if len(f.positional) > 0 {
		return f.positional[0]
	}
	return "deployable.toml"
}

func needRoot(c *Ctx) error {
	if !c.NoSystemd {
		if _, err := exec.LookPath("systemctl"); err != nil {
			return fmt.Errorf("systemctl not found; use --no-systemd for a dry environment")
		}
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("must run as root (try: sudo deployable ...)")
	}
	return nil
}

func dispatch(cmd string, args []string) error {
	specFlags := func(fs *flag.FlagSet, f *flags) {
		fs.StringVar(&f.file, "f", "", "spec file, URL or git repo")
		fs.BoolVar(&f.prune, "prune", false, "remove services and managed files that are no longer in the spec")
		fs.BoolVar(&f.ctx.UpgradePackages, "upgrade-packages", false, "also upgrade the packages listed in the spec")
		fs.BoolFunc("no-color", "disable colored output (also: NO_COLOR=1)", func(string) error { colorOut, colorErr = false, false; return nil })
		fs.BoolVar(&noInput, "no-input", false, "never let steps prompt, even from a terminal (also: DEPLOYABLE_NO_INPUT=1)")
	}
	switch cmd {
	case "plan", "apply":
		f, err := parse(cmd, args, specFlags)
		if err != nil {
			return err
		}
		sp, err := LoadSpec(f.specSource())
		if err != nil {
			return err
		}
		c := f.ctx
		if cmd == "apply" {
			if err := needRoot(c); err != nil {
				return err
			}
			unlock, err := c.Lock()
			if err != nil {
				return err
			}
			defer unlock()
		}
		// Before the plan: planning already needs access to the repos.
		ready, err := c.SetupDeployKeys(sp, cmd == "apply")
		if err != nil || !ready {
			return err
		}
		st, err := c.LoadState()
		if err != nil {
			return err
		}
		p, err := c.BuildPlan(sp, st)
		if err != nil {
			return err
		}
		p.Print(f.prune)
		if cmd == "plan" {
			return nil
		}
		if p.Empty(f.prune) {
			logf("Nothing to do.")
		} else {
			logf("")
			if err := c.Apply(sp, st, p, f.prune); err != nil {
				return err
			}
		}
		logf("\nApply complete.")
		return nil

	case "status":
		f, err := parse(cmd, args, nil)
		if err != nil {
			return err
		}
		st, err := f.ctx.LoadState()
		if err != nil {
			return err
		}
		f.ctx.Status(st)
		f.ctx.StatusFiles(st)
		f.ctx.StatusTasks(st)
		return nil

	case "rollback":
		f, err := parse(cmd, args, nil)
		if err != nil {
			return err
		}
		if len(f.positional) != 1 {
			return fmt.Errorf("usage: deployable rollback <service>")
		}
		c := f.ctx
		if err := needRoot(c); err != nil {
			return err
		}
		unlock, err := c.Lock()
		if err != nil {
			return err
		}
		defer unlock()
		st, err := c.LoadState()
		if err != nil {
			return err
		}
		return c.Rollback(f.positional[0], st)

	case "gc":
		f, err := parse(cmd, args, func(fs *flag.FlagSet, f *flags) {
			fs.IntVar(&f.keep, "keep", 3, "previous releases to keep per service")
		})
		if err != nil {
			return err
		}
		c := f.ctx
		unlock, err := c.Lock()
		if err != nil {
			return err
		}
		defer unlock()
		st, err := c.LoadState()
		if err != nil {
			return err
		}
		for name, ss := range st.Services {
			if n := f.keep + 1; len(ss.History) > n {
				ss.History = ss.History[len(ss.History)-n:]
			}
			c.gcService(name, ss)
		}
		return c.SaveState(st)

	case "version", "--version", "-v":
		fmt.Println("deployable", version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}
