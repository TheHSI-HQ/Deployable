package system

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"deployable/internal/shell"
)

type PkgMgr struct {
	name      string
	Installed func(pkg string) bool
	Install   func(pkgs []string) error
	Upgrade   func(pkgs []string) error
}

func detectPkgMgr() *PkgMgr {
	has := func(n string) bool { _, err := exec.LookPath(n); return err == nil }
	switch {
	case has("apt-get"):
		return &PkgMgr{
			name: "apt",
			Installed: func(p string) bool {
				out, _ := shell.Output("dpkg-query", "-W", "-f=${Status}", p)
				return strings.Contains(out, "install ok installed")
			},
			Install: func(p []string) error {
				env := append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
				if err := shell.Run("apt", "", env, "apt-get", "update", "-qq"); err != nil {
					return err
				}
				return shell.Run("apt", "", env, "apt-get", append([]string{"install", "-y", "--no-install-recommends"}, p...)...)
			},
			Upgrade: func(p []string) error {
				env := append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
				if err := shell.Run("apt", "", env, "apt-get", "update", "-qq"); err != nil {
					return err
				}
				return shell.Run("apt", "", env, "apt-get", append([]string{"install", "-y", "--only-upgrade", "--no-install-recommends"}, p...)...)
			},
		}
	case has("dnf") || has("yum"):
		bin := "dnf"
		if !has("dnf") {
			bin = "yum"
		}
		return &PkgMgr{
			name:      bin,
			Installed: func(p string) bool { return exec.Command("rpm", "-q", p).Run() == nil },
			Install: func(p []string) error {
				return shell.Run(bin, "", nil, bin, append([]string{"install", "-y"}, p...)...)
			},
			Upgrade: func(p []string) error {
				return shell.Run(bin, "", nil, bin, append([]string{"upgrade", "-y"}, p...)...)
			},
		}
	case has("apk"):
		return &PkgMgr{
			name:      "apk",
			Installed: func(p string) bool { return exec.Command("apk", "info", "-e", p).Run() == nil },
			Install: func(p []string) error {
				return shell.Run("apk", "", nil, "apk", append([]string{"add", "--no-cache"}, p...)...)
			},
			Upgrade: func(p []string) error {
				return shell.Run("apk", "", nil, "apk", append([]string{"add", "--no-cache", "--upgrade"}, p...)...)
			},
		}
	}
	return nil
}

// MissingPackages returns packages not yet installed.
func MissingPackages(pkgs []string) (missing []string, mgr *PkgMgr, err error) {
	if len(pkgs) == 0 {
		return nil, nil, nil
	}
	mgr = detectPkgMgr()
	if mgr == nil {
		return nil, nil, fmt.Errorf("packages requested but no supported package manager (apt, dnf, yum, apk) found")
	}
	for _, p := range pkgs {
		if !mgr.Installed(p) {
			missing = append(missing, p)
		}
	}
	return missing, mgr, nil
}
