// Package gcp implements the provider contract on Google Secret Manager.
//
// Publication protocol:
//
//   - The reserved version alias "current" is the published pointer.
//   - Head reads Secret metadata only: versionAliases.current and the ETag.
//   - Read accesses an exact numeric version and verifies CRC32C.
//   - Publish adds a new immutable version, re-reads that exact version to
//     verify integrity, then patches only the alias map on the parent Secret
//     with the original ETag, preserving other aliases.
//
// "latest" is never used. Raw API responses and SDK errors never leave this
// package: every failure is mapped to a sanitized errs.Error.
package gcp

import (
	"bytes"
	"context"
	"hash/crc32"
	"regexp"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

// Alias is the reserved published-pointer alias.
const Alias = "current"

// MaxPayloadBytes is Secret Manager's per-version payload limit.
const MaxPayloadBytes = 64 * 1024

var versionRE = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

var crcTable = crc32.MakeTable(crc32.Castagnoli)

func crc32c(b []byte) int64 { return int64(crc32.Checksum(b, crcTable)) }

type secretMeta struct {
	Etag    string
	Aliases map[string]string
}

type versionMeta struct {
	ID      string
	Created time.Time
	State   string // ENABLED, DISABLED, DESTROYED
}

// transport is the narrow set of Secret Manager operations Leyna uses. It
// has a REST implementation and a gcloud-CLI implementation.
type transport interface {
	getSecret(ctx context.Context, project, secret string) (secretMeta, error)
	access(ctx context.Context, project, secret, version string) (data []byte, crc *int64, err error)
	addVersion(ctx context.Context, project, secret string, data []byte, crc int64) (versionMeta, error)
	patchAliases(ctx context.Context, project, secret string, aliases map[string]string, etag string) (secretMeta, error)
	listVersions(ctx context.Context, project, secret, pageToken string, pageSize int) ([]versionMeta, string, error)
	getVersion(ctx context.Context, project, secret, version string) (versionMeta, error)
}

// Adapter is the Secret Manager provider.
type Adapter struct {
	t transport
	// supportsPaging is false for the gcloud transport.
	supportsPaging bool
}

func (a *Adapter) check(ref provider.Ref) error {
	if ref.Provider != "gcp" {
		return errs.New(errs.Config, "gcp adapter received a non-gcp reference")
	}
	return nil
}

// Capabilities implements provider.Reader.
func (a *Adapter) Capabilities() provider.Capabilities {
	return provider.Capabilities{ConditionalPublish: true, History: true, MetadataChecks: true, Integrity: true, Adopt: true, MaxPayloadBytes: MaxPayloadBytes}
}

// Head implements provider.Reader.
func (a *Adapter) Head(ctx context.Context, ref provider.Ref) (provider.Head, error) {
	if err := a.check(ref); err != nil {
		return provider.Head{}, err
	}
	m, err := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
	if err != nil {
		return provider.Head{}, err
	}
	v := m.Aliases[Alias]
	if v != "" && !versionRE.MatchString(v) {
		return provider.Head{}, errs.New(errs.Validation, "the published alias points at an unexpected version ID")
	}
	return provider.Head{Version: v, Token: m.Etag}, nil
}

// Read implements provider.Reader.
func (a *Adapter) Read(ctx context.Context, ref provider.Ref, version string) (bundle.Bundle, error) {
	if err := a.check(ref); err != nil {
		return bundle.Bundle{}, err
	}
	if !versionRE.MatchString(version) {
		return bundle.Bundle{}, errs.New(errs.Usage, "Secret Manager version IDs are positive integers")
	}
	data, crc, err := a.t.access(ctx, ref.ProjectID, ref.Secret, version)
	if err != nil {
		return bundle.Bundle{}, err
	}
	if crc != nil && *crc != crc32c(data) {
		return bundle.Bundle{}, errs.New(errs.Validation, "payload checksum mismatch on read")
	}
	return bundle.ParseJSON(data, MaxPayloadBytes)
}

// Publish implements provider.Manager.
func (a *Adapter) Publish(ctx context.Context, ref provider.Ref, base provider.Head, next bundle.Bundle) (provider.Head, error) {
	if err := a.check(ref); err != nil {
		return provider.Head{}, err
	}
	data := next.Marshal()
	if len(data) > MaxPayloadBytes {
		return provider.Head{}, errs.Newf(errs.Limit, "encoded bundle is %d bytes, above Secret Manager's %d byte limit", len(data), MaxPayloadBytes)
	}
	meta, err := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
	if err != nil {
		return provider.Head{}, err
	}
	// The published pointer is what must not have moved. The final alias
	// PATCH is conditional on the freshest ETag, so the pointer update is
	// still an atomic compare-and-swap.
	if meta.Aliases[Alias] != base.Version {
		return provider.Head{}, errs.New(errs.Conflict, "the published revision changed since this edit began")
	}
	sum := crc32c(data)
	started := time.Now()
	v, err := a.t.addVersion(ctx, ref.ProjectID, ref.Secret, data, sum)
	if errs.Is(err, errs.Ambiguous) {
		v, err = a.reconcileAdd(ctx, ref, data, started)
	}
	if err != nil {
		return provider.Head{}, err
	}
	if !versionRE.MatchString(v.ID) {
		return provider.Head{}, errs.New(errs.Validation, "Secret Manager returned an unexpected version ID; the candidate was not published")
	}
	// Verify the exact candidate (strongly consistent by version number).
	got, crc, err := a.t.access(ctx, ref.ProjectID, ref.Secret, v.ID)
	if err != nil {
		return provider.Head{}, errs.Newf(errs.CategoryOf(err), "candidate version %s was stored but could not be verified; it was not published", v.ID)
	}
	if !bytes.Equal(got, data) || (crc != nil && *crc != sum) {
		return provider.Head{}, errs.Newf(errs.Validation, "candidate version %s failed integrity verification; it was not published", v.ID)
	}
	return a.moveAlias(ctx, ref, meta, v.ID)
}

// reconcileAdd looks for a candidate created by an attempt whose outcome is
// unknown. It never repeats version creation.
func (a *Adapter) reconcileAdd(ctx context.Context, ref provider.Ref, data []byte, started time.Time) (versionMeta, error) {
	ambiguous := errs.New(errs.Ambiguous, "the provider did not confirm whether the candidate version was stored; nothing was published").
		WithHint("run the command again: Leyna re-reads the published revision first, and an earlier attempt can at most leave an unpublished candidate")
	vs, _, err := a.t.listVersions(ctx, ref.ProjectID, ref.Secret, "", 5)
	if err != nil {
		return versionMeta{}, ambiguous
	}
	for _, v := range vs {
		if v.Created.Before(started.Add(-2*time.Minute)) || v.State != "ENABLED" {
			continue
		}
		got, _, err := a.t.access(ctx, ref.ProjectID, ref.Secret, v.ID)
		if err == nil && bytes.Equal(got, data) {
			return v, nil
		}
	}
	return versionMeta{}, ambiguous
}

func (a *Adapter) moveAlias(ctx context.Context, ref provider.Ref, meta secretMeta, id string) (provider.Head, error) {
	return a.moveAliasOnce(ctx, ref, meta, id, false)
}

func (a *Adapter) moveAliasOnce(ctx context.Context, ref provider.Ref, meta secretMeta, id string, retried bool) (provider.Head, error) {
	aliases := make(map[string]string, len(meta.Aliases)+1)
	for k, v := range meta.Aliases {
		aliases[k] = v
	}
	aliases[Alias] = id
	out, err := a.t.patchAliases(ctx, ref.ProjectID, ref.Secret, aliases, meta.Etag)
	switch {
	case err == nil:
		if out.Aliases[Alias] != id {
			return provider.Head{}, errs.New(errs.Ambiguous, "alias update returned an unexpected pointer").
				WithHint("check leyna history before retrying")
		}
		return provider.Head{Version: id, Token: out.Etag}, nil
	case errs.Is(err, errs.Conflict):
		// The ETag moved. If the published pointer itself is unchanged (for
		// example only metadata or another alias changed), retry once with the
		// fresh ETag; otherwise another publication won.
		now, rerr := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
		if rerr == nil && !retried && now.Aliases[Alias] == meta.Aliases[Alias] && now.Etag != meta.Etag {
			return a.moveAliasOnce(ctx, ref, now, id, true)
		}
		return provider.Head{}, errs.Newf(errs.Conflict, "another publication won; candidate version %s stays unpublished", id)
	case errs.Is(err, errs.Ambiguous):
		// Reconcile by reading the pointer.
		now, rerr := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
		if rerr != nil {
			return provider.Head{}, errs.Newf(errs.Ambiguous, "the alias update for candidate version %s may or may not have applied", id).
				WithHint("run leyna history to see which version is current before retrying")
		}
		if now.Aliases[Alias] == id {
			return provider.Head{Version: id, Token: now.Etag}, nil
		}
		if now.Etag == meta.Etag {
			return provider.Head{}, errs.Newf(errs.Unavailable, "the alias update did not apply; candidate version %s stays unpublished", id).
				WithHint("retry; the published revision is unchanged")
		}
		return provider.Head{}, errs.Newf(errs.Conflict, "another publication won; candidate version %s stays unpublished", id)
	default:
		return provider.Head{}, err
	}
}

// Adopt implements provider.Adopter: publish an existing enabled version.
func (a *Adapter) Adopt(ctx context.Context, ref provider.Ref, base provider.Head, version string) (provider.Head, error) {
	if err := a.check(ref); err != nil {
		return provider.Head{}, err
	}
	if !versionRE.MatchString(version) {
		return provider.Head{}, errs.New(errs.Usage, "Secret Manager version IDs are positive integers")
	}
	vm, err := a.t.getVersion(ctx, ref.ProjectID, ref.Secret, version)
	if err != nil {
		return provider.Head{}, err
	}
	if vm.State != "ENABLED" {
		return provider.Head{}, errs.Newf(errs.Validation, "version %s is not enabled", version)
	}
	meta, err := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
	if err != nil {
		return provider.Head{}, err
	}
	if meta.Aliases[Alias] != base.Version {
		return provider.Head{}, errs.New(errs.Conflict, "the published revision changed since this operation began")
	}
	return a.moveAlias(ctx, ref, meta, version)
}

// History implements provider.Manager.
func (a *Adapter) History(ctx context.Context, ref provider.Ref, cursor string) (provider.Page, error) {
	if err := a.check(ref); err != nil {
		return provider.Page{}, err
	}
	if cursor != "" && !a.supportsPaging {
		return provider.Page{}, errs.New(errs.Unsupported, "history paging is not available with the gcloud transport")
	}
	meta, err := a.t.getSecret(ctx, ref.ProjectID, ref.Secret)
	if err != nil {
		return provider.Page{}, err
	}
	vs, next, err := a.t.listVersions(ctx, ref.ProjectID, ref.Secret, cursor, 25)
	if err != nil {
		return provider.Page{}, err
	}
	p := provider.Page{Next: next}
	for _, v := range vs {
		st := provider.Unknown
		switch v.State {
		case "ENABLED":
			st = provider.Enabled
		case "DISABLED":
			st = provider.Disabled
		case "DESTROYED":
			st = provider.Destroyed
		}
		p.Revisions = append(p.Revisions, provider.Revision{Version: v.ID, Created: v.Created, State: st, Current: meta.Aliases[Alias] == v.ID})
	}
	return p, nil
}
