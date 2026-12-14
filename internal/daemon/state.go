//go:build unix

package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
)

// Pending records an in-flight rollout so a daemon crash can resume it.
// It contains revision IDs and digests only, never values.
type Pending struct {
	Revision       string    `json:"revision"`
	Digest         string    `json:"digest"`
	Previous       string    `json:"previous,omitempty"`
	PreviousDigest string    `json:"previousDigest,omitempty"`
	Phase          string    `json:"phase"` // write, restart, recovery
	DeploymentID   string    `json:"deploymentId,omitempty"`
	RequestedAt    time.Time `json:"requestedAt,omitempty"`
	StartedAt      time.Time `json:"startedAt"`
}

// State is the persisted, nonsecret state of one binding.
type State struct {
	Binding           string    `json:"binding"`
	Desired           string    `json:"desired,omitempty"`
	Written           string    `json:"written,omitempty"`
	WrittenDigest     string    `json:"writtenDigest,omitempty"`
	LastHealthy       string    `json:"lastHealthy,omitempty"`
	LastHealthyDigest string    `json:"lastHealthyDigest,omitempty"`
	FailedRevision    string    `json:"failedRevision,omitempty"`
	Pending           *Pending  `json:"pending,omitempty"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

type stateStore struct{ dir string }

func (s stateStore) path(id string) string { return filepath.Join(s.dir, id+".state.json") }

func (s stateStore) prepare(allowNonRoot bool) error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return errs.Newf(errs.Config, "cannot create state directory %s", s.dir)
	}
	return config.CheckRootOwned(s.dir, allowNonRoot)
}

func (s stateStore) load(id string) (State, error) {
	data, err := os.ReadFile(s.path(id))
	if os.IsNotExist(err) {
		return State{Binding: id}, nil
	}
	if err != nil {
		return State{}, errs.Newf(errs.Unavailable, "cannot read state for %s", id)
	}
	var st State
	if json.Unmarshal(data, &st) != nil || st.Binding != id {
		return State{}, errs.Newf(errs.Internal, "state file for %s is corrupt", id)
	}
	return st, nil
}

func (s stateStore) save(st State) error {
	st.UpdatedAt = time.Now().UTC()
	data, _ := json.MarshalIndent(st, "", "  ")
	return config.WriteFileAtomic(s.path(st.Binding), data, 0o600)
}
