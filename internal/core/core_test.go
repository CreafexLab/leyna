package core

import (
	"context"
	"testing"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
	"github.com/creafexlab/leyna/internal/term"
)

func testWS(t *testing.T) (*Workspace, *fake.Store) {
	op := &config.Operator{Schema: 1, Projects: map[string]config.TrustedProject{
		"app": {Provider: "fake", ProjectID: "ns", Environments: map[string]config.TrustedEnv{
			"dev":  {Secret: "app-dev"},
			"prod": {Secret: "app-prod", Production: true},
		}, Required: []string{"DATABASE_URL"}},
	}}
	s := fake.NewMemory()
	for _, sec := range []string{"app-dev", "app-prod"} {
		s.Create(provider.Ref{Provider: "fake", ProjectID: "ns", Secret: sec})
	}
	ws := NewWorkspace(op, nil)
	ws.Open = func(context.Context, *config.Operator, config.TrustedProject) (provider.Manager, error) {
		return s, nil
	}
	return ws, s
}

func TestProdGate(t *testing.T) {
	ws, _ := testWS(t)
	dev, _ := ws.Resolve("app", "")
	prod, _ := ws.Resolve("app", "prod")
	if dev.Env != "dev" || dev.Production || !prod.Production {
		t.Fatal("classification wrong")
	}
	if err := AuthorizeProd(dev, ActRun, nil, ""); err != nil {
		t.Fatal("dev must not be gated")
	}
	if err := AuthorizeProd(prod, ActRun, &term.Scripted{Tty: false}, ""); !errs.Is(err, errs.ProdLocked) {
		t.Fatalf("unattended prod must fail closed: %v", err)
	}
	if err := AuthorizeProd(prod, ActRun, &term.Scripted{Tty: true, Answers: []string{"yes"}}, ""); err == nil {
		t.Fatal("a plain yes must not unlock production")
	}
	if err := AuthorizeProd(prod, ActRun, &term.Scripted{Tty: true, Answers: []string{"app/prod"}}, ""); err != nil {
		t.Fatalf("typed confirmation rejected: %v", err)
	}
}

func TestConcurrentEditorsCannotOverwrite(t *testing.T) {
	ws, _ := testWS(t)
	ctx := context.Background()
	tgt, _ := ws.Resolve("app", "dev")
	m, base, _ := ws.ReadSnapshot(ctx, tgt)
	p0, _ := NewPlan(tgt, m, base, bundle.MustFromMap(map[string]string{"DATABASE_URL": "v0", "SHARED": "0"}))
	if _, err := ws.Publish(ctx, p0); err != nil {
		t.Fatal(err)
	}
	// Two editors start from the same revision.
	_, s1, _ := ws.ReadSnapshot(ctx, tgt)
	_, s2, _ := ws.ReadSnapshot(ctx, tgt)
	b1, _ := s1.Bundle.Apply(map[string]string{"SHARED": "editor-1"}, nil)
	b2, _ := s2.Bundle.Apply(map[string]string{"SHARED": "editor-2", "OTHER": "x"}, nil)
	p1, _ := NewPlan(tgt, m, s1, b1)
	p2, _ := NewPlan(tgt, m, s2, b2)
	if _, err := ws.Publish(ctx, p1); err != nil {
		t.Fatal(err)
	}
	_, err := ws.Publish(ctx, p2)
	if !errs.Is(err, errs.Conflict) {
		t.Fatalf("second editor not stopped: %v", err)
	}
	e := errs.Sanitize(err)
	if len(e.Names) != 1 || e.Names[0] != "SHARED" {
		t.Fatalf("conflict must name what the winner changed: %v", e.Names)
	}
	cur, _ := ws.ReadPublished(ctx, tgt)
	if v, _ := cur.Bundle.Get("SHARED"); v != "editor-1" {
		t.Fatal("winner overwritten")
	}
}

func TestPublishValidationAndNoop(t *testing.T) {
	ws, s := testWS(t)
	ctx := context.Background()
	tgt, _ := ws.Resolve("app", "dev")
	m, base, _ := ws.ReadSnapshot(ctx, tgt)
	if _, err := NewPlan(tgt, m, base, bundle.MustFromMap(map[string]string{"LD_PRELOAD": "x"})); !errs.Is(err, errs.Validation) {
		t.Fatalf("reserved name accepted: %v", err)
	}
	if _, err := NewPlan(tgt, m, base, bundle.MustFromMap(map[string]string{"DATABASE_URL": ""})); !errs.Is(err, errs.Validation) {
		t.Fatalf("empty required accepted: %v", err)
	}
	p, err := NewPlan(tgt, m, base, bundle.MustFromMap(map[string]string{"OTHER": "x"}))
	if err != nil || len(p.Report.Missing) != 1 {
		t.Fatalf("missing required must warn, not block: %v %+v", err, p.Report)
	}
	h, _ := ws.Publish(ctx, p)
	_, snap, _ := ws.ReadSnapshot(ctx, tgt)
	p2, _ := NewPlan(tgt, m, snap, snap.Bundle)
	before := s.ReadCalls.Load()
	h2, err := ws.Publish(ctx, p2)
	if err != nil || h2.Version != h.Version || !p2.NoOp() {
		t.Fatal("no-op must not publish")
	}
	_ = before
}

