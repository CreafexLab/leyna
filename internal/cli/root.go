// Package cli implements the leyna command-line interface.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/runner"
	"github.com/creafexlab/leyna/internal/term"
)

// Version is set at build time.
var Version = "dev"

type app struct {
	configPath     string
	nonInteractive bool
	jsonOut        bool

	stdout io.Writer
	stderr io.Writer
	prompt *term.TTY
}

// Main runs the CLI and returns the process exit code.
func Main(args []string) int {
	a := &app{stdout: os.Stdout, stderr: os.Stderr}
	a.prompt = term.New()
	defer a.prompt.Close()
	root := a.rootCmd()
	root.SetArgs(args)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	var ce *runner.ExitError
	if errors.As(err, &ce) {
		return ce.Code
	}
	return a.fail(err)
}

func (a *app) fail(err error) int {
	code := 0
	var xe *exitError
	if errors.As(err, &xe) {
		code = xe.code
	}
	e := a.classify(err)
	if os.Getenv("LEYNA_DEBUG_ERRORS") == "1" {
		fmt.Fprintf(a.stderr, "debug: %T %v\n", err, err)
	}
	if a.jsonOut {
		enc := json.NewEncoder(a.stderr)
		_ = enc.Encode(map[string]any{"error": e})
	} else {
		fmt.Fprintf(a.stderr, "leyna: %s: %s\n", e.Category, e.Message)
		if len(e.Names) > 0 {
			fmt.Fprintf(a.stderr, "  names: %s\n", strings.Join(e.Names, ", "))
		}
		if e.Remediation != "" {
			fmt.Fprintf(a.stderr, "  hint:  %s\n", e.Remediation)
		}
	}
	if code != 0 {
		return code
	}
	return e.Category.ExitCode()
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:           "leyna",
		Short:         "Versioned application secrets without plaintext files",
		Long:          "Leyna fetches a published, versioned JSON bundle from your cloud secret store and delivers it to\nprocesses, a local web UI, production hosts and distroless containers.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       Version,
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			a.prompt.Disabled = a.nonInteractive
		},
	}
	root.PersistentFlags().StringVar(&a.configPath, "config", "", "path to leyna.yaml (default: search upward to the Git root)")
	root.PersistentFlags().BoolVar(&a.nonInteractive, "non-interactive", false, "never prompt; fail closed where confirmation is required")
	root.CompletionOptions.HiddenDefaultCmd = true
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return errs.New(errs.Usage, err.Error())
	})

	root.AddCommand(
		a.initCmd(), a.doctorCmd(), a.runCmd(), a.listCmd(), a.checkCmd(),
		a.setCmd(), a.unsetCmd(), a.editCmd(), a.importCmd(), a.diffCmd(),
		a.historyCmd(), a.restoreCmd(), a.adoptCmd(), a.uiCmd(), a.mcpCmd(),
		a.daemonCmd(), a.statusCmd(), a.retryCmd(), a.backupCmd(), a.execFileCmd(), a.fakeCmd(),
	)
	return root
}

func (a *app) addJSON(c *cobra.Command) {
	c.Flags().BoolVar(&a.jsonOut, "json", false, "write a machine-readable report to stdout")
}

func (a *app) printJSON(v any) error {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (a *app) notice(format string, args ...any) {
	fmt.Fprintf(a.stderr, format+"\n", args...)
}

// workspace loads operator configuration and, when needed, the repository
// configuration, verifying trust.
func (a *app) workspace(needRepo bool) (*core.Workspace, error) {
	op, err := config.LoadOperator()
	if err != nil {
		return nil, err
	}
	var repo *config.Repo
	path := a.configPath
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, errs.New(errs.Config, "cannot determine the working directory")
		}
		p, ferr := config.FindRepo(wd)
		if ferr != nil {
			if needRepo {
				return nil, ferr
			}
		} else {
			path = p
		}
	}
	if path != "" {
		repo, err = config.LoadRepo(path)
		if err != nil {
			return nil, err
		}
	}
	ws := core.NewWorkspace(op, repo)
	if repo != nil {
		if err := ws.EnsureTrusted(a.prompt); err != nil {
			return nil, err
		}
	}
	return ws, nil
}

func (a *app) target(env string) (*core.Workspace, core.Target, error) {
	ws, err := a.workspace(true)
	if err != nil {
		return nil, core.Target{}, err
	}
	t, err := ws.RepoTarget(env)
	return ws, t, err
}

func envFlag(c *cobra.Command, p *string) {
	c.Flags().StringVar(p, "env", core.DefaultEnv, "environment (dev by default; prod requires explicit selection)")
}

// classify sanitizes errors. Command-line parsing errors from the CLI
// framework become usage errors; their text is replaced when it could echo a
// user-supplied argument.
func (a *app) classify(err error) *errs.Error {
	var e *errs.Error
	if errors.As(err, &e) {
		return e
	}
	var xe *exitError
	if errors.As(err, &xe) {
		return errs.Sanitize(xe.err)
	}
	msg := err.Error()
	switch {
	case strings.HasPrefix(msg, "unknown command"):
		return errs.New(errs.Usage, "unknown command").WithHint("run leyna --help")
	case strings.Contains(msg, "arg(s)") || strings.HasPrefix(msg, "requires at least"):
		return errs.New(errs.Usage, msg)
	}
	return errs.Sanitize(err)
}
