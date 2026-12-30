package engine

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Deployment is one entry in a service's history. The last entry is live.
// The rendered unit is stored so rollback can restore the exact old unit.
type Deployment struct {
	ID   string `json:"id"`
	Rev  string `json:"rev"`
	Unit string `json:"unit,omitempty"`
	// Timer is the .timer unit of a scheduled job.
	Timer string    `json:"timer,omitempty"`
	At    time.Time `json:"at"`

	// Health settings are stored so rollback works without the spec.
	HealthURL     string `json:"health_url,omitempty"`
	HealthTimeout string `json:"health_timeout,omitempty"`
}

type SvcState struct {
	History []Deployment `json:"history"`
}

func (s *SvcState) Live() *Deployment {
	if s == nil || len(s.History) == 0 {
		return nil
	}
	return &s.History[len(s.History)-1]
}

func (s *SvcState) Previous() *Deployment {
	if s == nil || len(s.History) < 2 {
		return nil
	}
	return &s.History[len(s.History)-2]
}

// FileState records what deployable wrote for a managed file, so it can be
// removed safely (only if unmodified) when it leaves the spec.
type FileState struct {
	SHA256   string `json:"sha256"`
	OnChange string `json:"on_change,omitempty"`
}

type State struct {
	Services map[string]*SvcState  `json:"services"`
	Files    map[string]*FileState `json:"files,omitempty"`
	Tasks    map[string]*TaskState `json:"tasks,omitempty"`
}

func (c *Ctx) statePath() string { return filepath.Join(c.StateDir, "state.json") }

func (c *Ctx) LoadState() (*State, error) {
	st := &State{Services: map[string]*SvcState{}, Files: map[string]*FileState{}, Tasks: map[string]*TaskState{}}
	b, err := os.ReadFile(c.statePath())
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, fmt.Errorf("corrupt %s: %w", c.statePath(), err)
	}
	if st.Services == nil {
		st.Services = map[string]*SvcState{}
	}
	if st.Files == nil {
		st.Files = map[string]*FileState{}
	}
	if st.Tasks == nil {
		st.Tasks = map[string]*TaskState{}
	}
	return st, nil
}

// SaveState writes atomically (tmp + rename).
func (c *Ctx) SaveState(st *State) error {
	if err := os.MkdirAll(c.StateDir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := c.statePath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, c.statePath())
}

// ErrLocked means another run holds the lock.
var ErrLocked = errors.New("another deployable run is in progress")

// Lock takes an exclusive lock so two deployable runs can't collide.
func (c *Ctx) Lock() (func(), error) {
	if err := os.MkdirAll(c.StateDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(c.StateDir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("%w (lock %s)", ErrLocked, f.Name())
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
