//go:build unix

package backup

import (
	"os"

	"github.com/creafexlab/leyna/internal/errs"
)

func checkIdentityPerm(fi os.FileInfo) error {
	if fi.Mode().Perm()&0o077 != 0 {
		return errs.New(errs.Usage, "the identity file is readable by group or others").WithHint("chmod 600 the identity file")
	}
	return nil
}
