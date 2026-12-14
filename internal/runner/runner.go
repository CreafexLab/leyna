// Package runner launches a child program with a validated bundle merged into
// its environment. It never uses a shell: the argument vector is executed
// directly (via execve(2) on Unix, or direct process spawn on Windows).
package runner

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// ExitError carries a child process's exit code on platforms without execve(2).
type ExitError struct {
	Code int
}

func (e *ExitError) Error() string { return fmt.Sprintf("child exited with status %d", e.Code) }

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

// Resolve finds argv[0] without a shell: names containing a path separator
// are used as-is, otherwise PATH (from the inherited environment, not the
// bundle) is searched.
func Resolve(argv0 string) (string, error) {
	if argv0 == "" {
		return "", errs.New(errs.Usage, "no command given after --")
	}
	hasSep := strings.Contains(argv0, "/") || (runtime.GOOS == "windows" && strings.Contains(argv0, `\`))
	if hasSep {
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

// Exec runs argv with env. On Unix it replaces the current process via execve(2)
// and only returns on error. On Windows it spawns the child directly, waits for
// it, and returns an *ExitError if the child exited nonzero.
func Exec(argv []string, env []string) error {
	if len(argv) == 0 {
		return errs.New(errs.Usage, "no command given after --").WithHint("usage: leyna run -- COMMAND [ARGS...]")
	}
	path, err := Resolve(argv[0])
	if err != nil {
		return err
	}
	return execProcess(path, argv, env)
}
