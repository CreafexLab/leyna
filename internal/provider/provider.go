// Package provider defines Leyna's portable storage contract. CLI, UI,
// daemon, MCP and backup code depend only on this package, never on a cloud
// SDK. Version IDs and revision tokens are opaque strings.
package provider

import (
	"context"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// Ref identifies one bundle (one access boundary).
type Ref struct {
	Provider  string // e.g. "gcp"
	ProjectID string // cloud project or namespace
	Secret    string // secret ID
}

// String returns the full resource identity.
func (r Ref) String() string {
	return r.Provider + ":projects/" + r.ProjectID + "/secrets/" + r.Secret
}

// Head is the published pointer of a bundle.
type Head struct {
	// Version is the published version ID; empty when nothing is published.
	Version string `json:"version"`
	// Token is an opaque concurrency token (e.g. an ETag) for the pointer.
	Token string `json:"token"`
}

// Published reports whether a version is published.
func (h Head) Published() bool { return h.Version != "" }

// VersionState is a provider-neutral version state.
type VersionState string

const (
	Enabled   VersionState = "enabled"
	Disabled  VersionState = "disabled"
	Destroyed VersionState = "destroyed"
	Unknown   VersionState = "unknown"
)

// Revision is metadata about one stored version. It never carries values.
type Revision struct {
	Version string       `json:"version"`
	Created time.Time    `json:"created"`
	State   VersionState `json:"state"`
	Current bool         `json:"current"`
}

// Page is one page of history, newest first.
type Page struct {
	Revisions []Revision `json:"revisions"`
	Next      string     `json:"next,omitempty"`
}

// Capabilities advertises which semantics an adapter provides. Future
// adapters must report missing semantics explicitly.
type Capabilities struct {
	ConditionalPublish bool `json:"conditionalPublish"`
	History            bool `json:"history"`
	MetadataChecks     bool `json:"metadataChecks"` // cheap Head without payload
	Integrity          bool `json:"integrity"`      // checksums on read and write
	Adopt              bool `json:"adopt"`
	MaxPayloadBytes    int  `json:"maxPayloadBytes"`
}

// Reader is the portable read contract.
type Reader interface {
	// Head returns the published pointer. It must not read payloads.
	Head(ctx context.Context, ref Ref) (Head, error)
	// Read returns the immutable contents of a specific version.
	Read(ctx context.Context, ref Ref, version string) (bundle.Bundle, error)
	Capabilities() Capabilities
}

// Manager adds management operations.
type Manager interface {
	Reader
	// Publish stores next as a new immutable version and moves the
	// published pointer to it, conditional on base still being current.
	// It returns errs.Conflict if base is stale, errs.Ambiguous when the
	// outcome is unknown and must be reconciled before retrying.
	Publish(ctx context.Context, ref Ref, base Head, next bundle.Bundle) (Head, error)
	// History lists stored versions, newest first.
	History(ctx context.Context, ref Ref, cursor string) (Page, error)
}

// Adopter can publish an existing version (adoption of a preexisting
// secret). The caller validates the version first.
type Adopter interface {
	Adopt(ctx context.Context, ref Ref, base Head, version string) (Head, error)
}

// ReadCurrent reads the published bundle, failing closed when nothing is
// published. It never falls back to a "latest" version.
func ReadCurrent(ctx context.Context, r Reader, ref Ref) (Head, bundle.Bundle, error) {
	h, err := r.Head(ctx, ref)
	if err != nil {
		return Head{}, bundle.Bundle{}, err
	}
	if !h.Published() {
		return h, bundle.Bundle{}, errs.Newf(errs.NotPublished, "%s has no published revision", ref.Secret).
			WithHint("publish a first revision with leyna import or leyna set, or adopt an existing version with leyna adopt")
	}
	b, err := r.Read(ctx, ref, h.Version)
	if err != nil {
		return h, bundle.Bundle{}, err
	}
	return h, b, nil
}

// RequireConditional rejects unsafe edits on adapters without conditional
// publication.
func RequireConditional(m Reader) error {
	if !m.Capabilities().ConditionalPublish {
		return errs.New(errs.Unsupported, "this provider cannot publish conditionally, so edits are refused to avoid lost updates")
	}
	return nil
}
