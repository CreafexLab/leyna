//go:build live

// Live contract test against real Google Secret Manager. NOT run by default.
//
//	LEYNA_LIVE_GCP_PROJECT=my-disposable-project go test -tags live -run TestLive -v ./internal/provider/gcp/
//
// It uses Application Default Credentials, creates uniquely named secrets
// labelled leyna-live-test=true in that project and deletes them at the end.
// Use a disposable project: never one that holds real secrets.
//
// Real calls: every Secret Manager request, including the conflicting
// publication of the race case, ETag behavior, version listing after an add,
// disabled versions and missing secrets. Client-side fault injection: lost
// responses ("timeout" drops the request; "timeout-after" performs the real
// request and drops its response) and the unauthenticated/denied cases, which
// are injected because a single identity cannot produce them on demand. Check
// real IAM denial separately with a principal that lacks the roles (see
// scripts/live-gcp-test.sh).
package gcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/contract"
)

type faultTransport struct {
	transport
	raw  *Adapter
	mu   sync.Mutex
	fail map[string]string
	race map[string]bundle.Bundle
}

func (f *faultTransport) take(op string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	k := f.fail[op]
	delete(f.fail, op)
	return k
}

func injected(kind string, mutating bool) error {
	switch kind {
	case "unauthenticated":
		return errs.New(errs.Unauthenticated, "Google rejected the credentials")
	case "denied":
		return errs.New(errs.PermissionDenied, "Google Cloud IAM denied the request")
	}
	if mutating {
		return errs.New(errs.Ambiguous, "the connection failed during a write; its outcome is unknown")
	}
	return errs.New(errs.Unavailable, "Secret Manager is temporarily unavailable")
}

func (f *faultTransport) getSecret(ctx context.Context, p, s string) (secretMeta, error) {
	if k := f.take("head"); k != "" {
		return secretMeta{}, injected(k, false)
	}
	return f.transport.getSecret(ctx, p, s)
}

func (f *faultTransport) access(ctx context.Context, p, s, v string) ([]byte, *int64, error) {
	if k := f.take("read"); k != "" {
		return nil, nil, injected(k, false)
	}
	return f.transport.access(ctx, p, s, v)
}

func (f *faultTransport) addVersion(ctx context.Context, p, s string, data []byte, crc int64) (versionMeta, error) {
	switch k := f.take("add"); k {
	case "":
	case "timeout-after":
		_, _ = f.transport.addVersion(ctx, p, s, data, crc)
		return versionMeta{}, injected("timeout", true)
	default:
		return versionMeta{}, injected(k, true)
	}
	return f.transport.addVersion(ctx, p, s, data, crc)
}

func (f *faultTransport) patchAliases(ctx context.Context, p, s string, aliases map[string]string, etag string) (secretMeta, error) {
	f.mu.Lock()
	winner, racing := f.race[p+"/"+s]
	delete(f.race, p+"/"+s)
	f.mu.Unlock()
	if racing {
		// A second, independent writer publishes for real in between.
		ref := provider.Ref{Provider: "gcp", ProjectID: p, Secret: s}
		h, err := f.raw.Head(ctx, ref)
		if err == nil {
			_, err = f.raw.Publish(ctx, ref, h, winner)
		}
		if err != nil {
			return secretMeta{}, err
		}
	}
	switch k := f.take("alias"); k {
	case "":
	case "timeout-after":
		_, _ = f.transport.patchAliases(ctx, p, s, aliases, etag)
		return secretMeta{}, injected("timeout", true)
	default:
		return secretMeta{}, injected(k, true)
	}
	return f.transport.patchAliases(ctx, p, s, aliases, etag)
}

type liveHarness struct {
	project string
	rest    *restTransport
	ft      *faultTransport
	a       *Adapter
	prefix  string
	n       int
}

func (h *liveHarness) Manager() provider.Manager { return h.a }

func (h *liveHarness) NewSecret(t *testing.T) provider.Ref {
	h.n++
	id := h.prefix + "-" + hex.EncodeToString([]byte{byte(h.n)})
	body := map[string]any{
		"replication": map[string]any{"automatic": map[string]any{}},
		"labels":      map[string]string{"leyna-live-test": "true"},
	}
	q := map[string][]string{"secretId": {id}}
	if err := h.rest.do(context.Background(), "create", http.MethodPost, "/projects/"+h.project+"/secrets", q, body, nil); err != nil {
		t.Fatalf("create secret: %v", errs.Sanitize(err))
	}
	t.Cleanup(func() {
		_ = h.rest.do(context.Background(), "delete", http.MethodDelete, secretPath(h.project, id), nil, nil, nil)
	})
	return provider.Ref{Provider: "gcp", ProjectID: h.project, Secret: id}
}

