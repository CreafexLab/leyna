// Package core holds the operations shared by the CLI, web UI, MCP server
// and backup commands: trust resolution, production gating, validation,
// name-level diffs and conditional publication. Keeping them here means every
// frontend follows the same validation, permission, diff and publication
// path.
package core

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
	"github.com/creafexlab/leyna/internal/provider/gcp"
)

// DefaultEnv is the fixed default environment.
const DefaultEnv = "dev"

// Target is a fully resolved, trusted environment.
type Target struct {
	Project    string
	Env        string
	Ref        provider.Ref
	Production bool
	Policy     bundle.Policy
}

// Label is "project/env".
func (t Target) Label() string { return t.Project + "/" + t.Env }

// Prompter abstracts interactive confirmation.
type Prompter interface {
	// Interactive reports whether a human terminal is attached.
	Interactive() bool
	// Confirm asks a yes/no question (default no).
	Confirm(question string) (bool, error)
	// ConfirmTyped requires the user to type expected exactly.
	ConfirmTyped(question, expected string) error
	// Notice writes an informational message to the operator (stderr).
	Notice(msg string)
}

// Opener creates provider clients. Tests replace it.
type Opener func(ctx context.Context, op *config.Operator, tp config.TrustedProject) (provider.Manager, error)

// Workspace is the trusted context for one invocation.
type Workspace struct {
	Op   *config.Operator
	Repo *config.Repo // nil when no repository is involved

	Open Opener

	mu      sync.Mutex
	clients map[string]provider.Manager
	// CredInfo records the identity source of the last opened GCP client.
	CredInfo gcp.CredentialInfo
}

// NewWorkspace builds a workspace.
func NewWorkspace(op *config.Operator, repo *config.Repo) *Workspace {
	w := &Workspace{Op: op, Repo: repo, clients: map[string]provider.Manager{}}
	w.Open = w.defaultOpen
	return w
}

func (w *Workspace) defaultOpen(ctx context.Context, op *config.Operator, tp config.TrustedProject) (provider.Manager, error) {
	m, info, err := OpenProvider(ctx, tp.Provider, op.ProfileFor(tp), op.Fake.StoreDir)
	w.CredInfo = info
	return m, err
}

// OpenProvider creates a provider client from trusted settings. It is used by
// the workspace, the daemon and backup jobs.
func OpenProvider(ctx context.Context, name string, prof config.Profile, fakeDir string) (provider.Manager, gcp.CredentialInfo, error) {
	switch name {
	case "gcp":
		a, info, err := gcp.New(ctx, gcp.Options{Credentials: prof.Credentials, GcloudPath: prof.GcloudPath, QuotaProject: prof.QuotaProject})
		if err != nil {
			return nil, info, err
		}
		return a, info, nil
	case "fake":
		if fakeDir == "" {
			return nil, gcp.CredentialInfo{}, errs.New(errs.Config, "the fake provider is disabled").WithHint("set fake.storeDir in the operator configuration (tests and demos only)")
		}
		s, err := fake.NewDir(fakeDir)
		return s, gcp.CredentialInfo{Source: "fake", Type: "fake"}, err
	default:
		return nil, gcp.CredentialInfo{}, errs.Newf(errs.Config, "unsupported provider %q", name)
	}
}

// Client returns a (cached) provider client for a trusted project.
func (w *Workspace) Client(ctx context.Context, project string) (provider.Manager, error) {
	tp, ok := w.Op.Projects[project]
	if !ok {
		return nil, errs.Newf(errs.Trust, "project %s is not trusted", project)
	}
	k := tp.Provider + "|" + tp.Profile
	w.mu.Lock()
	defer w.mu.Unlock()
	if c, ok := w.clients[k]; ok {
		return c, nil
	}
	c, err := w.Open(ctx, w.Op, tp)
	if err != nil {
		return nil, err
	}
	w.clients[k] = c
	return c, nil
}

// EnsureTrusted verifies the repository mapping against trusted operator
// configuration. A new or changed mapping must be confirmed interactively;
// unattended callers fail closed.
func (w *Workspace) EnsureTrusted(p Prompter) error {
	r := w.Repo
	if r == nil {
		return nil
	}
	status, diffs := w.Op.CheckTrust(r)
	if status == config.Trusted {
		return nil
	}
	if p == nil || !p.Interactive() {
		msg := "the mapping in " + r.Path + " is not trusted on this machine"
		if status == config.Changed {
			msg = "the mapping in " + r.Path + " changed since it was trusted (" + strings.Join(diffs, ", ") + ")"
		}
		return errs.New(errs.Trust, msg).
			WithHint("run leyna init in a terminal, or provision the trusted mapping in the operator configuration out of band")
	}
	return w.ConfirmTrust(p, status, diffs)
}

// ConfirmTrust shows the mapping and records it when confirmed.
func (w *Workspace) ConfirmTrust(p Prompter, status config.TrustStatus, diffs []string) error {
	return w.ConfirmTrustWithClass(p, status, diffs, nil)
}

