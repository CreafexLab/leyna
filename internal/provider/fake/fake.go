// Package fake is a test and demo provider. It implements the same contract
// as real adapters with deliberately nonnumeric version IDs, opaque ETags,
// failure injection and call counters. It can keep state in memory or in a
// directory shared between processes (for CLI, UI and daemon demos).
//
// The fake stores fake secrets in plaintext. Never point it at real values.
package fake

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

type version struct {
	ID      string    `json:"id"`
	Created time.Time `json:"created"`
	State   string    `json:"state"`
	Data    []byte    `json:"data"`
}

type secret struct {
	Etag     string            `json:"etag"`
	Aliases  map[string]string `json:"aliases"`
	Versions []version         `json:"versions"`
}

// Hooks lets tests inject behavior. All hooks are optional.
type Hooks struct {
	// BeforeAlias runs after a candidate version is stored and before the
	// alias update; it can modify the store to simulate a concurrent writer.
	BeforeAlias func(ref provider.Ref)
	// Fail returns an error to inject for an operation ("head", "read",
	// "add", "alias", "history"), or nil.
	Fail func(op string, ref provider.Ref) error
}

// Store is a fake provider.
type Store struct {
	mu      sync.Mutex
	mem     map[string]*secret
	dir     string
	caps    provider.Capabilities
	Hooks   Hooks
	counter atomic.Int64

	HeadCalls atomic.Int64
	ReadCalls atomic.Int64
}

// DefaultCapabilities mirrors the GCP adapter.
func DefaultCapabilities() provider.Capabilities {
	return provider.Capabilities{ConditionalPublish: true, History: true, MetadataChecks: true, Integrity: true, Adopt: true, MaxPayloadBytes: bundle.DefaultMaxBytes}
}

// NewMemory returns an in-memory fake.
func NewMemory() *Store {
	return &Store{mem: map[string]*secret{}, caps: DefaultCapabilities()}
}

// NewDir returns a fake backed by dir, safe across processes.
func NewDir(dir string) (*Store, error) {
	if !filepath.IsAbs(dir) {
		return nil, errs.New(errs.Config, "fake store directory must be absolute")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, errs.New(errs.Config, "cannot create fake store directory")
	}
	return &Store{dir: dir, caps: DefaultCapabilities()}, nil
}

// SetCapabilities overrides advertised capabilities (contract tests).
func (s *Store) SetCapabilities(c provider.Capabilities) { s.caps = c }

// Capabilities implements provider.Reader.
func (s *Store) Capabilities() provider.Capabilities { return s.caps }

func key(ref provider.Ref) string { return ref.ProjectID + "/" + ref.Secret }

func (s *Store) newID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "rev-" + hex.EncodeToString(b[:]) + "-" + itoa36(s.counter.Add(1))
}

func itoa36(n int64) string {
	const digits = "abcdefghijklmnopqrstuvwxyz"
	if n == 0 {
		return "a"
	}
	var out []byte
	for n > 0 {
		out = append([]byte{digits[n%26]}, out...)
		n /= 26
	}
	return string(out)
}

func newEtag() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return `"` + hex.EncodeToString(b[:]) + `"`
}

// with runs fn with exclusive access to one secret's state. If create is
// true a missing secret is created empty.
func (s *Store) with(ref provider.Ref, create bool, fn func(sec *secret) (bool, error)) error {
	if ref.Provider != "fake" {
		return errs.New(errs.Config, "fake store received a non-fake reference")
	}
	if s.dir == "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		sec, ok := s.mem[key(ref)]
		if !ok {
			if !create {
				return errs.Newf(errs.NotFound, "secret %s does not exist", ref.Secret)
			}
			sec = &secret{Etag: newEtag(), Aliases: map[string]string{}}
			s.mem[key(ref)] = sec
		}
		_, err := fn(sec)
		return err
	}
	return s.withFile(ref, create, fn)
}

func (s *Store) path(ref provider.Ref) string {
	return filepath.Join(s.dir, ref.ProjectID, ref.Secret+".json")
}

func (s *Store) denied(ref provider.Ref) error {
	if s.dir == "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(s.dir, ref.ProjectID, ref.Secret+".deny")); err == nil {
		return errs.Newf(errs.PermissionDenied, "the provider denied access to %s", ref.Secret)
	}
	return nil
}

func (s *Store) inject(op string, ref provider.Ref) error {
	if err := s.denied(ref); err != nil {
		return err
	}
	if s.Hooks.Fail != nil {
		return s.Hooks.Fail(op, ref)
	}
	return nil
}

// Create provisions an empty secret (the documented setup step).
func (s *Store) Create(ref provider.Ref) error {
	return s.with(ref, true, func(*secret) (bool, error) { return true, nil })
}

// AddUnpublished stores a version without moving the alias, as a direct
// console write would. It returns the version ID.
func (s *Store) AddUnpublished(ref provider.Ref, data []byte) (string, error) {
	var id string
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		id = s.newID()
		sec.Versions = append(sec.Versions, version{ID: id, Created: time.Now().UTC(), State: "enabled", Data: data})
		return true, nil
	})
	return id, err
}

// SetState changes a version's state (enabled, disabled, destroyed).
func (s *Store) SetState(ref provider.Ref, id, state string) error {
	return s.with(ref, false, func(sec *secret) (bool, error) {
		for i := range sec.Versions {
			if sec.Versions[i].ID == id {
				sec.Versions[i].State = state
				if state == "destroyed" {
					sec.Versions[i].Data = nil
				}
				return true, nil
			}
		}
		return false, errs.New(errs.NotFound, "version not found")
	})
}

