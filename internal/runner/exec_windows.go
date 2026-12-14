//go:build windows

package runner

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"

	"github.com/creafexlab/leyna/internal/errs"
)

func execProcess(path string, argv, env []string) error {
	cmd := exec.Command(path, argv[1:]...)
	cmd.Env = env
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	// Console Ctrl-C events are delivered to the child process directly; keep
	// the wrapper alive until the child exits so its status is preserved.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt)
	defer signal.Stop(sigCh)

	if err := cmd.Start(); err != nil {
		return errs.Newf(errs.Usage, "cannot execute %q", argv[0])
	}
	err := cmd.Wait()
	if err == nil {
		return nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return &ExitError{Code: ee.ExitCode()}
	}
	return errs.Newf(errs.Usage, "cannot execute %q", argv[0])
}