func (h *liveHarness) MissingRef() provider.Ref {
	return provider.Ref{Provider: "gcp", ProjectID: h.project, Secret: h.prefix + "-missing"}
}

func (h *liveHarness) AddUnpublished(t *testing.T, ref provider.Ref, data []byte) string {
	v, err := h.rest.addVersion(context.Background(), ref.ProjectID, ref.Secret, data, int64(crc32c(data)))
	if err != nil {
		t.Fatalf("add: %v", errs.Sanitize(err))
	}
	return v.ID
}

func (h *liveHarness) Disable(t *testing.T, ref provider.Ref, v string) {
	if err := h.rest.do(context.Background(), "disable", http.MethodPost, secretPath(ref.ProjectID, ref.Secret)+"/versions/"+v+":disable", nil, map[string]any{}, nil); err != nil {
		t.Fatalf("disable: %v", errs.Sanitize(err))
	}
}

func (h *liveHarness) RemoveAlias(t *testing.T, ref provider.Ref) {
	ctx := context.Background()
	s, err := h.rest.getSecret(ctx, ref.ProjectID, ref.Secret)
	if err != nil {
		t.Fatal(errs.Sanitize(err))
	}
	al := map[string]string{}
	for k, v := range s.Aliases {
		if k != "current" {
			al[k] = v
		}
	}
	if _, err := h.rest.patchAliases(ctx, ref.ProjectID, ref.Secret, al, s.Etag); err != nil {
		t.Fatal(errs.Sanitize(err))
	}
}

func (h *liveHarness) RaceNextPublish(t *testing.T, ref provider.Ref, w bundle.Bundle) {
	h.ft.mu.Lock()
	h.ft.race[ref.ProjectID+"/"+ref.Secret] = w
	h.ft.mu.Unlock()
}

func (h *liveHarness) FailNext(op, kind string) {
	h.ft.mu.Lock()
	h.ft.fail[op] = kind
	h.ft.mu.Unlock()
}

func (h *liveHarness) BogusVersion() string { return "999999" }

func newLiveHarness(t *testing.T) *liveHarness {
	project := os.Getenv("LEYNA_LIVE_GCP_PROJECT")
	if project == "" {
		t.Skip("set LEYNA_LIVE_GCP_PROJECT to a disposable Google Cloud project")
	}
	ctx := context.Background()
	creds, err := google.FindDefaultCredentials(ctx, cloudScope)
	if err != nil {
		t.Fatalf("no Application Default Credentials: %v", errs.Sanitize(err))
	}
	client := oauth2.NewClient(ctx, creds.TokenSource)
	client.Timeout = 30 * time.Second
	rest := &restTransport{endpoint: defaultEndpoint, client: client, quotaProject: os.Getenv("LEYNA_LIVE_QUOTA_PROJECT")}
	raw := &Adapter{t: rest, supportsPaging: true}
	ft := &faultTransport{transport: rest, raw: raw, fail: map[string]string{}, race: map[string]bundle.Bundle{}}
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return &liveHarness{project: project, rest: rest, ft: ft, a: &Adapter{t: ft, supportsPaging: true},
		prefix: "leyna-live-" + time.Now().UTC().Format("20060102t150405") + "-" + hex.EncodeToString(b)}
}

func TestLiveContract(t *testing.T) { contract.Run(t, newLiveHarness(t)) }

// TestLiveReconcileAfterLostAddResponse performs a real add whose response is
// dropped, then checks that Publish reconciles to exactly that version.
func TestLiveReconcileAfterLostAddResponse(t *testing.T) {
	h := newLiveHarness(t)
	ref := h.NewSecret(t)
	ctx := context.Background()
	base, _ := h.a.Head(ctx, ref)
	h.FailNext("add", "timeout-after")
	b := bundle.MustFromMap(map[string]string{"A": "1"})
	head, err := h.a.Publish(ctx, ref, base, b)
	if err != nil {
		if !errs.Is(err, errs.Ambiguous) {
			t.Fatalf("want reconciled publish or ambiguous_write, got %v", err)
		}
		if now, _ := h.a.Head(ctx, ref); now.Published() {
			t.Fatal("reported ambiguous but published")
		}
		return
	}
	page, err := h.a.History(ctx, ref, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Revisions) != 1 || page.Revisions[0].Version != head.Version {
		t.Fatalf("expected exactly one version (the reconciled one), got %+v", page.Revisions)
	}
}
