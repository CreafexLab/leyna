package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

func (a *app) initCmd() *cobra.Command {
	var project, projectID, providerName string
	var envProjects map[string]string
	c := &cobra.Command{
		Use:   "init",
		Short: "Create or trust leyna.yaml and verify its mappings (never provisions cloud resources)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path := a.configPath
			if path == "" {
				wd, _ := os.Getwd()
				if p, err := config.FindRepo(wd); err == nil {
					path = p
				} else {
					if project == "" || projectID == "" {
						return errs.New(errs.Usage, "no leyna.yaml found").
							WithHint("create one with: leyna init --project NAME --project-id GCP_PROJECT")
					}
					path = filepath.Join(wd, config.RepoFileName)
					if err := scaffold(path, project, projectID, providerName, envProjects); err != nil {
						return err
					}
					a.notice("Created %s (commit it; it contains identifiers only).", path)
				}
			}
			repo, err := config.LoadRepo(path)
			if err != nil {
				return err
			}
			op, err := config.LoadOperator()
			if err != nil {
				return err
			}
			ws := core.NewWorkspace(op, repo)
			status, diffs := op.CheckTrust(repo)
			if status != config.Trusted {
				if !a.prompt.Interactive() {
					return ws.EnsureTrusted(a.prompt)
				}
				if err := ws.ConfirmTrust(a.prompt, status, diffs); err != nil {
					return err
				}
			} else {
				a.notice("Mapping for %s is already trusted (%s).", repo.Project, op.Path())
			}
			return a.verify(cmd.Context(), ws)
		},
	}
	c.Flags().StringVar(&project, "project", "", "project name for a new leyna.yaml")
	c.Flags().StringVar(&projectID, "project-id", "", "Google Cloud project ID for a new leyna.yaml")
	c.Flags().StringVar(&providerName, "provider", "gcp", "provider for a new leyna.yaml")
	c.Flags().StringToStringVar(&envProjects, "env-project-id", nil, "per-environment project for a new leyna.yaml, e.g. prod=my-secrets-prod (repeatable)")
	return c
}

func scaffold(path, project, projectID, prov string, envProjects map[string]string) error {
	if _, err := os.Lstat(path); err == nil {
		return errs.Newf(errs.Usage, "%s already exists", path)
	}
	for env := range envProjects {
		if env != "dev" && env != "prod" {
			return errs.Newf(errs.Usage, "--env-project-id: a new leyna.yaml has environments dev and prod, not %q", env)
		}
	}
	envBlock := func(env string) string {
		s := fmt.Sprintf("  %s:\n    secret: %s-%s\n", env, project, env)
		if pid := envProjects[env]; pid != "" && pid != projectID {
			s += fmt.Sprintf("    projectId: %s\n", pid)
		}
		return s
	}
	content := fmt.Sprintf("schema: 1\nproject: %s\nprovider: %s\nsettings:\n  projectId: %s\nenvironments:\n%s%srequired: []\n",
		project, prov, projectID, envBlock("dev"), envBlock("prod"))
	if _, err := config.ParseRepo([]byte(content)); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return errs.Newf(errs.Usage, "cannot create %s", path)
	}
	defer f.Close()
	_, err = f.WriteString(content)
	return err
}

func (a *app) verify(ctx context.Context, ws *core.Workspace) error {
	tw := tabwriter.NewWriter(a.stderr, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ENV\tRESOURCE\tSTATE")
	for _, env := range ws.Repo.EnvNames() {
		t, err := ws.RepoTarget(env)
		if err != nil {
			return err
		}
		if t.Production {
			fmt.Fprintf(tw, "%s\t%s\tproduction: not checked (run leyna doctor --env %s with a grant)\n", env, t.Ref, env)
			continue
		}
		m, err := ws.Client(ctx, t.Project)
		if err != nil {
			fmt.Fprintf(tw, "%s\t%s\t%s\n", env, t.Ref, errs.Sanitize(err).Message)
			continue
		}
		h, err := m.Head(ctx, t.Ref)
		switch {
		case errs.Is(err, errs.NotFound):
			fmt.Fprintf(tw, "%s\t%s\tmissing: provision it (see docs/gcp-iam.md), e.g. gcloud secrets create %s --project %s\n", env, t.Ref, t.Ref.Secret, t.Ref.ProjectID)
		case err != nil:
			fmt.Fprintf(tw, "%s\t%s\t%s\n", env, t.Ref, errs.Sanitize(err).Category)
		case !h.Published():
			fmt.Fprintf(tw, "%s\t%s\tempty: publish a first revision with leyna import --env %s --file .env\n", env, t.Ref, env)
		default:
			fmt.Fprintf(tw, "%s\t%s\tpublished revision %s\n", env, t.Ref, h.Version)
		}
	}
	return tw.Flush()
}

type check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, warn, fail, skip
	Detail string `json:"detail"`
}

