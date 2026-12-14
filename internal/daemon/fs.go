//go:build unix

package daemon

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// BundleFile is the runtime file name inside a binding directory.
const BundleFile = "bundle.json"

// runtimeDir manages one binding's private runtime directory. All file
// operations are relative to an O_NOFOLLOW directory descriptor, so symlinks
// planted in the directory cannot redirect writes.
type runtimeDir struct {
	path         string
	gid          int
	allowNonRoot bool
}

// prepareRoot verifies the runtime root: an existing, non-symlink directory
// owned by the daemon user, not writable by others, memory-backed unless
// allowDisk is set.
func prepareRoot(root string, allowDisk, allowNonRoot bool) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return errs.Newf(errs.Config, "cannot create runtime root %s", root)
	}
	fi, err := os.Lstat(root)
	if err != nil || !fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
		return errs.Newf(errs.Config, "runtime root %s must be a real directory", root)
	}
	if err := checkOwner(root, fi, allowNonRoot); err != nil {
		return err
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errs.Newf(errs.Config, "runtime root %s must not be writable by group or others", root)
	}
	if !allowDisk {
		mem, err := isMemoryFS(root)
		if err != nil || !mem {
			return errs.Newf(errs.Config, "runtime root %s is not memory-backed (tmpfs)", root).
				WithHint("use /run (tmpfs) or mount a tmpfs; plaintext must not persist on disk")
		}
	}
	return nil
}

// prepare creates or repairs the binding directory in place (preserving its
// inode across daemon restarts) with mode 0750 and the reader group.
func (d *runtimeDir) prepare() error {
	fi, err := os.Lstat(d.path)
	switch {
	case os.IsNotExist(err):
		if err := unix.Mkdir(d.path, 0o750); err != nil {
			return errs.Newf(errs.Config, "cannot create %s", d.path)
		}
		fi, err = os.Lstat(d.path)
		if err != nil {
			return errs.Newf(errs.Config, "cannot stat %s", d.path)
		}
	case err != nil:
		return errs.Newf(errs.Config, "cannot stat %s", d.path)
	}
	if fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() {
		return errs.Newf(errs.Config, "%s must be a real directory, not a symlink or file", d.path)
	}
	if err := checkOwner(d.path, fi, d.allowNonRoot); err != nil {
		return err
	}
	fd, err := d.open()
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Fchown(fd, os.Geteuid(), d.gid); err != nil && !(d.allowNonRoot && errors.Is(err, unix.EPERM)) {
		return errs.Newf(errs.Config, "cannot set group %d on %s", d.gid, d.path)
	}
	if err := unix.Fchmod(fd, 0o750); err != nil {
		return errs.Newf(errs.Config, "cannot set mode on %s", d.path)
	}
	// Remove stale temporary files from an interrupted write.
	if ents, err := os.ReadDir(d.path); err == nil {
		for _, e := range ents {
			if len(e.Name()) > 5 && e.Name()[:5] == ".tmp-" {
				_ = unix.Unlinkat(fd, e.Name(), 0)
			}
		}
	}
	return nil
}

func (d *runtimeDir) open() (int, error) {
	fd, err := unix.Open(d.path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, errs.Newf(errs.Config, "cannot open %s safely", d.path)
	}
	return fd, nil
}

// read returns the current runtime file contents, or ok=false if absent.
func (d *runtimeDir) read() (data []byte, ok bool, err error) {
	dfd, err := d.open()
	if err != nil {
		return nil, false, err
	}
	defer unix.Close(dfd)
	fd, err := unix.Openat(dfd, BundleFile, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) || errors.Is(err, unix.ELOOP) {
		// Absent, or a planted symlink: treat as absent so the next atomic
		// rename replaces the link itself without following it.
		return nil, false, nil
	}
	if err != nil {
		return nil, false, errs.New(errs.Validation, "the runtime file is not a regular file")
	}
	f := os.NewFile(uintptr(fd), BundleFile)
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return nil, false, errs.New(errs.Validation, "the runtime file is not a regular file")
	}
	data, err = io.ReadAll(io.LimitReader(f, bundle.DefaultMaxBytes+1))
	if err != nil {
		return nil, false, errs.New(errs.Unavailable, "cannot read the runtime file")
	}
	return data, true, nil
}

// digestOf hashes runtime file bytes.
func digestOf(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

// write atomically replaces bundle.json: temporary file in the same
// directory, mode 0640 owned by the daemon user and reader group, fsync,
// rename, fsync the directory.
func (d *runtimeDir) write(data []byte) error {
	dfd, err := d.open()
	if err != nil {
		return err
	}
	defer unix.Close(dfd)
	var rnd [8]byte
	_, _ = rand.Read(rnd[:])
	tmp := ".tmp-" + hex.EncodeToString(rnd[:])
	fd, err := unix.Openat(dfd, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return errs.Newf(errs.Unavailable, "cannot create a temporary file in %s", d.path)
	}
	f := os.NewFile(uintptr(fd), tmp)
	ok := false
	defer func() {
		f.Close()
		if !ok {
			_ = unix.Unlinkat(dfd, tmp, 0)
		}
	}()
	if err := unix.Fchown(fd, os.Geteuid(), d.gid); err != nil && !(d.allowNonRoot && errors.Is(err, unix.EPERM)) {
		return errs.Newf(errs.Unavailable, "cannot set the reader group on the runtime file")
	}
	if err := unix.Fchmod(fd, 0o640); err != nil {
		return errs.New(errs.Unavailable, "cannot set the runtime file mode")
	}
	if _, err := f.Write(data); err != nil {
		return errs.New(errs.Unavailable, "cannot write the runtime file")
	}
	if err := f.Sync(); err != nil {
		return errs.New(errs.Unavailable, "cannot sync the runtime file")
	}
	if err := unix.Renameat(dfd, tmp, dfd, BundleFile); err != nil {
		return errs.New(errs.Unavailable, "cannot replace the runtime file")
	}
	ok = true
	_ = unix.Fsync(dfd)
	return nil
}

// remove deletes the runtime file (used only in tests).
func (d *runtimeDir) remove() error {
	return os.Remove(filepath.Join(d.path, BundleFile))
}
