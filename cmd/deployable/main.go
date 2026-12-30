package main

import (
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"deployable/internal/engine"
	"deployable/internal/spec"
	"deployable/internal/system"
	"deployable/internal/ui"
)

var version = "dev"

const usage = `deployable - deploy an application onto this server from one command

Usage:
  deployable plan     [-f spec]            show what apply would change
  deployable apply    [-f spec] [--prune] [--upgrade-packages] [--no-input] [--no-color]
                                       make the server match the spec
  deployable auto-update run           check the [auto_update] repo now
  deployable auto-update disable       turn auto-update off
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
		fmt.Fprint(os.Stderr, ui.FormatError(err))
		os.Exit(1)
	}
}

type flags struct {
	ctx        *engine.Ctx
	file       string
	prune      bool
	keep       int
	positional []string
}

func parse(name string, args []string, extra func(*flag.FlagSet, *flags)) (*flags, error) {
	f := &flags{ctx: &engine.Ctx{}}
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
		f.ctx.Init = system.Noop{}
	} else {
		f.ctx.Init = system.Systemd{}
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

func needRoot(c *engine.Ctx) error {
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
		fs.BoolFunc("no-color", "disable colored output (also: NO_COLOR=1)", func(string) error { ui.DisableColor(); return nil })
		fs.BoolVar(&ui.NoInput, "no-input", false, "never let steps prompt, even from a terminal (also: DEPLOYABLE_NO_INPUT=1)")
	}
	switch cmd {
	case "plan", "apply":
		f, err := parse(cmd, args, specFlags)
		if err != nil {
			return err
		}
		sp, err := spec.Load(f.specSource())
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
		return c.Converge(sp, engine.Options{Apply: cmd == "apply", Prune: f.prune})

	case "auto-update":
		if len(args) == 0 || (args[0] != "run" && args[0] != "disable") {
			return fmt.Errorf("usage: deployable auto-update run|disable")
		}
		f, err := parse(cmd, args[1:], nil)
		if err != nil {
			return err
		}
		c := f.ctx
		if err := needRoot(c); err != nil {
			return err
		}
		if args[0] == "run" {
			return c.RunAutoUpdate()
		}
		unlock, err := c.Lock()
		if err != nil {
			return err
		}
		defer unlock()
		return c.DisableAutoUpdate()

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
		return f.ctx.StatusAutoUpdate()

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
		return c.GC(f.keep)

	case "version", "--version", "-v":
		fmt.Println("deployable", version)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	}
	return fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
}
