//go:build windows

package backup

import "os"

// Windows does not use POSIX 0600 mode bits; private identity files should be
// protected with user-only NTFS ACLs.
func checkIdentityPerm(_ os.FileInfo) error { return nil }