// RemoveAlias deletes the published pointer (tests "missing alias").
func (s *Store) RemoveAlias(ref provider.Ref) error {
	return s.with(ref, false, func(sec *secret) (bool, error) {
		delete(sec.Aliases, "current")
		sec.Etag = newEtag()
		return true, nil
	})
}

// Head implements provider.Reader.
func (s *Store) Head(ctx context.Context, ref provider.Ref) (provider.Head, error) {
	s.HeadCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return provider.Head{}, errs.Wrap(errs.Unavailable, err, "request cancelled")
	}
	if err := s.inject("head", ref); err != nil {
		return provider.Head{}, err
	}
	var h provider.Head
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		h = provider.Head{Version: sec.Aliases["current"], Token: sec.Etag}
		return false, nil
	})
	return h, err
}

// Read implements provider.Reader.
func (s *Store) Read(ctx context.Context, ref provider.Ref, ver string) (bundle.Bundle, error) {
	s.ReadCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return bundle.Bundle{}, errs.Wrap(errs.Unavailable, err, "request cancelled")
	}
	if err := s.inject("read", ref); err != nil {
		return bundle.Bundle{}, err
	}
	var data []byte
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		for _, v := range sec.Versions {
			if v.ID == ver {
				switch v.State {
				case "enabled":
					data = append([]byte{}, v.Data...)
					return false, nil
				case "disabled":
					return false, errs.Newf(errs.NotFound, "version %s of %s is disabled", ver, ref.Secret)
				default:
					return false, errs.Newf(errs.NotFound, "version %s of %s is destroyed", ver, ref.Secret)
				}
			}
		}
		return false, errs.Newf(errs.NotFound, "version %s of %s does not exist", ver, ref.Secret)
	})
	if err != nil {
		return bundle.Bundle{}, err
	}
	return bundle.ParseJSON(data, s.caps.MaxPayloadBytes)
}

// Publish implements provider.Manager.
func (s *Store) Publish(ctx context.Context, ref provider.Ref, base provider.Head, next bundle.Bundle) (provider.Head, error) {
	if err := provider.RequireConditional(s); err != nil {
		return provider.Head{}, err
	}
	data := next.Marshal()
	if len(data) > s.caps.MaxPayloadBytes {
		return provider.Head{}, errs.Newf(errs.Limit, "encoded bundle is %d bytes, above the %d byte limit", len(data), s.caps.MaxPayloadBytes)
	}
	if err := s.inject("add", ref); err != nil {
		return provider.Head{}, err
	}
	var id string
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		if sec.Etag != base.Token || sec.Aliases["current"] != base.Version {
			return false, errs.New(errs.Conflict, "the published revision changed since this edit began")
		}
		id = s.newID()
		sec.Versions = append(sec.Versions, version{ID: id, Created: time.Now().UTC(), State: "enabled", Data: data})
		return true, nil
	})
	if err != nil {
		return provider.Head{}, err
	}
	if s.Hooks.BeforeAlias != nil {
		s.Hooks.BeforeAlias(ref)
	}
	return s.moveAlias(ctx, ref, base, id)
}

func (s *Store) moveAlias(_ context.Context, ref provider.Ref, base provider.Head, id string) (provider.Head, error) {
	if err := s.inject("alias", ref); err != nil {
		return provider.Head{}, err
	}
	var h provider.Head
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		if sec.Etag != base.Token {
			return false, errs.New(errs.Conflict, "another publication won; the new candidate stays unpublished")
		}
		sec.Aliases["current"] = id
		sec.Etag = newEtag()
		h = provider.Head{Version: id, Token: sec.Etag}
		return true, nil
	})
	return h, err
}

// Adopt implements provider.Adopter.
func (s *Store) Adopt(ctx context.Context, ref provider.Ref, base provider.Head, id string) (provider.Head, error) {
	if _, err := s.Read(ctx, ref, id); err != nil {
		return provider.Head{}, err
	}
	return s.moveAlias(ctx, ref, base, id)
}

// History implements provider.Manager. Cursors are opaque offsets.
func (s *Store) History(ctx context.Context, ref provider.Ref, cursor string) (provider.Page, error) {
	if err := s.inject("history", ref); err != nil {
		return provider.Page{}, err
	}
	var p provider.Page
	err := s.with(ref, false, func(sec *secret) (bool, error) {
		vs := append([]version{}, sec.Versions...)
		sort.SliceStable(vs, func(i, j int) bool { return vs[i].Created.After(vs[j].Created) })
		start := 0
		if cursor != "" {
			found := false
			for i, v := range vs {
				if v.ID == cursor {
					start, found = i, true
					break
				}
			}
			if !found {
				return false, errs.New(errs.Usage, "invalid history cursor")
			}
		}
		const pageSize = 20
		for i := start; i < len(vs) && i < start+pageSize; i++ {
			v := vs[i]
			p.Revisions = append(p.Revisions, provider.Revision{Version: v.ID, Created: v.Created, State: provider.VersionState(v.State), Current: sec.Aliases["current"] == v.ID})
		}
		if start+pageSize < len(vs) {
			p.Next = vs[start+pageSize].ID
		}
		return false, nil
	})
	return p, err
}

// Snapshot returns the raw state for assertions in tests.
func (s *Store) Snapshot(ref provider.Ref) (aliases map[string]string, versions int, err error) {
	err = s.with(ref, false, func(sec *secret) (bool, error) {
		aliases = map[string]string{}
		for k, v := range sec.Aliases {
			aliases[k] = v
		}
		versions = len(sec.Versions)
		return false, nil
	})
	return
}

func encode(sec *secret) ([]byte, error) { return json.MarshalIndent(sec, "", "  ") }
