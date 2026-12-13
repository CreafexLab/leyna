//go:build unix

package config

import (
	"os"
	"syscall"

	"github.com/creafexlab/leyna/internal/errs"
)

// checkPrivate requires a file owned by the current user and not writable by
// group or others.
func checkPrivate(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(st.Uid) != os.Geteuid() {
		return errs.Newf(errs.Config, "%s is not owned by the current user", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errs.Newf(errs.Config, "%s is writable by group or others", path).WithHint("chmod 600 " + path)
	}
	return nil
}

// CheckRootOwned requires a root-owned file or directory that is not
// writable by group or others. allowNonRoot relaxes the owner check for
// tests and demos (never in production units).
func CheckRootOwned(path string, allowNonRoot bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return errs.Newf(errs.Config, "cannot stat %s", path)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errs.Newf(errs.Config, "%s must not be a symlink", path)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errs.Newf(errs.Config, "cannot determine owner of %s", path)
	}
	if st.Uid != 0 && !(allowNonRoot && int(st.Uid) == os.Geteuid()) {
		return errs.Newf(errs.Config, "%s must be owned by root", path)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errs.Newf(errs.Config, "%s must not be writable by group or others", path)
	}
	return nil
}
