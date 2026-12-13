// Package e2e drives the real leyna binary against the file-backed fake
// provider. It covers milestone 1 (core and CLI) and the backup/recovery
// part of milestone 4 without any cloud account.
package e2e

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/creack/pty"
)

const canary = "LEYNA_CANARY_e2e_3b9d71"

type world struct {
	t     *testing.T
	bin   string
	dir   string
	app   string
	store string
	cfg   string
}

var builtBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "leyna-e2e-bin")
	if err != nil {
		panic(err)
	}
	builtBin = filepath.Join(dir, "leyna")
	cmd := exec.Command("go", "build", "-o", builtBin, "../../cmd/leyna")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		panic("build failed: " + err.Error())
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func newWorld(t *testing.T) *world {
	d := t.TempDir()
	w := &world{t: t, bin: builtBin, dir: d, app: filepath.Join(d, "app"), store: filepath.Join(d, "store"), cfg: filepath.Join(d, "cfg")}
	os.MkdirAll(filepath.Join(w.app, ".git"), 0o755)
	os.MkdirAll(w.cfg, 0o700)
	w.writeOperator("")
	os.WriteFile(filepath.Join(w.app, "leyna.yaml"), []byte(`schema: 1
project: demo
provider: fake
settings:
  projectId: demo-ns
environments:
  dev:
    secret: demo-dev
  prod:
    secret: demo-prod
required:
  - DATABASE_URL
`), 0o644)
	w.run(nil, "fake-provision", "--store", w.store, "--project", "demo-ns", "demo-dev", "demo-prod", "demo-restored")
	return w
}

func (w *world) writeOperator(extra string) {
	body := "schema: 1\nfake:\n  storeDir: " + w.store + "\nprojects:\n  demo:\n    provider: fake\n    projectId: demo-ns\n    environments:\n      dev: {secret: demo-dev}\n      prod: {secret: demo-prod, production: true}\n" + extra
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte(body), 0o600)
}

type result struct {
	code           int
	stdout, stderr string
}

func (w *world) run(stdin []byte, args ...string) result {
	cmd := exec.Command(w.bin, args...)
	cmd.Dir = w.app
	cmd.Env = append(os.Environ(), "LEYNA_CONFIG_HOME="+w.cfg, "GOOGLE_APPLICATION_CREDENTIALS=/nonexistent/should-be-stripped.json")
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	code := 0
	if ee, ok := err.(*exec.ExitError); ok {
		code = ee.ExitCode()
	} else if err != nil {
		w.t.Fatal(err)
	}
	return result{code, o.String(), e.String()}
}

func (w *world) must(r result, what string) result {
	w.t.Helper()
	if r.code != 0 {
		w.t.Fatalf("%s failed (%d): %s %s", what, r.code, r.stdout, r.stderr)
	}
	if strings.Contains(r.stdout+r.stderr, canary) {
		w.t.Fatalf("%s leaked a value to stdout/stderr", what)
	}
	return r
}

