package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

type writeOpts struct {
	yes    bool
	action core.Action
	what   string // short description for the preview
}

// publishFlow is the single CLI publication path: snapshot → build →
// validate → preview → confirm → conditional publish. On a conflict the
// user sees which names the winner changed and must review again.
func (a *app) publishFlow(ctx context.Context, ws *core.Workspace, t core.Target, o writeOpts, build func(base core.Snapshot) (bundle.Bundle, error)) error {
	if t.Production && !a.prompt.Interactive() {
		return core.AuthorizeProd(t, o.action, a.prompt, "")
	}
	for attempt := 0; ; attempt++ {
		m, snap, err := ws.ReadSnapshot(ctx, t)
		if err != nil {
			return err
		}
		next, err := build(snap)
		if err != nil {
			return err
		}
		plan, err := core.NewPlan(t, m, snap, next)
		if err != nil {
			return err
		}
		if plan.NoOp() {
			a.notice("No changes: %s revision %s already has this content.", t.Label(), snap.Head.Version)
			if a.jsonOut {
				return a.printJSON(map[string]any{"published": false, "noop": true, "version": snap.Head.Version})
			}
			return nil
		}
		a.printPlan(plan, o)
		if err := a.confirmWrite(t, o); err != nil {
			return err
		}
		h, err := ws.Publish(ctx, plan)
		if errs.Is(err, errs.Conflict) && attempt < 2 && a.prompt.Interactive() {
			e := errs.Sanitize(err)
			a.notice("\nConflict: %s", e.Message)
			if len(e.Names) > 0 {
				a.notice("  names changed by the other publication: %s", strings.Join(e.Names, ", "))
			}
			again, cerr := a.prompt.Confirm("Rebuild your change on top of the new revision and review it again?")
			if cerr != nil || !again {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		a.notice("Published %s revision %s.", t.Label(), h.Version)
		a.notice("Running processes keep their old values until restarted; production hosts pick it up on their next poll.")
		if a.jsonOut {
			return a.printJSON(map[string]any{"published": true, "version": h.Version, "summary": plan.Summary})
		}
		return nil
	}
}

func (a *app) printPlan(p core.Plan, o writeOpts) {
	base := "nothing published yet (initial publication)"
	if p.Base.Published() {
		base = "revision " + p.Base.Head.Version
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%s → %s\n  target:  %s\n  base:    %s\n", o.what, p.Target.Label(), p.Target.Ref, base)
	row := func(label string, names []string) {
		if len(names) > 0 {
			fmt.Fprintf(&b, "  %-9s %s\n", label+":", strings.Join(names, ", "))
		}
	}
	row("added", p.Summary.Added)
	row("changed", p.Summary.Changed)
	row("removed", p.Summary.Removed)
	fmt.Fprintf(&b, "  unchanged: %d\n", len(p.Summary.Unchanged))
	if len(p.Report.Missing) > 0 {
		fmt.Fprintf(&b, "  WARNING: required names still missing (runtime readers will refuse this revision): %s\n", strings.Join(p.Report.Missing, ", "))
	}
	a.notice("%s", strings.TrimRight(b.String(), "\n"))
}

func (a *app) confirmWrite(t core.Target, o writeOpts) error {
	if t.Production || o.action == core.ActRestore {
		if t.Production {
			return core.AuthorizeProd(t, o.action, a.prompt, o.what)
		}
		if !a.prompt.Interactive() {
			if o.yes {
				return nil
			}
			return errs.New(errs.Usage, "restore requires typed confirmation in a terminal, or --yes for development environments")
		}
		return a.prompt.ConfirmTyped("Type "+t.Label()+" to publish this restore", t.Label())
	}
	if o.yes {
		return nil
	}
	if !a.prompt.Interactive() {
		return errs.New(errs.Usage, "confirmation required").WithHint("pass --yes to publish to a development environment without a prompt")
	}
	ok, err := a.prompt.Confirm(fmt.Sprintf("Publish to %s?", t.Label()))
	if err != nil {
		return err
	}
	if !ok {
		return errs.New(errs.Cancelled, "nothing was published")
	}
	return nil
}

func (a *app) setCmd() *cobra.Command {
	var env string
	var fromStdin, yes bool
	c := &cobra.Command{
		Use:   "set NAME",
		Short: "Set one variable (hidden prompt, or --stdin for automation)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := bundle.ValidName(name); err != nil {
				return err
			}
			if bundle.IsProcessControl(name) || bundle.IsCredentialRouting(name) {
				return errs.Newf(errs.Validation, "%s is a reserved process-control or credential-routing name", name)
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			if t.Production && !a.prompt.Interactive() {
				return core.AuthorizeProd(t, core.ActWrite, a.prompt, "")
			}
			var value string
			if fromStdin {
				data, err := io.ReadAll(io.LimitReader(os.Stdin, bundle.DefaultMaxBytes+1))
				if err != nil {
					return errs.New(errs.Usage, "cannot read stdin")
				}
				if len(data) > bundle.DefaultMaxBytes {
					return errs.New(errs.Limit, "value is too large")
				}
				value = string(data)
			} else {
				v, err := a.prompt.ReadSecret(fmt.Sprintf("Value for %s (hidden): ", name))
				if err != nil {
					return err
				}
				value = v
			}
			return a.publishFlow(cmd.Context(), ws, t, writeOpts{yes: yes, action: core.ActWrite, what: "set " + name}, func(base core.Snapshot) (bundle.Bundle, error) {
				return base.Bundle.Apply(map[string]string{name: value}, nil)
			})
		},
	}
	envFlag(c, &env)
	c.Flags().BoolVar(&fromStdin, "stdin", false, "read the value from stdin verbatim (use printf, not echo, to avoid a trailing newline)")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation for development environments")
	a.addJSON(c)
	return c
}

func (a *app) unsetCmd() *cobra.Command {
	var env string
	var yes bool
	c := &cobra.Command{
		Use:   "unset NAME...",
		Short: "Remove variables",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			return a.publishFlow(cmd.Context(), ws, t, writeOpts{yes: yes, action: core.ActWrite, what: "unset " + strings.Join(args, " ")}, func(base core.Snapshot) (bundle.Bundle, error) {
				if !base.Published() {
					return bundle.Bundle{}, errs.Newf(errs.NotPublished, "%s has no published revision", t.Label())
				}
				return base.Bundle.Apply(nil, args)
			})
		},
	}
	envFlag(c, &env)
	c.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation for development environments")
	a.addJSON(c)
	return c
}

// parseImport parses dotenv or JSON without execution or interpolation.
func parseImport(data []byte, format, name string) (bundle.Bundle, error) {
	if format == "auto" {
		format = "dotenv"
		if strings.HasSuffix(name, ".json") || strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
			format = "json"
		}
	}
	switch format {
	case "dotenv":
		return bundle.ParseDotenv(data, bundle.DefaultMaxBytes)
	case "json":
		return bundle.ParseJSON(data, bundle.DefaultMaxBytes)
	default:
		return bundle.Bundle{}, errs.New(errs.Usage, "--format must be auto, dotenv or json")
	}
}

