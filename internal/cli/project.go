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

type envSpec struct {
	Name      string
	ProjectID string
	Secret    string
}

func (a *app) initCmd() *cobra.Command {
	var appName, legacyProject string
	var gcpProject, legacyProjectID string
	var providerName string
	var envSpecs []string
	c := &cobra.Command{
		Use:   "init",
		Short: "Create or trust leyna.yaml and verify its mappings (never provisions cloud resources)",
		Long: `Create a new leyna.yaml (interactively or from flags), trust its mapping on
this machine, and verify reachability of non-production secrets.

Examples:
  leyna init                                          # interactive setup
  leyna init --app simple-post --gcp-project acme-sec # dev + prod in one GCP project
  leyna init --app simple-post \
    --env dev=acme-secrets-dev \
    --env staging=acme-secrets-dev \
    --env prod=acme-secrets                           # custom environments across projects`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if appName != "" && legacyProject != "" && appName != legacyProject {
				return errs.New(errs.Usage, "cannot pass both --app and --project with different values")
			}
			if appName == "" {
				appName = legacyProject
			}
			if gcpProject != "" && legacyProjectID != "" && gcpProject != legacyProjectID {
				return errs.New(errs.Usage, "cannot pass both --gcp-project and --project-id with different values")
			}
			if gcpProject == "" {
				gcpProject = legacyProjectID
			}

			scaffoldFlagUsed := cmd.Flags().Changed("app") || cmd.Flags().Changed("project") ||
				cmd.Flags().Changed("gcp-project") || cmd.Flags().Changed("project-id") ||
				cmd.Flags().Changed("env") || cmd.Flags().Changed("provider")

			op, err := config.LoadOperator()
			if err != nil {
				return err
			}

			path := a.configPath
			exists := false
			if path != "" {
				if _, err := os.Lstat(path); err == nil {
					exists = true
				} else if !os.IsNotExist(err) {
					return errs.Newf(errs.Config, "cannot read %s", path)
				}
			} else {
				wd, err := os.Getwd()
				if err != nil {
					return errs.New(errs.Config, "cannot determine the working directory")
				}
				if p, err := config.FindRepo(wd); err == nil {
					path = p
					exists = true
				} else {
					path = filepath.Join(wd, config.RepoFileName)
				}
			}

			if exists && scaffoldFlagUsed {
				return errs.Newf(errs.Usage, "%s already exists; edit it directly instead of passing init flags", path)
			}

			nonProd := map[string]bool{}
			askedClass := map[string]bool{}

			if !exists {
				if providerName != "gcp" && providerName != "fake" {
					return errs.Newf(errs.Config, "unsupported provider %q (supported: gcp)", providerName)
				}
				specs, err := parseEnvSpecs(envSpecs)
				if err != nil {
					return err
				}
				if flagsComplete(appName, gcpProject, specs) {
					if len(specs) == 0 {
						specs = []envSpec{{Name: "dev"}, {Name: "prod"}}
					}
					if err := scaffoldFile(path, appName, providerName, gcpProject, specs); err != nil {
						return err
					}
				} else {
					if !a.prompt.Interactive() {
						return errs.New(errs.Usage, "no leyna.yaml found").
							WithHint("run leyna init in a terminal, or pass flags:\n         leyna init --app NAME --env dev=DEV_GCP_PROJECT --env prod=PROD_GCP_PROJECT")
					}
					if err := a.interactiveScaffold(path, op, appName, providerName, gcpProject, specs, nonProd, askedClass); err != nil {
						return err
					}
				}
				a.notice("Created %s (commit it; it contains identifiers only).", path)
			}

			repo, err := config.LoadRepo(path)
			if err != nil {
				return err
			}
			ws := core.NewWorkspace(op, repo)
			status, diffs := op.CheckTrust(repo)
			if status != config.Trusted {
				if !a.prompt.Interactive() {
					return ws.EnsureTrusted(a.prompt)
				}
				// Ask how to classify any custom environment (not dev, prod, or
				// production) whose resource is not already trusted/production.
				for _, env := range repo.EnvNames() {
					if askedClass[env] || env == core.DefaultEnv || env == "prod" || env == "production" {
						continue
					}
					e := repo.Environments[env]
					key := config.ResourceKey(repo.Provider, repo.EnvProjectID(env), e.Secret)
					if op.IsProductionResource(key) {
						continue
					}
					if old, ok := op.Projects[repo.Project].Environments[env]; ok &&
						config.ResourceKey(repo.Provider, op.Projects[repo.Project].EnvProjectID(env), old.Secret) == key {
						continue
					}
					isProd, err := a.prompt.ConfirmDefaultYes(fmt.Sprintf("Treat %s (%s) as production?", env, key))
					if err != nil {
						return err
					}
					if !isProd {
						nonProd[env] = true
					}
				}
				if err := ws.ConfirmTrustWithClass(a.prompt, status, diffs, nonProd); err != nil {
					return err
				}
			} else {
				tp := op.Projects[repo.Project]
				if !stringSlicesEqual(tp.Required, repo.Required) {
					tp.Required = append([]string{}, repo.Required...)
					op.Projects[repo.Project] = tp
					if err := op.Save(); err != nil {
						return err
					}
					a.notice("Synced required variable list for %s (%s).", repo.Project, op.Path())
				} else {
					a.notice("Mapping for %s is already trusted (%s).", repo.Project, op.Path())
				}
			}
			return a.verify(cmd.Context(), ws)
		},
	}
	c.Flags().StringVar(&appName, "app", "", "application name for a new leyna.yaml (e.g. simple-post)")
	c.Flags().StringVar(&gcpProject, "gcp-project", "", "default Google Cloud project ID for environments without an explicit project")
	c.Flags().StringArrayVar(&envSpecs, "env", nil, "environment mapping: NAME, NAME=CLOUD_PROJECT, or NAME=CLOUD_PROJECT/SECRET (repeatable)")
	c.Flags().StringVar(&providerName, "provider", "gcp", "provider for a new leyna.yaml")
	c.Flags().StringVar(&legacyProject, "project", "", "alias for --app")
	c.Flags().StringVar(&legacyProjectID, "project-id", "", "alias for --gcp-project")
	_ = c.Flags().MarkHidden("project")
	_ = c.Flags().MarkHidden("project-id")
	return c
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func flagsComplete(appName, defaultProjectID string, specs []envSpec) bool {
	if appName == "" {
		return false
	}
	if len(specs) == 0 {
		return defaultProjectID != ""
	}
	for _, s := range specs {
		if s.ProjectID == "" && defaultProjectID == "" {
			return false
		}
	}
	return true
}