func TestImportRunEditCompareRestore(t *testing.T) {
	w := newWorld(t)
	env := "DATABASE_URL=\"postgres://u:" + canary + "@db/app\"\n" +
		"export UNICODE='héllo 🚀 $HOME \"q\"'\n" +
		"MULTI=\"line1\\nline2\"\n" +
		"EQUALS=a=b=c\n" +
		"EMPTY=\n"
	os.WriteFile(filepath.Join(w.app, ".env"), []byte(env), 0o600)
	w.must(w.run(nil, "import", "--file", ".env", "--yes"), "import")
	w.must(w.run(nil, "check"), "check")
	l := w.must(w.run(nil, "list", "--json"), "list")
	var list struct {
		Version string                  `json:"version"`
		Names   []struct{ Name string } `json:"names"`
	}
	json.Unmarshal([]byte(l.stdout), &list)
	if len(list.Names) != 5 || list.Version == "" {
		t.Fatalf("list: %s", l.stdout)
	}
	first := list.Version

	// run: values preserved exactly, no shell, child exit status preserved,
	// inherited provider credentials stripped.
	script := `printf '%s|%s|%s|%s|%s' "$UNICODE" "$MULTI" "$EQUALS" "${GOOGLE_APPLICATION_CREDENTIALS-unset}" "$EMPTY"`
	r := w.run(nil, "run", "--", "/bin/sh", "-c", script)
	want := "héllo 🚀 $HOME \"q\"|line1\nline2|a=b=c|unset|"
	if r.code != 0 || r.stdout != want {
		t.Fatalf("run output %q, want %q (stderr %s)", r.stdout, want, r.stderr)
	}
	if r := w.run(nil, "run", "--", "/bin/sh", "-c", "exit 37"); r.code != 37 {
		t.Fatalf("child exit status not preserved: %d", r.code)
	}
	if r := w.run(nil, "run", "--", "echo", "$DATABASE_URL"); strings.TrimSpace(r.stdout) != "$DATABASE_URL" {
		t.Fatalf("arguments were shell-expanded: %q", r.stdout)
	}

	// set from stdin (no value in argv), unset.
	w.must(w.run([]byte("new\nvalue"), "set", "NEW_KEY", "--stdin", "--yes"), "set")
	w.must(w.run(nil, "unset", "EQUALS", "--yes"), "unset")
	if r := w.run([]byte("x"), "set", "LD_PRELOAD", "--stdin", "--yes"); r.code == 0 {
		t.Fatal("reserved name accepted")
	}
	r = w.run(nil, "run", "--", "/bin/sh", "-c", `printf '%s' "$NEW_KEY"`)
	if r.stdout != "new\nvalue" {
		t.Fatalf("set value %q", r.stdout)
	}

	// diff: prod is locked for unattended callers and reported unavailable.
	d := w.must(w.run(nil, "diff", "dev", "prod", "--json"), "diff")
	if !strings.Contains(d.stdout, "prod_locked") || !strings.Contains(d.stdout, "inaccessible") {
		t.Fatalf("diff: %s", d.stdout)
	}
	// Unattended prod access fails closed.
	if r := w.run(nil, "run", "--env", "prod", "--", "true"); r.code != 4 || !strings.Contains(r.stderr, "prod_locked") {
		t.Fatalf("prod run: %d %s", r.code, r.stderr)
	}
	if r := w.run([]byte("x"), "set", "A", "--env", "prod", "--stdin", "--yes"); r.code != 4 {
		t.Fatalf("prod write without terminal: %d", r.code)
	}

	// history + restore (non-interactive restore requires --yes on dev).
	h := w.must(w.run(nil, "history", "--json"), "history")
	if !strings.Contains(h.stdout, first) {
		t.Fatalf("history: %s", h.stdout)
	}
	w.must(w.run(nil, "restore", "--version", first, "--yes"), "restore")
	r = w.run(nil, "run", "--", "/bin/sh", "-c", `printf '%s/%s' "${NEW_KEY-gone}" "$EQUALS"`)
	if r.stdout != "gone/a=b=c" {
		t.Fatalf("restore content: %q", r.stdout)
	}
	// Restore created a new revision rather than moving back.
	l2 := w.must(w.run(nil, "list", "--json"), "list")
	if strings.Contains(l2.stdout, `"version": "`+first+`"`) {
		t.Fatal("restore re-published the old version ID instead of a new revision")
	}

	// Access denial is categorized and reported with remediation.
	w.run(nil, "fake-provision", "--store", w.store, "--project", "demo-ns", "--deny", "demo-dev")
	if r := w.run(nil, "list"); r.code != 4 || !strings.Contains(r.stderr, "permission_denied") {
		t.Fatalf("denial: %d %s", r.code, r.stderr)
	}
}

func TestUntrustedAndChangedMappingsFailClosed(t *testing.T) {
	w := newWorld(t)
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+w.store+"\n"), 0o600)
	if r := w.run(nil, "list"); r.code != 3 || !strings.Contains(r.stderr, "trust") {
		t.Fatalf("untrusted mapping: %d %s", r.code, r.stderr)
	}
	w.writeOperator("")
	// The repository now points prod at a different secret.
	data, _ := os.ReadFile(filepath.Join(w.app, "leyna.yaml"))
	os.WriteFile(filepath.Join(w.app, "leyna.yaml"), bytes.Replace(data, []byte("demo-prod"), []byte("demo-restored"), 1), 0o644)
	if r := w.run(nil, "list"); r.code != 3 || !strings.Contains(r.stderr, "changed") {
		t.Fatalf("changed mapping: %d %s", r.code, r.stderr)
	}
}

func TestExecFileLauncher(t *testing.T) {
	w := newWorld(t)
	p := filepath.Join(w.dir, "bundle.json")
	os.WriteFile(p, []byte(`{"APP_SECRET":"`+canary+`","MULTI":"a\nb"}`), 0o640)
	r := w.run(nil, "exec-file", p, "--", "/bin/sh", "-c", `printf '%s' "$MULTI"`)
	if r.code != 0 || r.stdout != "a\nb" {
		t.Fatalf("exec-file: %d %q %s", r.code, r.stdout, r.stderr)
	}
	if r := w.run(nil, "exec-file", filepath.Join(w.dir, "missing.json"), "--", "/bin/true"); r.code != 78 {
		t.Fatalf("missing bundle must fail closed with 78, got %d", r.code)
	}
	os.WriteFile(p, []byte(`{"PATH":"/evil"}`), 0o640)
	if r := w.run(nil, "exec-file", p, "--", "/bin/true"); r.code != 78 {
		t.Fatalf("reserved name in runtime bundle accepted: %d", r.code)
	}
	os.WriteFile(p, []byte(`{"A":"1","A":"2"}`), 0o640)
	if r := w.run(nil, "exec-file", p, "--", "/bin/true"); r.code != 78 {
		t.Fatalf("duplicate key accepted: %d", r.code)
	}
	os.WriteFile(p, []byte(`{"A":"1"}`), 0o640)
	if r := w.run(nil, "exec-file", p, "--required", "B", "--", "/bin/true"); r.code != 78 {
		t.Fatalf("missing required accepted: %d", r.code)
	}
}

