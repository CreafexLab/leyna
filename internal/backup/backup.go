// Package backup writes and reads portable encrypted archives of one
// published bundle, using age. Plaintext is never staged on disk: the archive
// is built in memory and streamed into the age writer. Decryption is
// cloud-independent.
package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/errs"
)

// Format identifies Leyna archives.
const Format = "leyna-backup"

// MaxArchiveBytes bounds an encrypted archive.
const MaxArchiveBytes = 1 << 20

// Archive is the plaintext archive structure (only ever held in memory).
type Archive struct {
	Format        string          `json:"format"`
	Version       int             `json:"version"`
	Project       string          `json:"project"`
	Environment   string          `json:"environment"`
	Provider      string          `json:"provider"`
	Resource      string          `json:"resource"`
	SourceVersion string          `json:"sourceVersion"`
	CreatedAt     time.Time       `json:"createdAt"`
	Bundle        json.RawMessage `json:"bundle"`
}

// Meta is the nonsecret description of an archive.
type Meta struct {
	Project       string    `json:"project"`
	Environment   string    `json:"environment"`
	Provider      string    `json:"provider"`
	Resource      string    `json:"resource"`
	SourceVersion string    `json:"sourceVersion"`
	CreatedAt     time.Time `json:"createdAt"`
	Names         []string  `json:"names"`
}

// ParseRecipients parses age public recipients (one per entry).
func ParseRecipients(lines []string) ([]age.Recipient, error) {
	if len(lines) == 0 {
		return nil, errs.New(errs.Config, "no backup recipients configured").
			WithHint("add backup.recipients (age public keys) to the operator configuration")
	}
	var out []age.Recipient
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(strings.ToUpper(l), "AGE-SECRET-KEY") {
			return nil, errs.New(errs.Config, "a backup recipient looks like a private identity; configure public recipients only")
		}
		rs, err := age.ParseRecipients(strings.NewReader(l))
		if err != nil || len(rs) != 1 {
			return nil, errs.New(errs.Config, "invalid age recipient in backup configuration")
		}
		out = append(out, rs[0])
	}
	return out, nil
}

// Encode builds the plaintext archive bytes (in memory only).
func Encode(m Meta, sourceVersion string, b bundle.Bundle) []byte {
	a := Archive{Format: Format, Version: 1, Project: m.Project, Environment: m.Environment, Provider: m.Provider,
		Resource: m.Resource, SourceVersion: sourceVersion, CreatedAt: m.CreatedAt.UTC(), Bundle: b.Marshal()}
	out, _ := json.Marshal(a)
	return out
}

// Write encrypts plaintext to path atomically. It refuses to overwrite an
// existing file unless force is set.
func Write(path string, recipients []age.Recipient, plaintext []byte, force bool) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return errs.New(errs.Usage, "invalid output path")
	}
	if !force {
		if _, err := os.Lstat(abs); err == nil {
			return errs.Newf(errs.Usage, "%s already exists; refusing to overwrite", abs).WithHint("choose another path or pass --force")
		}
	}
	dir := filepath.Dir(abs)
	f, err := os.CreateTemp(dir, ".leyna-backup-*")
	if err != nil {
		return errs.Newf(errs.Usage, "cannot create a file in %s", dir)
	}
	tmp := f.Name()
	done := false
	defer func() {
		if !done {
			f.Close()
			os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		return errs.New(errs.Internal, "cannot set archive permissions")
	}
	w, err := age.Encrypt(f, recipients...)
	if err != nil {
		return errs.New(errs.Config, "cannot encrypt to the configured recipients")
	}
	if _, err := w.Write(plaintext); err != nil {
		return errs.New(errs.Internal, "cannot write the archive")
	}
	if err := w.Close(); err != nil {
		return errs.New(errs.Internal, "cannot finish the archive")
	}
	if err := f.Sync(); err != nil {
		return errs.New(errs.Internal, "cannot sync the archive")
	}
	if err := f.Close(); err != nil {
		return errs.New(errs.Internal, "cannot close the archive")
	}
	if force {
		err = os.Rename(tmp, abs)
	} else {
		// link(2) fails if the destination exists: atomic no-overwrite.
		if err = os.Link(tmp, abs); err == nil {
			os.Remove(tmp)
		}
	}
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return errs.Newf(errs.Usage, "%s already exists; refusing to overwrite", abs)
		}
		return errs.Newf(errs.Internal, "cannot place the archive at %s", abs)
	}
	done = true
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
	return nil
}

// LoadIdentities reads age identities from a protected file.
func LoadIdentities(path string) ([]age.Identity, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, errs.New(errs.Usage, "cannot read the identity file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, errs.New(errs.Usage, "the identity file is readable by group or others").WithHint("chmod 600 the identity file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errs.New(errs.Usage, "cannot read the identity file")
	}
	return ParseIdentities(data)
}

// ParseIdentities parses age identities from memory.
func ParseIdentities(data []byte) ([]age.Identity, error) {
	ids, err := age.ParseIdentities(bytes.NewReader(data))
	if err != nil || len(ids) == 0 {
		return nil, errs.New(errs.Usage, "no valid age identity found")
	}
	return ids, nil
}

// Read decrypts and fully validates an archive before returning anything.
// Malformed input or a wrong key yields an error and no partial data.
func Read(path string, ids []age.Identity) (Meta, bundle.Bundle, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Usage, "cannot open the archive")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > MaxArchiveBytes {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archive is not a regular file of acceptable size")
	}
	r, err := age.Decrypt(f, ids...)
	if err != nil {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "cannot decrypt the archive: wrong identity or corrupted file")
	}
	plain, err := io.ReadAll(io.LimitReader(r, MaxArchiveBytes+1))
	if err != nil {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archive failed authentication (truncated or modified)")
	}
	if len(plain) > MaxArchiveBytes {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archive is too large")
	}
	return Decode(plain)
}

// Decode validates plaintext archive bytes.
func Decode(plain []byte) (Meta, bundle.Bundle, string, error) {
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.DisallowUnknownFields()
	var a Archive
	if err := dec.Decode(&a); err != nil || dec.More() {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archive contents are malformed")
	}
	if a.Format != Format || a.Version != 1 {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "unsupported archive format or version")
	}
	if a.Project == "" || a.Environment == "" || len(a.Bundle) == 0 {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archive is missing required fields")
	}
	b, err := bundle.ParseJSON(a.Bundle, bundle.DefaultMaxBytes)
	if err != nil {
		return Meta{}, bundle.Bundle{}, "", errs.New(errs.Validation, "the archived bundle is invalid")
	}
	m := Meta{Project: a.Project, Environment: a.Environment, Provider: a.Provider, Resource: a.Resource,
		SourceVersion: a.SourceVersion, CreatedAt: a.CreatedAt, Names: b.Names()}
	return m, b, a.SourceVersion, nil
}
