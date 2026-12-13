package core

import (
	"context"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

// Snapshot is the published state an edit begins from.
type Snapshot struct {
	Head   provider.Head
	Bundle bundle.Bundle
}

// Published reports whether a revision is published.
func (s Snapshot) Published() bool { return s.Head.Published() }

// ReadSnapshot reads the published head and its bundle. An unpublished
// secret yields an empty snapshot (for initial publication); callers that
// need values must check Published.
func (w *Workspace) ReadSnapshot(ctx context.Context, t Target) (provider.Manager, Snapshot, error) {
	m, err := w.Client(ctx, t.Project)
	if err != nil {
		return nil, Snapshot{}, err
	}
	h, err := m.Head(ctx, t.Ref)
	if err != nil {
		return m, Snapshot{}, ProdDenialHint(t, err)
	}
	if !h.Published() {
		return m, Snapshot{Head: h, Bundle: bundle.Empty()}, nil
	}
	b, err := m.Read(ctx, t.Ref, h.Version)
	if err != nil {
		return m, Snapshot{}, ProdDenialHint(t, err)
	}
	return m, Snapshot{Head: h, Bundle: b}, nil
}

// ReadPublished is ReadSnapshot that fails closed when nothing is published.
func (w *Workspace) ReadPublished(ctx context.Context, t Target) (Snapshot, error) {
	_, s, err := w.ReadSnapshot(ctx, t)
	if err != nil {
		return Snapshot{}, err
	}
	if !s.Published() {
		return Snapshot{}, errs.Newf(errs.NotPublished, "%s has no published revision", t.Label()).
			WithHint("publish a first revision with leyna import or leyna set")
	}
	return s, nil
}

// Plan is a reviewed candidate.
type Plan struct {
	Target  Target
	Base    Snapshot
	Next    bundle.Bundle
	Summary bundle.Summary
	Report  bundle.Report
}

// NoOp reports whether the candidate equals the base.
func (p Plan) NoOp() bool { return p.Summary.NoOp() && p.Base.Published() }

// PublishCheck validates a candidate for publication: structure, reserved
// names, size, and required names present must be nonempty. Missing
// required names are reported (and block runtime use) but do not block
// publication, so bundles can be built up incrementally.
func PublishCheck(t Target, b bundle.Bundle, maxBytes int) (bundle.Report, error) {
	pol := t.Policy
	pol.MaxBytes = maxBytes
	r := pol.Inspect(b)
	if r.Bytes > r.MaxBytes {
		return r, errs.Newf(errs.Limit, "encoded bundle is %d bytes, above the %d byte limit", r.Bytes, r.MaxBytes)
	}
	if len(r.Reserved) > 0 {
		return r, errs.New(errs.Validation, "bundle contains reserved process-control or credential-routing names").
			WithNames(r.Reserved).
			WithHint("rename these variables; credential names can be allowed only in trusted operator or daemon policy")
	}
	if len(r.Empty) > 0 {
		return r, errs.New(errs.Validation, "required variables must not be empty").WithNames(r.Empty)
	}
	return r, nil
}

// NewPlan validates next against base.
func NewPlan(t Target, m provider.Reader, base Snapshot, next bundle.Bundle) (Plan, error) {
	if err := provider.RequireConditional(m); err != nil {
		return Plan{}, err
	}
	rep, err := PublishCheck(t, next, m.Capabilities().MaxPayloadBytes)
	if err != nil {
		return Plan{}, err
	}
	return Plan{Target: t, Base: base, Next: next, Summary: bundle.Diff(base.Bundle, next), Report: rep}, nil
}

// ConflictError carries the names another publication changed.
func conflictError(winner Snapshot, base Snapshot) error {
	changed := bundle.Diff(base.Bundle, winner.Bundle).Affected()
	return errs.New(errs.Conflict, "another publication won while this change was being reviewed; nothing was overwritten").
		WithNames(changed).
		WithHint("review the listed names (changed by the other publication) and retry from the new revision")
}

// Publish executes a plan with the same conflict checks for every frontend.
// It returns the new head (or the base head for a no-op).
func (w *Workspace) Publish(ctx context.Context, p Plan) (provider.Head, error) {
	if p.NoOp() {
		return p.Base.Head, nil
	}
	m, err := w.Client(ctx, p.Target.Project)
	if err != nil {
		return provider.Head{}, err
	}
	h, err := m.Publish(ctx, p.Target.Ref, p.Base.Head, p.Next)
	if errs.Is(err, errs.Conflict) {
		_, winner, rerr := w.ReadSnapshot(ctx, p.Target)
		if rerr != nil {
			return provider.Head{}, err
		}
		return provider.Head{}, conflictError(winner, p.Base)
	}
	if err != nil {
		return provider.Head{}, ProdDenialHint(p.Target, err)
	}
	return h, nil
}

// ReadVersion reads one immutable revision.
func (w *Workspace) ReadVersion(ctx context.Context, t Target, version string) (bundle.Bundle, error) {
	m, err := w.Client(ctx, t.Project)
	if err != nil {
		return bundle.Bundle{}, err
	}
	b, err := m.Read(ctx, t.Ref, version)
	return b, ProdDenialHint(t, err)
}

// History lists revisions.
func (w *Workspace) History(ctx context.Context, t Target, cursor string) (provider.Page, error) {
	m, err := w.Client(ctx, t.Project)
	if err != nil {
		return provider.Page{}, err
	}
	if !m.Capabilities().History {
		return provider.Page{}, errs.New(errs.Unsupported, "this provider does not keep history")
	}
	p, err := m.History(ctx, t.Ref, cursor)
	return p, ProdDenialHint(t, err)
}

// PlanRestore copies an older readable revision into a new candidate.
func (w *Workspace) PlanRestore(ctx context.Context, t Target, version string) (Plan, error) {
	m, base, err := w.ReadSnapshot(ctx, t)
	if err != nil {
		return Plan{}, err
	}
	if version == base.Head.Version {
		return Plan{}, errs.Newf(errs.Usage, "version %s is already the published revision", version)
	}
	old, err := m.Read(ctx, t.Ref, version)
	if err != nil {
		return Plan{}, ProdDenialHint(t, err)
	}
	return NewPlan(t, m, base, old)
}

// CompareResult is a name-level comparison of two environments.
type CompareResult struct {
	Left         string                `json:"left"`
	Right        string                `json:"right"`
	LeftVersion  string                `json:"leftVersion,omitempty"`
	RightVersion string                `json:"rightVersion,omitempty"`
	LeftError    *errs.Error           `json:"leftError,omitempty"`
	RightError   *errs.Error           `json:"rightError,omitempty"`
	Entries      []bundle.CompareEntry `json:"entries"`
}

// Compare compares two environments in memory. A side that cannot be read,
// or whose pre-check failed (leftErr/rightErr, e.g. a locked production
// environment), is reported as unavailable rather than failing the whole
// comparison, and is not fetched.
func (w *Workspace) Compare(ctx context.Context, left, right Target, leftErr, rightErr *errs.Error) CompareResult {
	res := CompareResult{Left: left.Env, Right: right.Env, LeftError: leftErr, RightError: rightErr}
	read := func(t Target, pre *errs.Error) (*bundle.Bundle, string, *errs.Error) {
		if pre != nil {
			return nil, "", pre
		}
		s, err := w.ReadPublished(ctx, t)
		if err != nil {
			return nil, "", errs.Sanitize(err)
		}
		return &s.Bundle, s.Head.Version, nil
	}
	lb, lv, le := read(left, leftErr)
	rb, rv, re := read(right, rightErr)
	res.LeftVersion, res.RightVersion, res.LeftError, res.RightError = lv, rv, le, re
	// Show the readable side's names even if the other is inaccessible.
	if lb == nil && rb != nil {
		res.Entries = bundle.CompareBundles(rb, nil)
	} else {
		res.Entries = bundle.CompareBundles(lb, rb)
	}
	return res
}

// NameState is a name-only view of one variable.
type NameState struct {
	Name     string `json:"name"`
	Required bool   `json:"required"`
	Empty    bool   `json:"empty"`
	Reserved bool   `json:"reserved"`
	Present  bool   `json:"present"`
}

// Names returns name-level state, including missing required names.
func Names(t Target, b bundle.Bundle) []NameState {
	req := map[string]bool{}
	for _, n := range t.Policy.Required {
		req[n] = true
	}
	rep := t.Policy.Inspect(b)
	reserved := map[string]bool{}
	for _, n := range rep.Reserved {
		reserved[n] = true
	}
	var out []NameState
	for _, n := range b.Names() {
		v, _ := b.Get(n)
		out = append(out, NameState{Name: n, Required: req[n], Empty: v == "", Reserved: reserved[n], Present: true})
	}
	for _, n := range rep.Missing {
		out = append(out, NameState{Name: n, Required: true})
	}
	return out
}
