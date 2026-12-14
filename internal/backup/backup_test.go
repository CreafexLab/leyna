package backup

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/creafexlab/leyna/internal/bundle"
)

const canary = "LEYNA_CANARY_7c3f1a9e2b"

func setup(t *testing.T) (*age.X25519Identity, []age.Recipient, bundle.Bundle) {
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	rs, err := ParseRecipients([]string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	return id, rs, bundle.MustFromMap(map[string]string{"DATABASE_URL": canary, "MULTI": "a\nb $X"})
}

func TestRoundTripAndCiphertextHasNoPlaintext(t *testing.T) {
	id, rs, b := setup(t)
	out := filepath.Join(t.TempDir(), "x.age")
	plain := Encode(Meta{Project: "p", Environment: "dev", Provider: "gcp", Resource: "gcp:projects/x/secrets/y", CreatedAt: time.Now()}, "12", b)
	if err := Write(out, rs, plain, false); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(out)
	if bytes.Contains(data, []byte(canary)) || bytes.Contains(data, []byte("DATABASE_URL")) {
		t.Fatal("ciphertext contains plaintext")
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(out)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("archive mode %v", fi.Mode().Perm())
		}
	}
	m, got, ver, err := Read(out, []age.Identity{id})
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(b) || ver != "12" || m.Project != "p" || m.Environment != "dev" {
		t.Fatal("round trip mismatch")
	}
	// No temporary plaintext or ciphertext left behind.
	ents, _ := os.ReadDir(filepath.Dir(out))
	if len(ents) != 1 {
		t.Fatalf("stray files: %v", ents)
	}
}

func TestRefusesOverwriteWrongKeyAndTampering(t *testing.T) {
	_, rs, b := setup(t)
	out := filepath.Join(t.TempDir(), "x.age")
	plain := Encode(Meta{Project: "p", Environment: "dev", CreatedAt: time.Now()}, "1", b)
	if err := Write(out, rs, plain, false); err != nil {
		t.Fatal(err)
	}
	if err := Write(out, rs, plain, false); err == nil {
		t.Fatal("overwrote an existing archive")
	}
	other, _ := age.GenerateX25519Identity()
	if _, _, _, err := Read(out, []age.Identity{other}); err == nil {
		t.Fatal("decrypted with the wrong identity")
	}
	data, _ := os.ReadFile(out)
	data[len(data)-5] ^= 0xff
	bad := filepath.Join(t.TempDir(), "bad.age")
	os.WriteFile(bad, data, 0o600)
	id, _ := age.GenerateX25519Identity()
	_ = id
	if _, _, _, err := Read(bad, []age.Identity{other}); err == nil {
		t.Fatal("tampered archive accepted")
	}
}

func TestTamperedWithRightKey(t *testing.T) {
	id, rs, b := setup(t)
	out := filepath.Join(t.TempDir(), "x.age")
	Write(out, rs, Encode(Meta{Project: "p", Environment: "dev", CreatedAt: time.Now()}, "1", b), false)
	data, _ := os.ReadFile(out)
	data[len(data)-3] ^= 0x01
	os.WriteFile(out, data, 0o600)
	if _, _, _, err := Read(out, []age.Identity{id}); err == nil {
		t.Fatal("modified ciphertext passed authentication")
	}
}

func TestRecipientsRejectPrivateKeys(t *testing.T) {
	id, _ := age.GenerateX25519Identity()
	if _, err := ParseRecipients([]string{id.String()}); err == nil {
		t.Fatal("private identity accepted as a recipient")
	}
	if _, err := ParseRecipients(nil); err == nil {
		t.Fatal("empty recipients accepted")
	}
}

func TestIdentityFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX 0600 mode bits do not apply on Windows")
	}
	id, _ := age.GenerateX25519Identity()
	p := filepath.Join(t.TempDir(), "id.txt")
	os.WriteFile(p, []byte(id.String()+"\n"), 0o644)
	os.Chmod(p, 0o644)
	if _, err := LoadIdentities(p); err == nil {
		t.Fatal("group-readable identity file accepted")
	}
	os.Chmod(p, 0o600)
	if _, err := LoadIdentities(p); err != nil {
		t.Fatal(err)
	}
}

func TestDecodeRejectsMalformed(t *testing.T) {
	for _, in := range []string{`{}`, `{"format":"leyna-backup","version":2}`, `{"format":"leyna-backup","version":1,"project":"p","environment":"dev","bundle":{"A":1}}`, `{"format":"leyna-backup","version":1,"project":"p","environment":"dev","bundle":{},"extra":1}`} {
		if _, _, _, err := Decode([]byte(in)); err == nil {
			t.Errorf("accepted %s", in)
		}
	}
}
