//go:build unix

package runner

import (
	"syscall"

	"github.com/creafexlab/leyna/internal/errs"
)

func execProcess(path string, argv, env []string) error {
	if err := syscall.Exec(path, argv, env); err != nil {
		return errs.Newf(errs.Usage, "cannot execute %q", argv[0])
	}
	return nil
}
