//go:build unix

package daemon

import (
	"os"
	"syscall"
)

func statIno(fi os.FileInfo) uint64 {
	if fi == nil {
		return 0
	}
	return uint64(fi.Sys().(*syscall.Stat_t).Ino)
}
