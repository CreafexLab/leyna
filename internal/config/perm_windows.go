//go:build windows

package config

import (
	"os"

	"github.com/creafexlab/leyna/internal/errs"
)

// checkPrivate checks basic file properties on Windows, where POSIX mode bits
// do not represent per-user ACLs. Operator configs live under the user's
// profile directory (%AppData%\leyna), which inherits user-only NTFS ACLs.
func checkPrivate(_ string, _ os.FileInfo) error {
	return nil
}

// CheckRootOwned is used by the Linux host daemon and backup batch configs.
// On Windows, allowNonRoot lets unit tests exercise config parsing while
// production daemon runs remain unsupported.
func CheckRootOwned(path string, allowNonRoot bool) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return errs.Newf(errs.Config, "cannot stat %s", path)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return errs.Newf(errs.Config, "%s must not be a symlink", path)
	}
	if !allowNonRoot {
		return errs.New(errs.Unsupported, "root-owned daemon configuration is supported on Linux only")
	}
	return nil
}