func (a *app) doctorCmd() *cobra.Command {
	var env string
	c := &cobra.Command{
		Use:   "doctor",
		Short: "Diagnose mapping, identity, provider reachability, alias state and required fields",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			var checks []check
			add := func(name, status, detail string) { checks = append(checks, check{name, status, detail}) }
			defer func() {
				if a.jsonOut {
					a.printJSON(map[string]any{"checks": checks})
					return
				}
				tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
				for _, c := range checks {
					fmt.Fprintf(tw, "%s\t%s\t%s\n", strings.ToUpper(c.Status), c.Name, c.Detail)
				}
				tw.Flush()
			}()
			op, err := config.LoadOperator()
			if err != nil {
				add("operator config", "fail", errs.Sanitize(err).Message)
				return err
			}
			add("operator config", "ok", op.Path())
			path := a.configPath
			if path == "" {
				wd, _ := os.Getwd()
				path, err = config.FindRepo(wd)
				if err != nil {
					add("leyna.yaml", "fail", errs.Sanitize(err).Message)
					return err
				}
			}
			repo, err := config.LoadRepo(path)
			if err != nil {
				add("leyna.yaml", "fail", errs.Sanitize(err).Message)
				return err
			}
			add("leyna.yaml", "ok", repo.Path)
			ws := core.NewWorkspace(op, repo)
			status, diffs := op.CheckTrust(repo)
			switch status {
			case config.Trusted:
				add("trusted mapping", "ok", repo.Project)
			case config.Changed:
				add("trusted mapping", "fail", "changed: "+strings.Join(diffs, ", "))
				return errs.New(errs.Trust, "mapping changed since it was trusted").WithHint("run leyna init")
			default:
				add("trusted mapping", "fail", "not trusted on this machine")
				return errs.New(errs.Trust, "mapping not trusted").WithHint("run leyna init")
			}
			t, err := ws.RepoTarget(env)
			if err != nil {
				add("environment", "fail", errs.Sanitize(err).Message)
				return err
			}
			cls := "development"
			if t.Production {
				cls = "production"
			}
			add("environment", "ok", fmt.Sprintf("%s → %s (%s)", t.Env, t.Ref, cls))
			if t.Production {
				if err := core.AuthorizeProd(t, core.ActRead, a.prompt, "doctor reads metadata and the published bundle (names only shown)"); err != nil {
					add("production gate", "fail", errs.Sanitize(err).Message)
					return err
				}
			}
			m, err := ws.Client(ctx, t.Project)
			if err != nil {
				add("identity", "fail", errs.Sanitize(err).Message)
				return err
			}
			if ws.CredInfo.Source != "" {
				add("identity", "ok", fmt.Sprintf("source=%s type=%s", ws.CredInfo.Source, ws.CredInfo.Type))
			}
			caps := m.Capabilities()
			add("capabilities", "ok", fmt.Sprintf("conditional=%v history=%v integrity=%v max=%dB", caps.ConditionalPublish, caps.History, caps.Integrity, caps.MaxPayloadBytes))
			h, err := m.Head(ctx, t.Ref)
			if err != nil {
				e := errs.Sanitize(core.ProdDenialHint(t, err))
				add("provider metadata (secrets.get)", "fail", string(e.Category)+": "+e.Message)
				return err
			}
			add("provider metadata (secrets.get)", "ok", "reachable")
			if !h.Published() {
				add("published alias", "warn", "no 'current' alias: nothing is published (readers fail closed)")
				return nil
			}
			add("published alias", "ok", "current → version "+h.Version)
			b, err := m.Read(ctx, t.Ref, h.Version)
			if err != nil {
				e := errs.Sanitize(core.ProdDenialHint(t, err))
				add("payload access (versions.access)", "fail", string(e.Category)+": "+e.Message)
				return err
			}
			add("payload access (versions.access)", "ok", fmt.Sprintf("%d variables", b.Len()))
			rep := t.Policy.Inspect(b)
			switch {
			case len(rep.Reserved) > 0:
				add("validation", "fail", "reserved names: "+strings.Join(rep.Reserved, ", "))
			case len(rep.Missing)+len(rep.Empty) > 0:
				add("required fields", "fail", "missing or empty: "+strings.Join(append(rep.Missing, rep.Empty...), ", "))
			default:
				add("required fields", "ok", fmt.Sprintf("%d required present; %d/%d bytes", len(t.Policy.Required), rep.Bytes, rep.MaxBytes))
			}
			return nil
		},
	}
	envFlag(c, &env)
	a.addJSON(c)
	return c
}

func (a *app) gateRead(t core.Target, detail string) error {
	return core.AuthorizeProd(t, core.ActRead, a.prompt, detail)
}

