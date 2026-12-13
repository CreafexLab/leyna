// Package contract is the provider contract test suite. Every adapter must
// pass it; adapters that lack a semantic must report it in Capabilities.
package contract

import (
	"context"
	"testing"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

// Harness adapts a provider implementation to the suite.
type Harness interface {
	Manager() provider.Manager
	// NewSecret provisions an empty secret and returns its reference.
	NewSecret(t *testing.T) provider.Ref
	// MissingRef returns a reference to a secret that does not exist.
	MissingRef() provider.Ref
	// AddUnpublished stores a version without publishing it.
	AddUnpublished(t *testing.T, ref provider.Ref, data []byte) string
	// Disable disables a version.
	Disable(t *testing.T, ref provider.Ref, version string)
	// RemoveAlias deletes the published pointer.
	RemoveAlias(t *testing.T, ref provider.Ref)
	// RaceNextPublish makes another writer publish winner between candidate
	// creation and the alias update of the next Publish call.
	RaceNextPublish(t *testing.T, ref provider.Ref, winner bundle.Bundle)
	// FailNext injects a one-shot failure for op: "head", "read", "add",
	// "alias". kind is "timeout" or "unauthenticated" or "denied".
	FailNext(op, kind string)
	// BogusVersion returns a syntactically plausible but nonexistent ID.
	BogusVersion() string
}

// Special is a bundle exercising every value the format must preserve.
var Special = bundle.MustFromMap(map[string]string{
	"UNICODE":      "héllo wörld — 日本語 🚀",
	"EMPTY":        "",
	"SPACES":       "  leading and trailing  ",
	"QUOTES":       `it's "quoted" \ backslash`,
	"DOLLAR":       "$HOME ${PATH} $(whoami) `id`",
	"EQUALS":       "a=b=c==",
	"MULTILINE":    "-----BEGIN KEY-----\nline2\r\nline3\n-----END KEY-----\n",
	"HTML":         "<script>&amp;</script>",
	"DATABASE_URL": "postgres://u:p%40ss@db:5432/app?sslmode=require",
})

// Run executes the suite.
func Run(t *testing.T, h Harness) {
	ctx := context.Background()
	m := h.Manager()

	t.Run("unpublished secret fails closed", func(t *testing.T) {
		ref := h.NewSecret(t)
		head, err := m.Head(ctx, ref)
		if err != nil {
			t.Fatalf("head: %v", err)
		}
		if head.Published() {
			t.Fatalf("empty secret reports a published version")
		}
		if _, _, err := provider.ReadCurrent(ctx, m, ref); !errs.Is(err, errs.NotPublished) {
			t.Fatalf("want not_published, got %v", err)
		}
	})

	t.Run("initial publish round-trips special characters", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		head, err := m.Publish(ctx, ref, base, Special)
		if err != nil {
			t.Fatalf("publish: %v", err)
		}
		if !head.Published() || head.Token == base.Token {
			t.Fatalf("unexpected head %+v", head)
		}
		got, _ := m.Head(ctx, ref)
		if got.Version != head.Version {
			t.Fatalf("head mismatch %v vs %v", got, head)
		}
		_, b, err := provider.ReadCurrent(ctx, m, ref)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !b.Equal(Special) {
			t.Fatalf("contents not preserved")
		}
	})

	t.Run("stale base is a conflict and keeps the winner", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		first := bundle.MustFromMap(map[string]string{"A": "1"})
		win, err := m.Publish(ctx, ref, base, first)
		if err != nil {
			t.Fatal(err)
		}
		_, err = m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "2"}))
		if !errs.Is(err, errs.Conflict) {
			t.Fatalf("want conflict, got %v", err)
		}
		now, _ := m.Head(ctx, ref)
		if now.Version != win.Version {
			t.Fatalf("winner overwritten")
		}
	})

	t.Run("race between candidate and alias leaves candidate unpublished", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		winner := bundle.MustFromMap(map[string]string{"WHO": "winner"})
		h.RaceNextPublish(t, ref, winner)
		_, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"WHO": "loser"}))
		if !errs.Is(err, errs.Conflict) {
			t.Fatalf("want conflict, got %v", err)
		}
		_, b, err := provider.ReadCurrent(ctx, m, ref)
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := b.Get("WHO"); v != "winner" {
			t.Fatalf("loser candidate reached readers")
		}
	})

	t.Run("unexpected version IDs are rejected", func(t *testing.T) {
		ref := h.NewSecret(t)
		if _, err := m.Read(ctx, ref, h.BogusVersion()); err == nil {
			t.Fatal("bogus version read succeeded")
		}
		if _, err := m.Read(ctx, ref, "latest"); err == nil {
			t.Fatal("'latest' must never be accepted as a version")
		}
		if _, err := m.Read(ctx, ref, "../current"); err == nil {
			t.Fatal("path-like version accepted")
		}
	})

	t.Run("disabled version is unreadable", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		head, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"}))
		if err != nil {
			t.Fatal(err)
		}
		h.Disable(t, ref, head.Version)
		if _, _, err := provider.ReadCurrent(ctx, m, ref); err == nil {
			t.Fatal("disabled version readable")
		}
	})

	t.Run("missing alias fails closed", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		if _, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"})); err != nil {
			t.Fatal(err)
		}
		h.RemoveAlias(t, ref)
		if _, _, err := provider.ReadCurrent(ctx, m, ref); !errs.Is(err, errs.NotPublished) {
			t.Fatalf("want not_published, got %v", err)
		}
	})

	t.Run("console-added version stays unpublished until adopted", func(t *testing.T) {
		ref := h.NewSecret(t)
		v := h.AddUnpublished(t, ref, []byte(`{"ADOPTED":"yes"}`))
		head, _ := m.Head(ctx, ref)
		if head.Published() {
			t.Fatal("direct version add was published")
		}
		ad, ok := m.(provider.Adopter)
		if !ok || !m.Capabilities().Adopt {
			t.Skip("adapter does not support adoption")
		}
		nh, err := ad.Adopt(ctx, ref, head, v)
		if err != nil {
			t.Fatal(err)
		}
		if nh.Version != v {
			t.Fatalf("adopted %q, want %q", nh.Version, v)
		}
	})

	t.Run("ambiguous write never publishes twice or overwrites", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		h.FailNext("add", "timeout")
		_, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"}))
		if err == nil {
			// Reconciled: the candidate must be the published one.
			_, b, err := provider.ReadCurrent(ctx, m, ref)
			if err != nil || b.Len() != 1 {
				t.Fatalf("reconciled publish inconsistent: %v", err)
			}
			return
		}
		if !errs.Is(err, errs.Ambiguous) && !errs.Is(err, errs.Unavailable) {
			t.Fatalf("want ambiguous_write or unavailable, got %v", err)
		}
		now, _ := m.Head(ctx, ref)
		if now.Published() {
			t.Fatal("ambiguous write published without confirmation")
		}
	})

	t.Run("alias timeout is reconciled", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		h.FailNext("alias", "timeout")
		_, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"}))
		now, _ := m.Head(ctx, ref)
		if err != nil && now.Published() {
			t.Fatalf("error %v reported but a version was published", err)
		}
	})

	t.Run("unauthenticated and denied are categorized", func(t *testing.T) {
		ref := h.NewSecret(t)
		h.FailNext("head", "unauthenticated")
		if _, err := m.Head(ctx, ref); !errs.Is(err, errs.Unauthenticated) {
			t.Fatalf("want unauthenticated, got %v", err)
		}
		h.FailNext("head", "denied")
		if _, err := m.Head(ctx, ref); !errs.Is(err, errs.PermissionDenied) {
			t.Fatalf("want permission_denied, got %v", err)
		}
	})

	t.Run("missing secret is not found", func(t *testing.T) {
		if _, err := m.Head(ctx, h.MissingRef()); !errs.Is(err, errs.NotFound) {
			t.Fatalf("want not_found, got %v", err)
		}
	})

	t.Run("history marks the current version", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		h1, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"}))
		if err != nil {
			t.Fatal(err)
		}
		h2, err := m.Publish(ctx, ref, h1, bundle.MustFromMap(map[string]string{"A": "2"}))
		if err != nil {
			t.Fatal(err)
		}
		p, err := m.History(ctx, ref, "")
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Revisions) < 2 {
			t.Fatalf("history too short: %d", len(p.Revisions))
		}
		cur := 0
		for _, r := range p.Revisions {
			if r.Current {
				cur++
				if r.Version != h2.Version {
					t.Fatalf("wrong current %s", r.Version)
				}
			}
		}
		if cur != 1 {
			t.Fatalf("want exactly one current, got %d", cur)
		}
	})

	t.Run("size limit is enforced before writing", func(t *testing.T) {
		ref := h.NewSecret(t)
		base, _ := m.Head(ctx, ref)
		big := make([]byte, m.Capabilities().MaxPayloadBytes)
		for i := range big {
			big[i] = 'x'
		}
		_, err := m.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"BIG": string(big)}))
		if !errs.Is(err, errs.Limit) {
			t.Fatalf("want limit, got %v", err)
		}
	})
}
