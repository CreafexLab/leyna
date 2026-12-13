package cli

import (
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/daemon"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/mcpserver"
	"github.com/creafexlab/leyna/internal/ui"
)

func (a *app) uiCmd() *cobra.Command {
	var noBrowser bool
	var env string
	c := &cobra.Command{
		Use:   "ui",
		Short: "Open the local web UI (loopback only, uses your cloud identity)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, err := a.workspace(false)
			if err != nil {
				return err
			}
			project := ""
			if ws.Repo != nil {
				project = ws.Repo.Project
			}
			return ui.Serve(cmd.Context(), ui.Options{Workspace: ws, Project: project, Env: env, OpenBrowser: !noBrowser, Log: a.stderr})
		},
	}
	c.Flags().BoolVar(&noBrowser, "no-browser", false, "print the one-time URL instead of opening a browser")
	c.Flags().StringVar(&env, "env", "", "environment to open (default: dev, or first non-production environment)")
	return c
}

func (a *app) editCmd() *cobra.Command {
	var env string
	var noBrowser bool
	c := &cobra.Command{
		Use:   "edit [--env ENV]",
		Short: "Open the local web UI on the selected environment (terminal-only: use set, unset, import)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			return ui.Serve(cmd.Context(), ui.Options{Workspace: ws, Project: t.Project, Env: t.Env, OpenBrowser: !noBrowser, Log: a.stderr})
		},
	}
	envFlag(c, &env)
	c.Flags().BoolVar(&noBrowser, "no-browser", false, "print the one-time URL instead of opening a browser")
	return c
}

func (a *app) mcpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run the stdio MCP server (names and metadata only; operator allowlist; prod denied by default)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			op, err := config.LoadOperator()
			if err != nil {
				return err
			}
			return mcpserver.Run(cmd.Context(), op)
		},
	}
}

func (a *app) daemonCmd() *cobra.Command {
	var cfgPath string
	var allowNonRoot, allowDisk, once bool
	c := &cobra.Command{
		Use:   "daemon --config /etc/leyna/daemon.yaml",
		Short: "Run the Linux host daemon that delivers published bundles to runtime directories",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.LoadDaemon(cfgPath, allowNonRoot)
			if err != nil {
				return err
			}
			cfg.AllowDiskRuntime = allowDisk
			return daemon.Run(cmd.Context(), cfg, daemon.Options{Once: once, Log: a.stderr})
		},
	}
	c.Flags().StringVar(&cfgPath, "config", "/etc/leyna/daemon.yaml", "root-owned daemon configuration")
	c.Flags().BoolVar(&allowNonRoot, "allow-non-root-config", false, "accept files owned by the current user (tests and demos only)")
	c.Flags().BoolVar(&allowDisk, "allow-disk-runtime", false, "allow a runtime root that is not memory-backed (tests and demos only)")
	c.Flags().BoolVar(&once, "once", false, "reconcile every binding once and exit")
	return c
}

func (a *app) statusCmd() *cobra.Command {
	var socket string
	c := &cobra.Command{
		Use:   "status",
		Short: "Show local daemon state per binding (via the permission-restricted socket)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			st, err := daemon.QueryStatus(cmd.Context(), socket)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.printJSON(st)
			}
			tw := tabwriter.NewWriter(a.stdout, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "BINDING\tSTATE\tDESIRED\tWRITTEN\tHEALTHY\tFAILED\tLAST POLL\tERROR")
			for _, b := range st.Bindings {
				last := "-"
				if !b.LastPoll.IsZero() {
					last = time.Since(b.LastPoll).Round(time.Second).String() + " ago"
				}
				e := ""
				if b.Error != nil {
					e = string(b.Error.Category) + ": " + b.Error.Message
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", b.ID, b.Phase, dash(b.Desired), dash(b.Written), dash(b.LastHealthy), dash(b.FailedRevision), last, e)
			}
			return tw.Flush()
		},
	}
	c.Flags().StringVar(&socket, "socket", config.DefaultSocket, "daemon status socket")
	a.addJSON(c)
	return c
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (a *app) retryCmd() *cobra.Command {
	var socket, binding string
	c := &cobra.Command{
		Use:   "retry --binding ID",
		Short: "Clear the failure hold on one configured binding",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !config.ValidBindingID(binding) {
				return errs.New(errs.Usage, "--binding must be a configured binding ID")
			}
			if err := daemon.RequestRetry(cmd.Context(), socket, binding); err != nil {
				return err
			}
			a.notice("Cleared the failure hold on %s; the daemon will reconcile it now.", binding)
			return nil
		},
	}
	c.Flags().StringVar(&socket, "socket", config.DefaultSocket, "daemon status socket")
	c.Flags().StringVar(&binding, "binding", "", "binding ID from the daemon configuration")
	return c
}