func (a *app) importCmd() *cobra.Command {
	var env, file, format string
	var replace, yes bool
	c := &cobra.Command{
		Use:   "import --file PATH",
		Short: "Import dotenv or JSON (merge by default; --replace deletes missing names)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if file == "" {
				return errs.New(errs.Usage, "--file is required (use - for stdin)")
			}
			var data []byte
			var err error
			if file == "-" {
				data, err = io.ReadAll(io.LimitReader(os.Stdin, 2*bundle.DefaultMaxBytes+1))
			} else {
				data, err = readLimited(file, 2*bundle.DefaultMaxBytes)
			}
			if err != nil {
				return err
			}
			incoming, err := parseImport(data, format, file)
			if err != nil {
				return err
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			mode := "merge"
			if replace {
				mode = "replace"
			}
			return a.publishFlow(cmd.Context(), ws, t, writeOpts{yes: yes, action: core.ActWrite, what: "import (" + mode + ")"}, func(base core.Snapshot) (bundle.Bundle, error) {
				if replace {
					return incoming, nil
				}
				return base.Bundle.Merge(incoming), nil
			})
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&file, "file", "", "dotenv or JSON file to import (- for stdin)")
	c.Flags().StringVar(&format, "format", "auto", "auto, dotenv or json")
	c.Flags().BoolVar(&replace, "replace", false, "replace the whole bundle: names missing from the file are deleted")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "skip the confirmation for development environments")
	a.addJSON(c)
	return c
}

func readLimited(path string, max int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errs.Newf(errs.Usage, "cannot open %s", path)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return nil, errs.Newf(errs.Usage, "cannot read %s", path)
	}
	if len(data) > max {
		return nil, errs.Newf(errs.Limit, "%s is too large", path)
	}
	return data, nil
}

func (a *app) restoreCmd() *cobra.Command {
	var env, version string
	var yes bool
	c := &cobra.Command{
		Use:   "restore --version ID",
		Short: "Publish the contents of an older revision as a new revision",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if version == "" {
				return errs.New(errs.Usage, "--version is required (see leyna history)")
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			var old *bundle.Bundle
			return a.publishFlow(cmd.Context(), ws, t, writeOpts{yes: yes, action: core.ActRestore, what: "restore contents of version " + version}, func(base core.Snapshot) (bundle.Bundle, error) {
				if old == nil {
					b, err := ws.ReadVersion(cmd.Context(), t, version)
					if err != nil {
						return bundle.Bundle{}, err
					}
					old = &b
				}
				return *old, nil
			})
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&version, "version", "", "version ID to restore (see leyna history)")
	c.Flags().BoolVarP(&yes, "yes", "y", false, "non-interactive confirmation for development environments")
	a.addJSON(c)
	return c
}

func (a *app) adoptCmd() *cobra.Command {
	var env, version string
	c := &cobra.Command{
		Use:   "adopt --version ID",
		Short: "Publish an existing, enabled provider version of a preexisting secret after validating it",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if version == "" {
				return errs.New(errs.Usage, "--version is required")
			}
			ctx := cmd.Context()
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			m, snap, err := ws.ReadSnapshot(ctx, t)
			if err != nil {
				return err
			}
			ad, ok := m.(provider.Adopter)
			if !ok || !m.Capabilities().Adopt {
				return errs.New(errs.Unsupported, "this provider cannot adopt existing versions")
			}
			b, err := ws.ReadVersion(ctx, t, version)
			if err != nil {
				return err
			}
			plan, err := core.NewPlan(t, m, snap, b)
			if err != nil {
				return err
			}
			a.printPlan(plan, writeOpts{what: "adopt version " + version})
			if t.Production {
				err = core.AuthorizeProd(t, core.ActWrite, a.prompt, "adopt version "+version)
			} else {
				err = a.prompt.ConfirmTyped("Type "+t.Label()+" to publish version "+version, t.Label())
			}
			if err != nil {
				return err
			}
			h, err := ad.Adopt(ctx, t.Ref, snap.Head, version)
			if err != nil {
				return err
			}
			a.notice("Published %s revision %s.", t.Label(), h.Version)
			return nil
		},
	}
	envFlag(c, &env)
	c.Flags().StringVar(&version, "version", "", "existing provider version to publish")
	return c
}
