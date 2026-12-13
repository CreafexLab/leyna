// Package runner launches a child program with a validated bundle merged into
// its environment. It never uses a shell: the argument vector is executed
// directly via execve(2), which replaces the Leyna process. Signals, working
// directory, stdio and exit status are therefore the child's own.
package runner

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// Options controls environment construction.
type Options struct {
	// KeepProviderCredentials keeps inherited cloud credential variables
	// (only for trusted workloads that need them).
	KeepProviderCredentials bool
}

// Env builds the child environment from the current environment.
func Env(b bundle.Bundle, o Options) []string {
	strip := bundle.IsInheritedProviderCredential
	if o.KeepProviderCredentials {
		strip = func(n string) bool { return strings.HasPrefix(n, "LEYNA_") }
	}
	return bundle.MergeEnv(os.Environ(), b, strip)
}

// Resolve finds argv[0] like execvp without a shell: names containing a
// slash are used as-is, otherwise PATH (from the inherited environment, not
// the bundle) is searched.
func Resolve(argv0 string) (string, error) {
	if argv0 == "" {
		return "", errs.New(errs.Usage, "no command given after --")
	}
	if strings.Contains(argv0, "/") {
		p, err := filepath.Abs(argv0)
		if err != nil {
			return "", errs.New(errs.Usage, "cannot resolve the command path")
		}
		return p, nil
	}
	p, err := exec.LookPath(argv0)
	if err != nil {
		return "", errs.Newf(errs.Usage, "command %q was not found in PATH", argv0)
	}
	return p, nil
}

// Exec replaces the current process with argv. It only returns on error.
func Exec(argv []string, env []string) error {
	if len(argv) == 0 {
		return errs.New(errs.Usage, "no command given after --").WithHint("usage: leyna run -- COMMAND [ARGS...]")
	}
	path, err := Resolve(argv[0])
	if err != nil {
		return err
	}
	if err := syscall.Exec(path, argv, env); err != nil {
		return errs.Newf(errs.Usage, "cannot execute %q", argv[0])
	}
	return nil
}
