//go:build unix

package daemon

import (
	"os"
	"syscall"

	"github.com/creafexlab/leyna/internal/errs"
)

func checkOwner(path string, fi os.FileInfo, allowNonRoot bool) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errs.Newf(errs.Config, "cannot determine the owner of %s", path)
	}
	if int(st.Uid) != os.Geteuid() {
		return errs.Newf(errs.Config, "%s is not owned by the daemon user", path)
	}
	if !allowNonRoot && st.Uid != 0 {
		return errs.Newf(errs.Config, "%s must be owned by root", path)
	}
	return nil
}
