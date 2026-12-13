//go:build unix

package fake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"

	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

func (s *Store) withFile(ref provider.Ref, create bool, fn func(sec *secret) (bool, error)) error {
	p := s.path(ref)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return errs.New(errs.Unavailable, "fake store is unavailable")
	}
	lock, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return errs.New(errs.Unavailable, "fake store is unavailable")
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return errs.New(errs.Unavailable, "fake store lock failed")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	sec := &secret{}
	data, err := os.ReadFile(p)
	switch {
	case os.IsNotExist(err):
		if !create {
			return errs.Newf(errs.NotFound, "secret %s does not exist", ref.Secret)
		}
		sec = &secret{Etag: newEtag(), Aliases: map[string]string{}}
	case err != nil:
		return errs.New(errs.Unavailable, "fake store is unavailable")
	default:
		if err := json.Unmarshal(data, sec); err != nil {
			return errs.New(errs.Internal, "fake store file is corrupt")
		}
		if sec.Aliases == nil {
			sec.Aliases = map[string]string{}
		}
	}
	changed, ferr := fn(sec)
	if (changed || create) && ferr == nil {
		out, err := encode(sec)
		if err != nil {
			return errs.New(errs.Internal, "fake store encode failed")
		}
		tmp := p + ".tmp"
		if err := os.WriteFile(tmp, out, 0o600); err != nil {
			return errs.New(errs.Unavailable, "fake store write failed")
		}
		if err := os.Rename(tmp, p); err != nil {
			return errs.New(errs.Unavailable, "fake store write failed")
		}
	}
	return ferr
}
