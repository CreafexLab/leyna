//go:build unix

package e2e

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/creack/pty"
)

// interact runs leyna on a pseudo-terminal and answers prompts in order.
func (w *world) interact(t *testing.T, steps [][2]string, args ...string) (int, string) {
	t.Helper()
	cmd := exec.Command(w.bin, args...)
	cmd.Dir = w.app
	cmd.Env = append(os.Environ(), "LEYNA_CONFIG_HOME="+w.cfg)
	f, err := pty.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out, all bytes.Buffer
	buf := make([]byte, 4096)
	readUntil := func(s string) bool {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if strings.Contains(out.String(), s) {
				return true
			}
			f.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, _ := f.Read(buf)
			out.Write(buf[:n])
			all.Write(buf[:n])
		}
		return false
	}
	for _, st := range steps {
		if !readUntil(st[0]) {
			t.Fatalf("prompt %q not seen; output:\n%s", st[0], out.String())
		}
		out.Reset()
		f.Write([]byte(st[1] + "\n"))
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	kill := time.After(20 * time.Second)
	for {
		select {
		case <-kill:
			cmd.Process.Kill()
			t.Fatalf("command hung; output:\n%s", all.String())
		case err := <-done:
			f.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, _ := f.Read(buf)
			all.Write(buf[:n])
			code := 0
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
			}
			return code, all.String()
		default:
			f.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, _ := f.Read(buf)
			all.Write(buf[:n])
		}
	}
}

func TestInteractiveTrustProdAndRecovery(t *testing.T) {
	w := newWorld(t)
	// Start with no trusted mapping: init asks for confirmation.
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+strconv.Quote(w.store)+"\n"), 0o600)
	code, out := w.interact(t, [][2]string{{"Trust this mapping?", "y"}}, "init")
	if code != 0 || !strings.Contains(out, "PRODUCTION") {
		t.Fatalf("init: %d %s", code, out)
	}
	if r := w.run(nil, "list"); r.code != 8 { // trusted now, nothing published
		t.Fatalf("after init: %d %s", r.code, r.stderr)
	}
	// Seed prod through the interactive gate: a plain "yes" is not enough.
	os.WriteFile(filepath.Join(w.app, "prod.env"), []byte("DATABASE_URL="+canary+"-prod\n"), 0o600)
	code, _ = w.interact(t, [][2]string{{"Type demo/prod", "yes"}}, "import", "--env", "prod", "--file", "prod.env")
	if code == 0 {
		t.Fatal("prod import accepted a plain yes")
	}
	code, out = w.interact(t, [][2]string{{"Type demo/prod", "demo/prod"}}, "import", "--env", "prod", "--file", "prod.env")
	if code != 0 || strings.Contains(out, canary) {
		t.Fatalf("prod import: %d %s", code, out)
	}
	// A prod run shows project, environment and command, and needs the typed target.
	code, out = w.interact(t, [][2]string{{"Type demo/prod", "demo/prod"}}, "run", "--env", "prod", "--", "/bin/sh", "-c", `test -n "$DATABASE_URL" && echo child-ok`)
	if code != 0 || !strings.Contains(out, "child-ok") || !strings.Contains(out, "environment: prod") || !strings.Contains(out, "command:") {
		t.Fatalf("prod run: %d %s", code, out)
	}
	// The next ordinary invocation uses dev again.
	if r := w.run(nil, "run", "--", helperBin, "exit", "0"); r.code != 8 {
		t.Fatalf("default env is not dev: %d %s", r.code, r.stderr)
	}

	// Backup prod (export gate), lose the source, recover into a new target.
	id, _ := age.GenerateX25519Identity()
	data, _ := os.ReadFile(filepath.Join(w.cfg, "config.yaml"))
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), append(data, []byte("backup:\n  recipients: ["+id.Recipient().String()+"]\n")...), 0o600)
	arch := filepath.Join(w.dir, "prod.age")
	code, out = w.interact(t, [][2]string{{"Type demo/prod", "demo/prod"}}, "backup", "create", "--env", "prod", "--out", arch)
	if code != 0 {
		t.Fatalf("prod export: %d %s", code, out)
	}
	w.run(nil, "fake-provision", "--store", w.store, "--project", "demo-ns", "--deny", "demo-prod")
	// Point dev at the empty replacement secret and re-trust it.
	y, _ := os.ReadFile(filepath.Join(w.app, "leyna.yaml"))
	os.WriteFile(filepath.Join(w.app, "leyna.yaml"), bytes.Replace(y, []byte("secret: demo-dev"), []byte("secret: demo-restored"), 1), 0o644)
	if code, out := w.interact(t, [][2]string{{"Trust this mapping?", "y"}}, "init"); code != 0 {
		t.Fatalf("re-trust: %d %s", code, out)
	}
	idFile := filepath.Join(w.dir, "id.txt")
	os.WriteFile(idFile, []byte(id.String()+"\n"), 0o600)
	code, out = w.interact(t, [][2]string{{"Type demo/dev", "demo/dev"}}, "backup", "restore", "--in", arch, "--identity", idFile, "--env", "dev")
	if code != 0 || !strings.Contains(out, "target differs") || strings.Contains(out, canary) {
		t.Fatalf("recovery: %d %s", code, out)
	}
	r := w.run(nil, "run", "--", helperBin, "env", "DATABASE_URL")
	if r.stdout != canary+"-prod" {
		t.Fatalf("recovered app did not receive the value: %q %s", r.stdout, r.stderr)
	}
}

