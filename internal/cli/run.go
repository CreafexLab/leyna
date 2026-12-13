package cli

import (
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/runner"
)

func commandAfterDash(cmd *cobra.Command, args []string) ([]string, error) {
	at := cmd.ArgsLenAtDash()
	if at < 0 || at != 0 {
		return nil, errs.New(errs.Usage, "put the command after --").WithHint("usage: leyna " + cmd.Name() + " -- COMMAND [ARGS...]")
	}
	if len(args) == 0 {
		return nil, errs.New(errs.Usage, "no command given after --")
	}
	return args, nil
}

func (a *app) runCmd() *cobra.Command {
	var env string
	var keepCreds bool
	c := &cobra.Command{
		Use:   "run [--env ENV] -- COMMAND [ARGS...]",
		Short: "Fetch the published bundle and execute COMMAND directly (no shell) with it in the environment",
		Long: `Fetches the published bundle at launch, validates it, then replaces this process with COMMAND
via execve(2). There is no shell: arguments are passed verbatim and values are never evaluated.
Signals, working directory, stdio and exit status are the child's own. Inherited cloud credential
variables are stripped unless --keep-provider-env is given.`,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			argv, err := commandAfterDash(cmd, args)
			if err != nil {
				return err
			}
			if _, err := runner.Resolve(argv[0]); err != nil {
				return err
			}
			ws, t, err := a.target(env)
			if err != nil {
				return err
			}
			if err := core.AuthorizeProd(t, core.ActRun, a.prompt, "command: "+quoteArgv(argv)); err != nil {
				return err
			}
			s, err := ws.ReadPublished(cmd.Context(), t)
			if err != nil {
				return err
			}
			if err := t.Policy.Check(s.Bundle); err != nil {
				return err
			}
			a.prompt.Close()
			return runner.Exec(argv, runner.Env(s.Bundle, runner.Options{KeepProviderCredentials: keepCreds}))
		},
	}
	envFlag(c, &env)
	c.Flags().BoolVar(&keepCreds, "keep-provider-env", false, "keep inherited cloud credential variables (trusted workloads only)")
	return c
}

// quoteArgv renders argv for display only.
func quoteArgv(argv []string) string {
	parts := make([]string, len(argv))
	for i, s := range argv {
		if s == "" || strings.ContainsAny(s, " \t\n\"'\\$`") {
			parts[i] = "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
		} else {
			parts[i] = s
		}
	}
	out := strings.Join(parts, " ")
	if len(out) > 200 {
		out = out[:200] + "…"
	}
	return out
}

func (a *app) execFileCmd() *cobra.Command {
	var required, allow []string
	var wait time.Duration
	c := &cobra.Command{
		Use:   "exec-file BUNDLE.json -- COMMAND [ARGS...]",
		Short: "Container launcher: load a local bundle file, validate it and exec COMMAND (no network, no shell)",
		Long: `Restricted mode for distroless containers. Loads a JSON bundle written by the host daemon,
validates it strictly and replaces this process with COMMAND. It needs no network, cloud
credentials, shell or configuration. A missing or invalid bundle fails closed (exit 78).`,
		Args:                  cobra.ArbitraryArgs,
		DisableFlagsInUseLine: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			at := cmd.ArgsLenAtDash()
			if at != 1 || len(args) < 2 {
				return errs.New(errs.Usage, "usage: leyna exec-file BUNDLE.json -- COMMAND [ARGS...]")
			}
			path, argv := args[0], args[1:]
			if err := bundle.ValidateAllowList(allow); err != nil {
				return err
			}
			b, err := loadBundleFile(path, wait)
			if err != nil {
				return exitWith(78, err)
			}
			pol := bundle.Policy{Required: required, AllowCredentialNames: allow}
			if err := pol.Check(b); err != nil {
				return exitWith(78, err)
			}
			env := bundle.MergeEnv(os.Environ(), b, func(n string) bool { return strings.HasPrefix(n, "LEYNA_") })
			return runner.Exec(argv, env)
		},
	}
	c.Flags().StringSliceVar(&required, "required", nil, "names that must be present and nonempty")
	c.Flags().StringSliceVar(&allow, "allow-credential-name", nil, "credential-routing names this image explicitly permits")
	c.Flags().DurationVar(&wait, "wait", 0, "wait up to this long for the bundle file to appear (e.g. 30s)")
	return c
}

func loadBundleFile(path string, wait time.Duration) (bundle.Bundle, error) {
	deadline := time.Now().Add(wait)
	for {
		fi, err := os.Stat(path)
		if err == nil {
			if !fi.Mode().IsRegular() {
				return bundle.Bundle{}, errs.New(errs.Validation, "the bundle path is not a regular file")
			}
			data, err := readLimited(path, bundle.DefaultMaxBytes)
			if err != nil {
				return bundle.Bundle{}, errs.New(errs.Validation, "the bundle file cannot be read")
			}
			return bundle.ParseJSON(data, bundle.DefaultMaxBytes)
		}
		if time.Now().After(deadline) {
			return bundle.Bundle{}, errs.New(errs.NotPublished, "the bundle file is absent; refusing to start without it").
				WithHint("the host daemon has not written it yet; the container restart policy will retry")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func exitWith(code int, err error) error { return &exitError{code, err} }