func (a *app) listCmd() *cobra.Command {
	var env string
	c := &cobra.Command{
		Use:   "list",
		Short: "List variable names and their state (never values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			if err := a.gateRead(t, ""); err != nil {
				return err
			}
			s, err := ws.ReadPublished(cmd.Context(), t)
			if err != nil {
				return err
			}
			names := core.Names(t, s.Bundle)
			if a.jsonOut {
				return a.printJSON(map[string]any{"project": t.Project, "environment": t.Env, "version": s.Head.Version, "names": names})
			}
			fmt.Fprintf(a.stderr, "%s  revision %s\n", t.Label(), s.Head.Version)
			tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
			for _, n := range names {
				var st []string
				if n.Required {
					st = append(st, "required")
				}
				if !n.Present {
					st = append(st, "MISSING")
				} else if n.Empty {
					st = append(st, "empty")
				}
				if n.Reserved {
					st = append(st, "RESERVED")
				}
				fmt.Fprintf(tw, "%s\t%s\n", n.Name, strings.Join(st, ","))
			}
			return tw.Flush()
		},
	}
	envFlag(c, &env)
	a.addJSON(c)
	return c
}

func (a *app) checkCmd() *cobra.Command {
	var env string
	c := &cobra.Command{
		Use:   "check",
		Short: "Check that required variables are present and the bundle is valid",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			if err := a.gateRead(t, ""); err != nil {
				return err
			}
			s, err := ws.ReadPublished(cmd.Context(), t)
			if err != nil {
				return err
			}
			rep := t.Policy.Inspect(s.Bundle)
			if a.jsonOut {
				a.printJSON(map[string]any{"project": t.Project, "environment": t.Env, "version": s.Head.Version, "ok": rep.OK(), "report": rep})
			} else if rep.OK() {
				fmt.Fprintf(a.stdout, "ok  %s revision %s: %d variables, all %d required present\n", t.Label(), s.Head.Version, s.Bundle.Len(), len(t.Policy.Required))
			}
			return t.Policy.Check(s.Bundle)
		},
	}
	envFlag(c, &env)
	a.addJSON(c)
	return c
}

func (a *app) diffCmd() *cobra.Command {
	c := &cobra.Command{
		Use:   "diff LEFT RIGHT",
		Short: "Compare two environments by name (values compared in memory, never shown)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, err := a.workspace(true)
			if err != nil {
				return err
			}
			lt, err := ws.RepoTarget(args[0])
			if err != nil {
				return err
			}
			rt, err := ws.RepoTarget(args[1])
			if err != nil {
				return err
			}
			gate := func(t core.Target) *errs.Error {
				if !t.Production {
					return nil
				}
				if err := a.gateRead(t, "compare names only; values stay in memory"); err != nil {
					return errs.Sanitize(err)
				}
				return nil
			}
			res := ws.Compare(cmd.Context(), lt, rt, gate(lt), gate(rt))
			if a.jsonOut {
				return a.printJSON(res)
			}
			for _, side := range []struct {
				name string
				e    *errs.Error
			}{{res.Left, res.LeftError}, {res.Right, res.RightError}} {
				if side.e != nil {
					fmt.Fprintf(a.stderr, "%s: unavailable (%s: %s)\n", side.name, side.e.Category, side.e.Message)
				}
			}
			tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintf(tw, "NAME\t%s vs %s\n", res.Left, res.Right)
			for _, e := range res.Entries {
				fmt.Fprintf(tw, "%s\t%s\n", e.Name, e.State)
			}
			return tw.Flush()
		},
	}
	a.addJSON(c)
	return c
}

func (a *app) historyCmd() *cobra.Command {
	var env, cursor string
	c := &cobra.Command{
		Use:   "history",
		Short: "List revision metadata; the published one is marked current",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			if err := a.gateRead(t, "metadata only"); err != nil {
				return err
			}
			p, err := ws.History(cmd.Context(), t, cursor)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.printJSON(p)
			}
			printHistory(a, t, p)
			return nil
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&cursor, "cursor", "", "continue from a previous page")
	a.addJSON(c)
	return c
}

func printHistory(a *app, t core.Target, p provider.Page) {
	tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "VERSION\tCREATED\tSTATE\t")
	for _, r := range p.Revisions {
		mark := ""
		if r.Current {
			mark = "← current (published)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Version, r.Created.Local().Format(time.DateTime), r.State, mark)
	}
	tw.Flush()
	fmt.Fprintln(a.stderr, "Only the version marked current is published; other versions may be earlier publications or unpublished candidates.")
	if p.Next != "" {
		fmt.Fprintf(a.stderr, "More: leyna history --env %s --cursor %s\n", t.Env, p.Next)
	}
}
