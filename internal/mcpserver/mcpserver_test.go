package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
)

const canary = "LEYNA_CANARY_mcp_e8a2"

func setup(t *testing.T) (*mcp.ClientSession, *fake.Store) {
	op := &config.Operator{Schema: 1, Projects: map[string]config.TrustedProject{
		"app": {Provider: "fake", ProjectID: "ns", Required: []string{"DATABASE_URL", "MISSING_ONE"}, Environments: map[string]config.TrustedEnv{
			"dev": {Secret: "app-dev"}, "prod": {Secret: "app-prod", Production: true},
		}},
		"other": {Provider: "fake", ProjectID: "ns", Environments: map[string]config.TrustedEnv{"dev": {Secret: "other-dev"}}},
	}}
	op.MCP.Allow = []config.MCPAllow{{Project: "app", Environments: []string{"dev", "prod"}}}
	s := fake.NewMemory()
	for _, sec := range []string{"app-dev", "app-prod", "other-dev"} {
		ref := provider.Ref{Provider: "fake", ProjectID: "ns", Secret: sec}
		s.Create(ref)
		h, _ := s.Head(context.Background(), ref)
		s.Publish(context.Background(), ref, h, bundle.MustFromMap(map[string]string{"DATABASE_URL": canary + sec, "EMPTY": ""}))
	}
	ws := core.NewWorkspace(op, nil)
	ws.Open = func(context.Context, *config.Operator, config.TrustedProject) (provider.Manager, error) {
		return s, nil
	}
	srv := New(ws).MCP()
	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	cs, err := c.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs, s
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) (*mcp.CallToolResult, string) {
	r, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		// protocol-level errors (e.g. schema validation) are acceptable failures
		return nil, err.Error()
	}
	raw, _ := json.Marshal(r)
	return r, string(raw)
}

func TestToolsAndSchemas(t *testing.T) {
	cs, _ := setup(t)
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range res.Tools {
		names[tl.Name] = true
		if tl.InputSchema == nil {
			t.Errorf("%s has no input schema", tl.Name)
		}
	}
	for _, n := range []string{"list_projects", "list_secret_names", "check_required", "compare_environments"} {
		if !names[n] {
			t.Errorf("missing tool %s", n)
		}
	}
	if len(res.Tools) != 4 {
		t.Errorf("unexpected tools: %v", names)
	}
}

func TestNamesOnlyAndAllowlist(t *testing.T) {
	cs, s := setup(t)
	r, raw := call(t, cs, "list_secret_names", map[string]any{"project": "app", "environment": "dev"})
	if r == nil || r.IsError || !strings.Contains(raw, "DATABASE_URL") || strings.Contains(raw, canary) {
		t.Fatalf("list_secret_names: %s", raw)
	}
	r, raw = call(t, cs, "check_required", map[string]any{"project": "app", "environment": "dev"})
	if r == nil || !strings.Contains(raw, "MISSING_ONE") || strings.Contains(raw, canary) {
		t.Fatalf("check_required: %s", raw)
	}
	reads := s.ReadCalls.Load()
	r, raw = call(t, cs, "list_secret_names", map[string]any{"project": "app", "environment": "prod"})
	if r == nil || !r.IsError || strings.Contains(raw, canary) {
		t.Fatalf("prod not denied: %s", raw)
	}
	r, raw = call(t, cs, "list_secret_names", map[string]any{"project": "other", "environment": "dev"})
	if r == nil || !r.IsError {
		t.Fatalf("non-allowlisted project allowed: %s", raw)
	}
	if s.ReadCalls.Load() != reads {
		t.Fatal("provider contacted before the allowlist check")
	}
	r, raw = call(t, cs, "compare_environments", map[string]any{"project": "app", "left": "dev", "right": "prod"})
	if r == nil || r.IsError || !strings.Contains(raw, "inaccessible") || strings.Contains(raw, canary) {
		t.Fatalf("compare: %s", raw)
	}
	_, raw = call(t, cs, "list_projects", map[string]any{})
	if strings.Contains(raw, "prod") || strings.Contains(raw, "other") {
		t.Fatalf("list_projects exposes denied targets: %s", raw)
	}
}

func TestMalformedInputAndProviderFailuresDoNotLeak(t *testing.T) {
	cs, s := setup(t)
	for _, args := range []any{
		map[string]any{"project": "../etc", "environment": "dev"},
		map[string]any{"project": "app", "environment": canary},
		map[string]any{"project": 5},
		map[string]any{"path": "/etc/passwd"},
	} {
		r, raw := call(t, cs, "list_secret_names", args)
		if (r != nil && !r.IsError) || strings.Contains(raw, canary+"app") {
			t.Fatalf("malformed input accepted or leaked: %s", raw)
		}
	}
	s.Hooks.Fail = func(op string, _ provider.Ref) error {
		if op == "read" {
			return errs.New(errs.Unavailable, "provider detail "+canary)
		}
		return nil
	}
	r, raw := call(t, cs, "list_secret_names", map[string]any{"project": "app", "environment": "dev"})
	if r == nil || !r.IsError || strings.Contains(raw, canary) {
		t.Fatalf("provider failure not reported or leaked: %s", raw)
	}
}
