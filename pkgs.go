package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

type pkgMgr struct {
	name      string
	installed func(pkg string) bool
	install   func(pkgs []string) error
	upgrade   func(pkgs []string) error
}

func detectPkgMgr() *pkgMgr {
	has := func(n string) bool { _, err := exec.LookPath(n); return err == nil }
	switch {
	case has("apt-get"):
		return &pkgMgr{
			name: "apt",
			installed: func(p string) bool {
				out, _ := output("dpkg-query", "-W", "-f=${Status}", p)
				return strings.Contains(out, "install ok installed")
			},
			install: func(p []string) error {
				env := append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
				if err := run("apt", "", env, "apt-get", "update", "-qq"); err != nil {
					return err
				}
				return run("apt", "", env, "apt-get", append([]string{"install", "-y", "--no-install-recommends"}, p...)...)
			},
			upgrade: func(p []string) error {
				env := append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
				if err := run("apt", "", env, "apt-get", "update", "-qq"); err != nil {
					return err
				}
				return run("apt", "", env, "apt-get", append([]string{"install", "-y", "--only-upgrade", "--no-install-recommends"}, p...)...)
			},
		}
	case has("dnf") || has("yum"):
		bin := "dnf"
		if !has("dnf") {
			bin = "yum"
		}
		return &pkgMgr{
			name:      bin,
			installed: func(p string) bool { return exec.Command("rpm", "-q", p).Run() == nil },
			install: func(p []string) error {
				return run(bin, "", nil, bin, append([]string{"install", "-y"}, p...)...)
			},
			upgrade: func(p []string) error {
				return run(bin, "", nil, bin, append([]string{"upgrade", "-y"}, p...)...)
			},
		}
	case has("apk"):
		return &pkgMgr{
			name:      "apk",
			installed: func(p string) bool { return exec.Command("apk", "info", "-e", p).Run() == nil },
			install: func(p []string) error {
				return run("apk", "", nil, "apk", append([]string{"add", "--no-cache"}, p...)...)
			},
			upgrade: func(p []string) error {
				return run("apk", "", nil, "apk", append([]string{"add", "--no-cache", "--upgrade"}, p...)...)
			},
		}
	}
	return nil
}

// MissingPackages returns packages not yet installed.
func MissingPackages(pkgs []string) (missing []string, mgr *pkgMgr, err error) {
	if len(pkgs) == 0 {
		return nil, nil, nil
	}
	mgr = detectPkgMgr()
	if mgr == nil {
		return nil, nil, fmt.Errorf("packages requested but no supported package manager (apt, dnf, yum, apk) found")
	}
	for _, p := range pkgs {
		if !mgr.installed(p) {
			missing = append(missing, p)
		}
	}
	return missing, mgr, nil
}
