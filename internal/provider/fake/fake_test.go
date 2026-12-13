package fake_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/contract"
	"github.com/creafexlab/leyna/internal/provider/fake"
)

type harness struct {
	s    *fake.Store
	n    atomic.Int64
	mu   sync.Mutex
	fail map[string]string
	race map[string]bundle.Bundle
}

func newHarness(s *fake.Store) *harness {
	h := &harness{s: s, fail: map[string]string{}, race: map[string]bundle.Bundle{}}
	s.Hooks.Fail = func(op string, ref provider.Ref) error {
		h.mu.Lock()
		kind, ok := h.fail[op]
		delete(h.fail, op)
		h.mu.Unlock()
		if !ok {
			return nil
		}
		switch kind {
		case "timeout":
			return errs.New(errs.Ambiguous, "injected timeout")
		case "unauthenticated":
			return errs.New(errs.Unauthenticated, "injected")
		default:
			return errs.New(errs.PermissionDenied, "injected")
		}
	}
	s.Hooks.BeforeAlias = func(ref provider.Ref) {
		h.mu.Lock()
		w, ok := h.race[ref.Secret]
		delete(h.race, ref.Secret)
		h.mu.Unlock()
		if !ok {
			return
		}
		hd, _ := s.Head(context.Background(), ref)
		id, _ := s.AddUnpublished(ref, w.Marshal())
		if _, err := s.Adopt(context.Background(), ref, hd, id); err != nil {
			panic(err)
		}
	}
	return h
}

func (h *harness) Manager() provider.Manager { return h.s }
func (h *harness) NewSecret(t *testing.T) provider.Ref {
	ref := provider.Ref{Provider: "fake", ProjectID: "contract", Secret: fmt.Sprintf("s%d", h.n.Add(1))}
	if err := h.s.Create(ref); err != nil {
		t.Fatal(err)
	}
	return ref
}
func (h *harness) MissingRef() provider.Ref {
	return provider.Ref{Provider: "fake", ProjectID: "contract", Secret: "missing"}
}
func (h *harness) AddUnpublished(t *testing.T, ref provider.Ref, data []byte) string {
	id, err := h.s.AddUnpublished(ref, data)
	if err != nil {
		t.Fatal(err)
	}
	return id
}
func (h *harness) Disable(t *testing.T, ref provider.Ref, v string) {
	if err := h.s.SetState(ref, v, "disabled"); err != nil {
		t.Fatal(err)
	}
}
func (h *harness) RemoveAlias(t *testing.T, ref provider.Ref) {
	if err := h.s.RemoveAlias(ref); err != nil {
		t.Fatal(err)
	}
}
func (h *harness) RaceNextPublish(t *testing.T, ref provider.Ref, w bundle.Bundle) {
	h.mu.Lock()
	h.race[ref.Secret] = w
	h.mu.Unlock()
}
func (h *harness) FailNext(op, kind string) {
	h.mu.Lock()
	h.fail[op] = kind
	h.mu.Unlock()
}
func (h *harness) BogusVersion() string { return "rev-does-not-exist" }

func TestContractMemory(t *testing.T) { contract.Run(t, newHarness(fake.NewMemory())) }

func TestContractDir(t *testing.T) {
	s, err := fake.NewDir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	contract.Run(t, newHarness(s))
}

func TestUnsupportedConditionalPublishIsRefused(t *testing.T) {
	s := fake.NewMemory()
	c := fake.DefaultCapabilities()
	c.ConditionalPublish = false
	s.SetCapabilities(c)
	ref := provider.Ref{Provider: "fake", ProjectID: "x", Secret: "y"}
	_ = s.Create(ref)
	h, _ := s.Head(context.Background(), ref)
	_, err := s.Publish(context.Background(), ref, h, bundle.Empty())
	if !errs.Is(err, errs.Unsupported) {
		t.Fatalf("want unsupported, got %v", err)
	}
}