func TestBackupRecoveryIntoNewTarget(t *testing.T) {
	w := newWorld(t)
	id, _ := age.GenerateX25519Identity()
	w.writeOperator("backup:\n  recipients: [" + id.Recipient().String() + "]\n")
	os.WriteFile(filepath.Join(w.app, ".env"), []byte("DATABASE_URL="+canary+"\nMULTI=\"x\\ny\"\n"), 0o600)
	w.must(w.run(nil, "import", "--file", ".env", "--yes"), "import")
	out := filepath.Join(w.dir, "demo-dev.age")
	w.must(w.run(nil, "backup", "create", "--out", out), "backup create")
	if r := w.run(nil, "backup", "create", "--out", out); r.code == 0 {
		t.Fatal("backup overwrote an existing archive")
	}
	ct, _ := os.ReadFile(out)
	if bytes.Contains(ct, []byte(canary)) {
		t.Fatal("ciphertext contains plaintext")
	}
	idFile := filepath.Join(w.dir, "id.txt")
	os.WriteFile(idFile, []byte(id.String()+"\n"), 0o600)

	// Lose access to the source entirely.
	w.run(nil, "fake-provision", "--store", w.store, "--project", "demo-ns", "--deny", "demo-dev")
	insp := w.must(w.run(nil, "backup", "inspect", "--in", out, "--identity", idFile), "inspect")
	if !strings.Contains(insp.stdout, "DATABASE_URL") || strings.Contains(insp.stdout, canary) {
		t.Fatalf("inspect: %s", insp.stdout)
	}
	// Wrong key leaves targets untouched.
	other, _ := age.GenerateX25519Identity()
	otherFile := filepath.Join(w.dir, "other.txt")
	os.WriteFile(otherFile, []byte(other.String()+"\n"), 0o600)
	if r := w.run(nil, "backup", "restore", "--in", out, "--identity", otherFile, "--env", "dev"); r.code == 0 {
		t.Fatal("restore with the wrong key succeeded")
	}
	// Non-interactive restore refuses to publish (typed confirmation needed).
	if r := w.run(nil, "backup", "restore", "--in", out, "--identity", idFile); r.code == 0 {
		t.Fatal("unattended restore published")
	}
	_ = runtime.GOOS
}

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
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+w.store+"\n"), 0o600)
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
	if r := w.run(nil, "run", "--", "/bin/true"); r.code != 8 {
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
	r := w.run(nil, "run", "--", "/bin/sh", "-c", `printf '%s' "$DATABASE_URL"`)
	if r.stdout != canary+"-prod" {
		t.Fatalf("recovered app did not receive the value: %q %s", r.stdout, r.stderr)
	}
}

func TestInteractiveInitWizardAndCustomEnvs(t *testing.T) {
	w := newWorld(t)
	// Remove pre-created leyna.yaml and trusted project so init runs from scratch.
	os.Remove(filepath.Join(w.app, "leyna.yaml"))
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+w.store+"\n"), 0o600)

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

func TestNonInteractiveInitFlags(t *testing.T) {
	w := newWorld(t)
	os.Remove(filepath.Join(w.app, "leyna.yaml"))
	os.WriteFile(filepath.Join(w.cfg, "config.yaml"), []byte("schema: 1\nfake:\n  storeDir: "+w.store+"\n"), 0o600)

	// Non-interactive init creates leyna.yaml cleanly, then stops at trust (exit 3) since no TTY.
	r := w.run(nil, "init", "--provider", "fake", "--app", "multi-app",
		"--env", "dev=ns-dev", "--env", "staging=ns-dev", "--env", "prod=ns-prod/special-prod")
	if r.code != 3 {
		t.Fatalf("expected trust exit (3) in non-interactive mode, got %d %s", r.code, r.stderr)
	}
	raw, err := os.ReadFile(filepath.Join(w.app, "leyna.yaml"))
	if err != nil {
		t.Fatalf("leyna.yaml not written: %v", err)
	}
	for _, want := range []string{"project: multi-app", "projectId: ns-dev", "projectId: ns-prod", "secret: special-prod", "staging:"} {
		if !strings.Contains(string(raw), want) {
			t.Fatalf("expected %q in leyna.yaml:\n%s", want, string(raw))
		}
	}
}
