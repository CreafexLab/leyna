// Package mcpserver is Leyna's stdio MCP server for agents.
//
// It exposes four name-level tools: list_projects, list_secret_names,
// check_required and compare_environments. It never returns values, runs
// commands, accepts filesystem paths, writes, elevates or touches backups.
// Every request is checked against the operator-owned allowlist before the
// provider is contacted; production is denied unless the allowlist entry sets
// allowProduction. Protocol output goes to stdout only.
//
// Note: response filtering does not constrain an agent that has independent
// access to the same cloud credentials. Use dev-only identities for agents.
package mcpserver

import (
	"context"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
)

// Version is reported to clients.
var Version = "1.0.0"

// Server answers name-level questions for allowlisted targets.
type Server struct {
	ws *core.Workspace
}

// New creates a server over a workspace built from operator configuration.
func New(ws *core.Workspace) *Server { return &Server{ws: ws} }

// Run serves MCP over stdio until the client disconnects.
func Run(ctx context.Context, op *config.Operator) error {
	s := New(core.NewWorkspace(op, nil))
	return s.MCP().Run(ctx, &mcp.StdioTransport{})
}

// allowed checks the operator allowlist. It runs before any provider call.
func (s *Server) allowed(project, env string) (core.Target, error) {
	if !config.ValidProjectName(project) || !config.ValidEnvName(env) {
		return core.Target{}, errs.New(errs.Usage, "invalid project or environment name")
	}
	for _, a := range s.ws.Op.MCP.Allow {
		if a.Project != project {
			continue
		}
		for _, e := range a.Environments {
			if e != env {
				continue
			}
			t, err := s.ws.Resolve(project, env)
			if err != nil {
				return core.Target{}, errs.New(errs.PermissionDenied, "this project or environment is not available to agents")
			}
			if t.Production && !a.AllowProduction {
				return core.Target{}, errs.New(errs.PermissionDenied, "production environments are denied to agents")
			}
			return t, nil
		}
	}
	return core.Target{}, errs.New(errs.PermissionDenied, "this project or environment is not in the operator's MCP allowlist")
}

// Tool inputs and outputs.
type (
	ListProjectsIn struct{}
	ProjectEntry   struct {
		Project      string   `json:"project"`
		Environments []string `json:"environments"`
	}
	ListProjectsOut struct {
		Projects []ProjectEntry `json:"projects"`
	}
	TargetIn struct {
		Project     string `json:"project" jsonschema:"trusted project name from list_projects"`
		Environment string `json:"environment" jsonschema:"environment name from list_projects (usually dev)"`
	}
	NameEntry struct {
		Name     string `json:"name"`
		Required bool   `json:"required"`
		Empty    bool   `json:"empty"`
		Present  bool   `json:"present"`
	}
	ListNamesOut struct {
		Project     string      `json:"project"`
		Environment string      `json:"environment"`
		Revision    string      `json:"revision"`
		Names       []NameEntry `json:"names"`
	}
	CheckOut struct {
		Project     string   `json:"project"`
		Environment string   `json:"environment"`
		Revision    string   `json:"revision"`
		OK          bool     `json:"ok"`
		Missing     []string `json:"missing"`
		Empty       []string `json:"empty"`
		Reserved    []string `json:"reserved"`
	}
	CompareIn struct {
		Project string `json:"project" jsonschema:"trusted project name"`
		Left    string `json:"left" jsonschema:"first environment name"`
		Right   string `json:"right" jsonschema:"second environment name"`
	}
	CompareEntry struct {
		Name  string `json:"name"`
		State string `json:"state" jsonschema:"same, different, only_left, only_right or inaccessible"`
	}
	CompareOut struct {
		Project       string         `json:"project"`
		Left          string         `json:"left"`
		Right         string         `json:"right"`
		LeftRevision  string         `json:"leftRevision,omitempty"`
		RightRevision string         `json:"rightRevision,omitempty"`
		LeftError     string         `json:"leftError,omitempty"`
		RightError    string         `json:"rightError,omitempty"`
		Entries       []CompareEntry `json:"entries"`
	}
)

// sanitized converts any failure to a fixed, category-only message, so no
// provider- or input-derived text can reach an agent.
func sanitized(err error) error {
	c := errs.Sanitize(err).Category
	msg := map[errs.Category]string{
		errs.PermissionDenied: "access denied",
		errs.Unauthenticated:  "the provider identity is not authenticated",
		errs.NotFound:         "the secret or revision does not exist",
		errs.NotPublished:     "nothing is published for this environment",
		errs.Unavailable:      "the provider is unavailable",
		errs.Usage:            "invalid request",
		errs.Validation:       "the published bundle failed validation",
		errs.Trust:            "this project is not trusted",
		errs.ProdLocked:       "production is denied to agents",
	}[c]
	if msg == "" {
		msg = "request failed"
	}
	return errs.New(c, msg)
}

