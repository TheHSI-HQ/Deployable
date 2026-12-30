package engine

import (
	"deployable/internal/system"
)

// Ctx holds paths and the init-system backend for one run.
type Ctx struct {
	OptDir    string // releases live here: <OptDir>/<name>.<id>
	StateDir  string
	UnitDir   string
	NoSystemd bool
	Init      system.Init
	SettleSec int // seconds a unit must stay active before it counts as healthy

	UpgradePackages bool // also upgrade (not just install) the spec's packages

	SSHKeys map[string]string // service -> private key from [[setup_deploykey]]
}