func TestInteractiveInitWizardAndCustomEnvs(t *testing.T) {
	w := newWorld(t)
	// Remove pre-created leyna.yaml and trusted project so init runs from scratch.
	os.Remove(filepath.Join(w.app, "leyna.yaml"))
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+strconv.Quote(w.store)+"\n"), 0o600)

	// Provision secrets across two namespaces with custom env names and custom secret ID.
	w.run(nil, "fake-provision", "--store", w.store, "--project", "ns-dev", "my-svc-local", "my-svc-staging")
	w.run(nil, "fake-provision", "--store", w.store, "--project", "ns-prod", "custom-prod-secret")

	// Interactive wizard: custom envs local, staging, prod across two namespaces.
	code, out := w.interact(t, [][2]string{
		{"App name", "my-svc"},
		{"Environments (comma-separated)", "local, staging, prod"},
		{"local — fake namespace", "ns-dev"},
		{"local — secret ID", ""},
		{"local — require production confirmation on use?", "n"},
		{"staging — fake namespace", ""},
		{"staging — secret ID", ""},
		{"staging — require production confirmation on use?", "y"},
		{"prod — fake namespace", "ns-prod"},
		{"prod — secret ID", "custom-prod-secret"},
		{"Trust this mapping?", "y"},
	}, "init", "--provider", "fake")
	if code != 0 {
		t.Fatalf("interactive init failed: %d\n%s", code, out)
	}
	raw, err := os.ReadFile(filepath.Join(w.app, "leyna.yaml"))
	if err != nil {
		t.Fatalf("leyna.yaml not written: %v", err)
	}
	if strings.Contains(string(raw), "settings:") {
		t.Fatalf("expected settings omitted for distinct env projects:\n%s", string(raw))
	}
	if !strings.Contains(string(raw), "secret: custom-prod-secret") {
		t.Fatalf("expected custom secret in leyna.yaml:\n%s", string(raw))
	}

	// Non-interactive import into local works with --yes (no prod gate).
	os.WriteFile(filepath.Join(w.app, "local.env"), []byte("FOO=bar\n"), 0o600)
	if r := w.run(nil, "import", "--env", "local", "--file", "local.env", "--yes"); r.code != 0 {
		t.Fatalf("local import failed: %d %s", r.code, r.stderr)
	}
	// Staging was kept as production, so non-interactive import fails closed even with --yes.
	if r := w.run(nil, "import", "--env", "staging", "--file", "local.env", "--yes"); r.code != 4 {
		t.Fatalf("expected prod_locked (4) for staging, got %d %s", r.code, r.stderr)
	}
	// Default env ("dev") does not exist; error lists available envs with hint.
	if r := w.run(nil, "list"); r.code != 2 || !strings.Contains(r.stderr, "local") || !strings.Contains(r.stderr, "--env") {
		t.Fatalf("expected usage error with available envs, got %d %s", r.code, r.stderr)
	}
	// Passing init flags when leyna.yaml already exists fails cleanly.
	if r := w.run(nil, "init", "--app", "other"); r.code != 2 {
		t.Fatalf("expected usage error when leyna.yaml exists and flags passed: %d %s", r.code, r.stderr)
	}
}