// ListProjects implements list_projects.
func (s *Server) ListProjects(context.Context, ListProjectsIn) (ListProjectsOut, error) {
	out := ListProjectsOut{Projects: []ProjectEntry{}}
	seen := map[string]int{}
	for _, a := range s.ws.Op.MCP.Allow {
		for _, e := range a.Environments {
			if _, err := s.allowed(a.Project, e); err != nil {
				continue
			}
			i, ok := seen[a.Project]
			if !ok {
				out.Projects = append(out.Projects, ProjectEntry{Project: a.Project, Environments: []string{}})
				i = len(out.Projects) - 1
				seen[a.Project] = i
			}
			out.Projects[i].Environments = append(out.Projects[i].Environments, e)
		}
	}
	return out, nil
}

// ListNames implements list_secret_names.
func (s *Server) ListNames(ctx context.Context, in TargetIn) (ListNamesOut, error) {
	t, err := s.allowed(in.Project, in.Environment)
	if err != nil {
		return ListNamesOut{}, sanitized(err)
	}
	snap, err := s.ws.ReadPublished(ctx, t)
	if err != nil {
		return ListNamesOut{}, sanitized(err)
	}
	out := ListNamesOut{Project: t.Project, Environment: t.Env, Revision: snap.Head.Version, Names: []NameEntry{}}
	for _, n := range core.Names(t, snap.Bundle) {
		out.Names = append(out.Names, NameEntry{Name: n.Name, Required: n.Required, Empty: n.Empty, Present: n.Present})
	}
	return out, nil
}

// Check implements check_required.
func (s *Server) Check(ctx context.Context, in TargetIn) (CheckOut, error) {
	t, err := s.allowed(in.Project, in.Environment)
	if err != nil {
		return CheckOut{}, err
	}
	snap, err := s.ws.ReadPublished(ctx, t)
	if err != nil {
		return CheckOut{}, sanitized(err)
	}
	r := t.Policy.Inspect(snap.Bundle)
	nz := func(x []string) []string {
		if x == nil {
			return []string{}
		}
		return x
	}
	return CheckOut{Project: t.Project, Environment: t.Env, Revision: snap.Head.Version, OK: r.OK(), Missing: nz(r.Missing), Empty: nz(r.Empty), Reserved: nz(r.Reserved)}, nil
}

// Compare implements compare_environments.
func (s *Server) Compare(ctx context.Context, in CompareIn) (CompareOut, error) {
	lt, lerr := s.allowed(in.Project, in.Left)
	rt, rerr := s.allowed(in.Project, in.Right)
	if lerr != nil && rerr != nil {
		return CompareOut{}, lerr
	}
	out := CompareOut{Project: in.Project, Left: in.Left, Right: in.Right, Entries: []CompareEntry{}}
	// A side outside the allowlist is never fetched and is reported as
	// unavailable.
	var lp, rp *errs.Error
	if lerr != nil {
		lp, lt = errs.Sanitize(lerr), core.Target{Env: in.Left}
	}
	if rerr != nil {
		rp, rt = errs.Sanitize(rerr), core.Target{Env: in.Right}
	}
	res := s.ws.Compare(ctx, lt, rt, lp, rp)
	out.LeftRevision, out.RightRevision = res.LeftVersion, res.RightVersion
	if res.LeftError != nil {
		out.LeftError = string(res.LeftError.Category) + ": " + res.LeftError.Message
	}
	if res.RightError != nil {
		out.RightError = string(res.RightError.Category) + ": " + res.RightError.Message
	}
	for _, e := range res.Entries {
		out.Entries = append(out.Entries, CompareEntry{Name: e.Name, State: string(e.State)})
	}
	return out, nil
}

func wrap[In, Out any](f func(context.Context, In) (Out, error)) mcp.ToolHandlerFor[In, Out] {
	return func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := f(ctx, in)
		if err != nil {
			var zero Out
			return nil, zero, sanitized(err)
		}
		return nil, out, nil
	}
}

// MCP builds the MCP server with the four v1 tools.
func (s *Server) MCP() *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "leyna", Version: Version}, &mcp.ServerOptions{
		Instructions: "Leyna exposes secret NAMES and metadata only, for operator-allowlisted projects. It never returns values. Production is denied by default.",
		Logger:       nil,
	})
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	mcp.AddTool(srv, &mcp.Tool{Name: "list_projects", Description: "List allowlisted projects and environments.", Annotations: ro}, wrap(s.ListProjects))
	mcp.AddTool(srv, &mcp.Tool{Name: "list_secret_names", Description: "List variable names (never values) in the published bundle, with required/empty markers and the revision ID.", Annotations: ro}, wrap(s.ListNames))
	mcp.AddTool(srv, &mcp.Tool{Name: "check_required", Description: "Report missing or empty required names and reserved names in the published bundle.", Annotations: ro}, wrap(s.Check))
	mcp.AddTool(srv, &mcp.Tool{Name: "compare_environments", Description: "Compare two environments by name: same, different, only_left, only_right or inaccessible. Values are compared in memory and never returned.", Annotations: ro}, wrap(s.Compare))
	return srv
}