func parseEnvSpecs(raw []string) ([]envSpec, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if len(raw) > 16 {
		return nil, errs.New(errs.Usage, "at most 16 environments are supported")
	}
	seen := map[string]bool{}
	out := make([]envSpec, 0, len(raw))
	for _, item := range raw {
		s, err := parseEnvSpec(item)
		if err != nil {
			return nil, err
		}
		if seen[s.Name] {
			return nil, errs.Newf(errs.Usage, "--env: duplicate environment %q", s.Name)
		}
		seen[s.Name] = true
		out = append(out, s)
	}
	return out, nil
}

func parseEnvSpec(raw string) (envSpec, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return envSpec{}, errs.New(errs.Usage, "--env value cannot be empty")
	}
	name, rest, hasEq := strings.Cut(raw, "=")
	name = strings.TrimSpace(name)
	if !config.ValidEnvName(name) {
		return envSpec{}, errs.Newf(errs.Usage, "--env: invalid environment name %q (use lowercase letters, digits and '-', starting with a letter)", name)
	}
	if !hasEq {
		return envSpec{Name: name}, nil
	}
	rest = strings.TrimSpace(rest)
	if rest == "" || strings.Contains(rest, "=") {
		return envSpec{}, errs.Newf(errs.Usage, "--env %q: expected NAME=CLOUD_PROJECT or NAME=CLOUD_PROJECT/SECRET", raw)
	}
	pid, sec, hasSlash := strings.Cut(rest, "/")
	if hasSlash {
		if sec == "" || strings.Contains(sec, "/") {
			return envSpec{}, errs.Newf(errs.Usage, "--env %q: expected NAME=CLOUD_PROJECT/SECRET or NAME=/SECRET", raw)
		}
		return envSpec{Name: name, ProjectID: strings.TrimSpace(pid), Secret: strings.TrimSpace(sec)}, nil
	}
	return envSpec{Name: name, ProjectID: rest}, nil
}