func TestRestoreIsANewPublication(t *testing.T) {
	ws, _ := testWS(t)
	ctx := context.Background()
	tgt, _ := ws.Resolve("app", "dev")
	m, base, _ := ws.ReadSnapshot(ctx, tgt)
	p1, _ := NewPlan(tgt, m, base, bundle.MustFromMap(map[string]string{"DATABASE_URL": "old"}))
	h1, _ := ws.Publish(ctx, p1)
	_, s1, _ := ws.ReadSnapshot(ctx, tgt)
	p2, _ := NewPlan(tgt, m, s1, bundle.MustFromMap(map[string]string{"DATABASE_URL": "new"}))
	ws.Publish(ctx, p2)
	rp, err := ws.PlanRestore(ctx, tgt, h1.Version)
	if err != nil {
		t.Fatal(err)
	}
	h3, err := ws.Publish(ctx, rp)
	if err != nil || h3.Version == h1.Version {
		t.Fatalf("restore must create a new revision: %v %s", err, h3.Version)
	}
	cur, _ := ws.ReadPublished(ctx, tgt)
	if v, _ := cur.Bundle.Get("DATABASE_URL"); v != "old" {
		t.Fatal("restore content wrong")
	}
}

func TestCompareReportsDeniedSideAsUnavailable(t *testing.T) {
	ws, s := testWS(t)
	ctx := context.Background()
	dev, _ := ws.Resolve("app", "dev")
	prod, _ := ws.Resolve("app", "prod")
	m, base, _ := ws.ReadSnapshot(ctx, dev)
	p, _ := NewPlan(dev, m, base, bundle.MustFromMap(map[string]string{"DATABASE_URL": "x"}))
	ws.Publish(ctx, p)
	s.Hooks.Fail = func(op string, ref provider.Ref) error {
		if ref.Secret == "app-prod" {
			return errs.New(errs.PermissionDenied, "denied")
		}
		return nil
	}
	res := ws.Compare(ctx, dev, prod, nil, nil)
	if res.RightError == nil || res.RightError.Category != errs.PermissionDenied {
		t.Fatalf("denied side not reported: %+v", res)
	}
	if len(res.Entries) != 1 || res.Entries[0].State != bundle.Inaccessible {
		t.Fatalf("entries %+v", res.Entries)
	}
}

func TestConfirmTrustWithClassEnforcesProdInvariants(t *testing.T) {
	t.Setenv("LEYNA_CONFIG_HOME", t.TempDir())
	op, err := config.LoadOperator()
	if err != nil {
		t.Fatal(err)
	}
	repo, err := config.ParseRepo([]byte(`
schema: 1
project: web
provider: gcp
environments:
  local:
    projectId: acme-secrets-dev
    secret: web-local
  staging:
    projectId: acme-secrets-dev
    secret: web-staging
  prod:
    projectId: acme-secrets
    secret: web-prod
required: []
`))
	if err != nil {
		t.Fatal(err)
	}
	repo.Path = "/tmp/leyna.yaml"
	ws := NewWorkspace(op, repo)
	p := &term.Scripted{Tty: true, Answers: []string{"y"}}
	// Even if nonProd attempts to mark prod non-production, prod must stay locked.
	if err := ws.ConfirmTrustWithClass(p, config.Untrusted, nil, map[string]bool{"local": true, "prod": true}); err != nil {
		t.Fatalf("ConfirmTrustWithClass: %v", err)
	}
	localT, _ := ws.Resolve("web", "local")
	stagingT, _ := ws.Resolve("web", "staging")
	prodT, _ := ws.Resolve("web", "prod")
	if localT.Production {
		t.Fatal("local should be non-production")
	}
	if !stagingT.Production {
		t.Fatal("unclassified custom env staging must default to production")
	}
	if !prodT.Production {
		t.Fatal("prod must remain production even if passed in nonProd")
	}

	// Renaming prod to preview pointing at the same resource cannot drop production.
	renamed, err := config.ParseRepo([]byte(`
schema: 1
project: web
provider: gcp
environments:
  local:
    projectId: acme-secrets-dev
    secret: web-local
  preview:
    projectId: acme-secrets
    secret: web-prod
required: []
`))
	if err != nil {
		t.Fatal(err)
	}
	renamed.Path = "/tmp/leyna.yaml"
	ws2 := NewWorkspace(op, renamed)
	p2 := &term.Scripted{Tty: true, Answers: []string{"y"}}
	if err := ws2.ConfirmTrustWithClass(p2, config.Changed, []string{"environments.preview (new)"}, map[string]bool{"preview": true}); err != nil {
		t.Fatalf("ConfirmTrustWithClass renamed: %v", err)
	}
	previewT, _ := ws2.Resolve("web", "preview")
	if !previewT.Production {
		t.Fatal("renamed production resource must remain production")
	}
	localT2, _ := ws2.Resolve("web", "local")
	if localT2.Production {
		t.Fatal("unchanged non-production custom env should stay non-production on re-trust")
	}
}