// ConfirmTrustWithClass shows the mapping and records it when confirmed.
// nonProd lists custom environment names the operator explicitly classified as
// non-production; "prod", "production", and any resource already classified as
// production in the operator store always remain production.
func (w *Workspace) ConfirmTrustWithClass(p Prompter, status config.TrustStatus, diffs []string, nonProd map[string]bool) error {
	r := w.Repo
	var b strings.Builder
	if status == config.Changed {
		fmt.Fprintf(&b, "The Leyna mapping for project %q CHANGED (%s).\n", r.Project, strings.Join(diffs, ", "))
	} else {
		fmt.Fprintf(&b, "New Leyna mapping for project %q from %s:\n", r.Project, r.Path)
	}
	fmt.Fprintf(&b, "  provider:   %s\n", r.Provider)
	prod := map[string]bool{}
	for _, env := range r.EnvNames() {
		e := r.Environments[env]
		key := config.ResourceKey(r.Provider, r.EnvProjectID(env), e.Secret)
		mustProd := env == "prod" || env == "production" || w.Op.IsProductionResource(key)
		old, hadOld := w.Op.Projects[r.Project].Environments[env]
		sameOld := hadOld && config.ResourceKey(r.Provider, w.Op.Projects[r.Project].EnvProjectID(env), old.Secret) == key
		if sameOld && old.Production {
			mustProd = true
		}
		var isProd bool
		switch {
		case mustProd:
			isProd = true
		case nonProd[env]:
			isProd = false
		case sameOld:
			isProd = old.Production
		default:
			isProd = config.DefaultProduction(env)
		}
		prod[env] = isProd
		class := "non-production"
		if env == DefaultEnv && !isProd {
			class = "development"
		}
		if isProd {
			class = "PRODUCTION (locked by default)"
		}
		fmt.Fprintf(&b, "  %-10s → %s  [%s]\n", env, key, class)
	}
	b.WriteString("Trust is bound to these exact resources. Environments marked [PRODUCTION] require confirmation on every use.")
	p.Notice(b.String())
	ok, err := p.Confirm("Trust this mapping?")
	if err != nil {
		return err
	}
	if !ok {
		return errs.New(errs.Cancelled, "mapping not trusted")
	}
	w.Op.Trust(r, prod)
	if err := w.Op.Save(); err != nil {
		return err
	}
	p.Notice("Saved trusted mapping to " + w.Op.Path())
	return nil
}

// Resolve returns the trusted target for project/env. When a repository is
// loaded its required names are used (they can only add checks).
func (w *Workspace) Resolve(project, env string) (Target, error) {
	if env == "" {
		env = DefaultEnv
	}
	tp, ok := w.Op.Projects[project]
	if !ok {
		return Target{}, errs.Newf(errs.Trust, "project %s is not trusted on this machine", project).WithHint("run leyna init in the project")
	}
	te, ok := tp.Environments[env]
	if !ok {
		names := make([]string, 0, len(tp.Environments))
		for k := range tp.Environments {
			names = append(names, k)
		}
		sort.Strings(names)
		return Target{}, errs.Newf(errs.Usage, "project %s has no environment %q (available: %s)", project, env, strings.Join(names, ", ")).
			WithHint("pass --env <name> to select one of the available environments")
	}
	required := tp.Required
	if w.Repo != nil && w.Repo.Project == project {
		required = w.Repo.Required
	}
	pid := tp.EnvProjectID(env)
	key := config.ResourceKey(tp.Provider, pid, te.Secret)
	return Target{
		Project:    project,
		Env:        env,
		Ref:        provider.Ref{Provider: tp.Provider, ProjectID: pid, Secret: te.Secret},
		Production: te.Production || env == "prod" || env == "production" || w.Op.IsProductionResource(key),
		Policy:     bundle.Policy{Required: required, AllowCredentialNames: tp.AllowCredentialNames},
	}, nil
}

// RepoTarget resolves env for the loaded repository.
func (w *Workspace) RepoTarget(env string) (Target, error) {
	if w.Repo == nil {
		return Target{}, errs.New(errs.Config, "no leyna.yaml loaded")
	}
	return w.Resolve(w.Repo.Project, env)
}

// Action classifies an operation for production gating.
type Action string

const (
	ActRead    Action = "read"
	ActRun     Action = "run"
	ActWrite   Action = "write"
	ActRestore Action = "restore"
	ActExport  Action = "export"
)

// AuthorizeProd enforces the production gate. Non-production targets pass.
// Production requires an interactive terminal and typing the exact target;
// unattended calls fail closed. This prevents mistakes only: cloud IAM is
// the enforcement boundary.
func AuthorizeProd(t Target, act Action, p Prompter, detail string) error {
	if !t.Production {
		return nil
	}
	if p == nil || !p.Interactive() {
		return errs.Newf(errs.ProdLocked, "%s is production; unattended %s is refused", t.Label(), act).
			WithHint("run in an interactive terminal; daemon and backup jobs use separate trusted configurations")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n  ┌─ PRODUCTION ─────────────────────────────\n")
	fmt.Fprintf(&b, "  │ project:     %s\n  │ environment: %s\n  │ resource:    %s\n  │ action:      %s\n", t.Project, t.Env, t.Ref.String(), act)
	if detail != "" {
		fmt.Fprintf(&b, "  │ %s\n", detail)
	}
	b.WriteString("  └──────────────────────────────────────────\n")
	b.WriteString("  Access must come from a temporary cloud grant; Leyna never grants itself permissions.")
	p.Notice(b.String())
	return p.ConfirmTyped(fmt.Sprintf("Type %s to continue", t.Label()), t.Label())
}

// ProdDenialHint explains the external grant step after a denial.
func ProdDenialHint(t Target, err error) error {
	if t.Production && errs.Is(err, errs.PermissionDenied) {
		return errs.Newf(errs.PermissionDenied, "Google Cloud IAM denied access to production %s", t.Label()).
			WithHint("request your temporary production grant (e.g. a Google PAM entitlement, ordinarily 15 minutes) through the separate privileged workflow, then retry")
	}
	return err
}