func parseEnvList(raw string) ([]envSpec, error) {
	parts := strings.Split(raw, ",")
	seen := map[string]bool{}
	var out []envSpec
	for _, p := range parts {
		name := strings.TrimSpace(p)
		if name == "" {
			continue
		}
		if !config.ValidEnvName(name) {
			return nil, errs.Newf(errs.Usage, "invalid environment name %q (start with a lowercase letter; use lowercase letters, digits and '-' only)", name)
		}
		if seen[name] {
			return nil, errs.Newf(errs.Usage, "duplicate environment %q", name)
		}
		seen[name] = true
		out = append(out, envSpec{Name: name})
	}
	if len(out) == 0 {
		return nil, errs.New(errs.Usage, "enter at least one environment")
	}
	if len(out) > 16 {
		return nil, errs.New(errs.Usage, "at most 16 environments are supported")
	}
	return out, nil
}

func suggestAppName(dir string) string {
	dir = strings.ToLower(strings.TrimSpace(dir))
	var b strings.Builder
	prevDash := false
	for _, r := range dir {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case !prevDash && b.Len() > 0:
			b.WriteByte('-')
			prevDash = true
		}
	}
	s := strings.Trim(b.String(), "-")
	if len(s) > 63 {
		s = strings.TrimRight(s[:63], "-")
	}
	if !config.ValidProjectName(s) {
		return ""
	}
	return s
}

func providerProjectLabel(prov string) string {
	switch prov {
	case "gcp":
		return "GCP project ID"
	case "fake":
		return "fake namespace"
	default:
		return "cloud project ID"
	}
}

func (a *app) interactiveScaffold(path string, op *config.Operator, appName, prov, defaultProjectID string, specs []envSpec, nonProd, askedClass map[string]bool) error {
	a.notice("Setting up %s", path)

	if appName != "" {
		if !config.ValidProjectName(appName) {
			return errs.Newf(errs.Usage, "invalid --app %q: must be lowercase letters, digits and '-', at most 63 characters", appName)
		}
	} else {
		defApp := suggestAppName(filepath.Base(filepath.Dir(path)))
		for {
			ans, err := a.prompt.Ask("App name", defApp)
			if err != nil {
				return err
			}
			if config.ValidProjectName(ans) {
				appName = ans
				break
			}
			a.notice("  App name must be lowercase letters, digits and '-', at most 63 characters.")
		}
	}

	if len(specs) == 0 {
		for {
			ans, err := a.prompt.Ask("Environments (comma-separated)", "dev,prod")
			if err != nil {
				return err
			}
			parsed, err := parseEnvList(ans)
			if err == nil {
				specs = parsed
				break
			}
			a.notice("  %s", errs.Sanitize(err).Message)
		}
	}

	projLabel := providerProjectLabel(prov)
	lastProjectID := defaultProjectID
	seenResources := map[string]string{}

	for i := range specs {
		env := specs[i].Name

		pid := specs[i].ProjectID
		if pid != "" {
			if err := config.ValidateResource(prov, pid, "placeholder"); err != nil {
				return errs.Newf(errs.Usage, "environment %s: %s", env, errs.Sanitize(err).Message)
			}
		} else {
			for {
				ans, err := a.prompt.Ask(fmt.Sprintf("  %s — %s", env, projLabel), lastProjectID)
				if err != nil {
					return err
				}
				if err := config.ValidateResource(prov, ans, "placeholder"); err == nil {
					pid = ans
					break
				} else {
					a.notice("  %s", errs.Sanitize(err).Message)
				}
			}
		}
		specs[i].ProjectID = pid
		lastProjectID = pid

		sec := specs[i].Secret
		if sec != "" {
			if err := config.ValidateResource(prov, pid, sec); err != nil {
				return errs.Newf(errs.Usage, "environment %s: %s", env, errs.Sanitize(err).Message)
			}
			if other, dup := seenResources[pid+"/"+sec]; dup {
				return errs.Newf(errs.Usage, "environments %s and %s map to the same secret", other, env)
			}
		} else {
			defSecret := appName + "-" + env
			for {
				ans, err := a.prompt.Ask(fmt.Sprintf("  %s — secret ID", env), defSecret)
				if err != nil {
					return err
				}
				if err := config.ValidateResource(prov, pid, ans); err != nil {
					a.notice("  %s", errs.Sanitize(err).Message)
					continue
				}
				if other, dup := seenResources[pid+"/"+ans]; dup {
					a.notice("  Secret %s/%s is already used by %s; choose another.", pid, ans, other)
					continue
				}
				sec = ans
				break
			}
		}
		specs[i].Secret = sec
		seenResources[pid+"/"+sec] = env

		if env != core.DefaultEnv && env != "prod" && env != "production" {
			key := config.ResourceKey(prov, pid, sec)
			if !op.IsProductionResource(key) {
				isProd, err := a.prompt.ConfirmDefaultYes(fmt.Sprintf("  %s — require production confirmation on use?", env))
				if err != nil {
					return err
				}
				if !isProd {
					nonProd[env] = true
				}
				askedClass[env] = true
			}
		}
	}

	return scaffoldFile(path, appName, prov, defaultProjectID, specs)
}

func scaffoldYAML(appName, prov, defaultProjectID string, specs []envSpec) (string, error) {
	if len(specs) == 0 {
		return "", errs.New(errs.Usage, "at least one environment is required")
	}
	resolved := make([]envSpec, len(specs))
	for i, s := range specs {
		pid := s.ProjectID
		if pid == "" {
			pid = defaultProjectID
		}
		sec := s.Secret
		if sec == "" {
			sec = appName + "-" + s.Name
		}
		resolved[i] = envSpec{Name: s.Name, ProjectID: pid, Secret: sec}
	}

	topProjectID := defaultProjectID
	if topProjectID == "" {
		allSame := true
		for _, s := range resolved[1:] {
			if s.ProjectID != resolved[0].ProjectID {
				allSame = false
				break
			}
		}
		if allSame {
			topProjectID = resolved[0].ProjectID
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "schema: 1\nproject: %s\nprovider: %s\n", appName, prov)
	if topProjectID != "" {
		fmt.Fprintf(&b, "settings:\n  projectId: %s\n", topProjectID)
	}
	b.WriteString("environments:\n")
	for _, s := range resolved {
		fmt.Fprintf(&b, "  %s:\n", s.Name)
		if s.ProjectID != topProjectID {
			fmt.Fprintf(&b, "    projectId: %s\n", s.ProjectID)
		}
		fmt.Fprintf(&b, "    secret: %s\n", s.Secret)
	}
	b.WriteString("required: []\n")

	content := b.String()
	if _, err := config.ParseRepo([]byte(content)); err != nil {
		return "", err
	}
	return content, nil
}

func scaffoldFile(path, appName, prov, defaultProjectID string, specs []envSpec) error {
	if _, err := os.Lstat(path); err == nil {
		return errs.Newf(errs.Usage, "%s already exists", path)
	}
	content, err := scaffoldYAML(appName, prov, defaultProjectID, specs)
	if err != nil {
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
