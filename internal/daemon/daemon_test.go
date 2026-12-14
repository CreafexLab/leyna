//go:build unix

package daemon

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
)

type mockRS struct {
	mu        sync.Mutex
	restarts  int
	waits     []string
	healthy   func(n int) bool // called with the restart count
	waitErr   error
	canceled  bool
	fileOnly  bool
	onRestart func()
}

func (m *mockRS) Restart(context.Context) (string, error) {
	m.mu.Lock()
	m.restarts++
	n := m.restarts
	f := m.onRestart
	m.mu.Unlock()
	if f != nil {
		f()
	}
	return "dep-" + string(rune('a'+n)), nil
}
func (m *mockRS) Wait(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waits = append(m.waits, id)
	return m.waitErr
}
func (m *mockRS) FindSince(context.Context, time.Time) (string, bool) { return "", false }
func (m *mockRS) Healthy(context.Context) error {
	m.mu.Lock()
	n := m.restarts
	h := m.healthy
	m.mu.Unlock()
	if h == nil || h(n) {
		return nil
	}
	return errs.New(errs.Unavailable, "unhealthy")
}
func (m *mockRS) CanRestart() bool { return !m.fileOnly }
func (m *mockRS) count() int       { m.mu.Lock(); defer m.mu.Unlock(); return m.restarts }

type env struct {
	t     *testing.T
	store *fake.Store
	cfg   *config.Daemon
	rs    map[string]*mockRS
	refs  map[string]provider.Ref
}

func newEnv(t *testing.T, ids ...string) *env {
	root := t.TempDir()
	e := &env{t: t, store: fake.NewMemory(), rs: map[string]*mockRS{}, refs: map[string]provider.Ref{}}
	cfg := &config.Daemon{Schema: 1, PollInterval: config.Duration{Duration: time.Minute}, StateDir: filepath.Join(root, "state"),
		Socket: filepath.Join(root, "d.sock"), RuntimeRoot: filepath.Join(root, "run"), AllowNonRoot: true, AllowDiskRuntime: true}
	for i, id := range ids {
		ref := provider.Ref{Provider: "fake", ProjectID: "prod-ns", Secret: id + "-prod"}
		if err := e.store.Create(ref); err != nil {
			t.Fatal(err)
		}
		e.refs[id] = ref
		e.rs[id] = &mockRS{}
		gid := os.Getegid()
		_ = i
		cfg.Bindings = append(cfg.Bindings, config.Binding{ID: id, Provider: "fake", Settings: config.ProviderSettings{ProjectID: "prod-ns"}, Secret: ref.Secret,
			Required: []string{"DATABASE_URL"}, Directory: filepath.Join(cfg.RuntimeRoot, id), ReaderGID: gid, Restart: config.Restart{Type: "file-only"}})
	}
	e.cfg = cfg
	return e
}

func (e *env) daemon() *Daemon {
	d, err := New(context.Background(), e.cfg, Options{
		Log:       &bytes.Buffer{},
		Opener:    func(context.Context, string) (provider.Reader, error) { return e.store, nil },
		Restarter: func(b config.Binding) Restarter { return e.rs[b.ID] },
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return d
}

func (e *env) publish(id string, m map[string]string) string {
	ref := e.refs[id]
	h, _ := e.store.Head(context.Background(), ref)
	nh, err := e.store.Publish(context.Background(), ref, h, bundle.MustFromMap(m))
	if err != nil {
		e.t.Fatal(err)
	}
	return nh.Version
}

func (e *env) file(id string) map[string]string {
	data, err := os.ReadFile(filepath.Join(e.cfg.RuntimeRoot, id, BundleFile))
	if err != nil {
		return nil
	}
	b, err := bundle.ParseJSON(data, 0)
	if err != nil {
		e.t.Fatal(err)
	}
	return b.Map()
}

func status(d *Daemon, id string) BindingStatus {
	for _, b := range d.Status().Bindings {
		if b.ID == id {
			return b
		}
	}
	return BindingStatus{}
}

func TestProvisionPollRolloutAndNoRefetch(t *testing.T) {
	e := newEnv(t, "app")
	e.rs["app"].fileOnly = false
	d := e.daemon()
	ctx := context.Background()

	// Nothing published: fail closed, no file.
	d.ReconcileOnce(ctx)
	if e.file("app") != nil || status(d, "app").Phase != PhaseUnpublished {
		t.Fatalf("unpublished secret produced a file or wrong phase %q", status(d, "app").Phase)
	}
	// An unpublished candidate never reaches the runtime file.
	e.store.AddUnpublished(e.refs["app"], []byte(`{"DATABASE_URL":"candidate"}`))
	d.ReconcileOnce(ctx)
	if e.file("app") != nil {
		t.Fatal("unpublished candidate reached the runtime file")
	}

	v1 := e.publish("app", map[string]string{"DATABASE_URL": "one", "MULTI": "a\nb"})
	d.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "one" || e.rs["app"].count() != 0 {
		t.Fatalf("first provisioning: file=%v restarts=%d", e.file("app"), e.rs["app"].count())
	}
	st := status(d, "app")
	if st.LastHealthy != v1 || st.Phase != PhaseHealthy {
		t.Fatalf("status %+v", st)
	}
	fi, _ := os.Stat(filepath.Join(e.cfg.RuntimeRoot, "app"))
	if fi.Mode().Perm() != 0o750 {
		t.Errorf("directory mode %v", fi.Mode().Perm())
	}
	ffi, _ := os.Stat(filepath.Join(e.cfg.RuntimeRoot, "app", BundleFile))
	if ffi.Mode().Perm() != 0o640 {
		t.Errorf("file mode %v", ffi.Mode().Perm())
	}
	inode := func() uint64 { fi, _ := os.Stat(filepath.Join(e.cfg.RuntimeRoot, "app")); return statIno(fi) }
	ino := inode()

	// Unchanged binding: metadata polls only.
	reads := e.store.ReadCalls.Load()
	for i := 0; i < 5; i++ {
		d.ReconcileOnce(ctx)
	}
	if e.store.ReadCalls.Load() != reads {
		t.Fatalf("payload fetched %d times for an unchanged binding", e.store.ReadCalls.Load()-reads)
	}

	// A change restarts the app once, tracks the deployment and checks health.
	v2 := e.publish("app", map[string]string{"DATABASE_URL": "two", "MULTI": "a\nb"})
	d.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "two" || e.rs["app"].count() != 1 || len(e.rs["app"].waits) != 1 {
		t.Fatalf("update: file=%v restarts=%d waits=%v", e.file("app"), e.rs["app"].count(), e.rs["app"].waits)
	}
	if status(d, "app").LastHealthy != v2 {
		t.Fatal("last healthy not advanced")
	}
	// Identical content in a new revision does not restart a healthy app.
	e.publish("app", map[string]string{"DATABASE_URL": "two", "MULTI": "a\nb"})
	d.ReconcileOnce(ctx)
	if e.rs["app"].count() != 1 {
		t.Fatal("restarted for identical content")
	}
	// Daemon restart preserves the directory inode and does not refetch or restart.
	d2 := e.daemon()
	d2.ReconcileOnce(ctx)
	if inode() != ino {
		t.Fatal("runtime directory inode changed across daemon restarts")
	}
	if e.rs["app"].count() != 1 {
		t.Fatal("daemon restart caused an app restart")
	}
}

func TestOutageKeepsRunningApp(t *testing.T) {
	e := newEnv(t, "app")
	e.rs["app"].fileOnly = false
	d := e.daemon()
	ctx := context.Background()
	e.publish("app", map[string]string{"DATABASE_URL": "one"})
	d.ReconcileOnce(ctx)
	e.store.Hooks.Fail = func(op string, _ provider.Ref) error {
		return errs.New(errs.Unavailable, "outage")
	}
	for i := 0; i < 3; i++ {
		d.ReconcileOnce(ctx)
	}
	if e.file("app")["DATABASE_URL"] != "one" || e.rs["app"].count() != 0 {
		t.Fatal("outage changed the file or restarted the app")
	}
	if st := status(d, "app"); st.Phase != PhaseStale || st.Error == nil {
		t.Fatalf("expected stale status, got %+v", st)
	}
	e.store.Hooks.Fail = func(op string, _ provider.Ref) error { return errs.New(errs.PermissionDenied, "denied") }
	d.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "one" {
		t.Fatal("authorization failure changed the file")
	}
}

func TestFailedRolloutRollsBackAndHolds(t *testing.T) {
	e := newEnv(t, "app")
	rs := e.rs["app"]
	rs.fileOnly = false
	d := e.daemon()
	ctx := context.Background()
	v1 := e.publish("app", map[string]string{"DATABASE_URL": "good"})
	d.ReconcileOnce(ctx)
	// Restart #1 (the update) is unhealthy; restart #2 (recovery) is healthy.
	rs.healthy = func(n int) bool { return n != 1 }
	v2 := e.publish("app", map[string]string{"DATABASE_URL": "bad"})
	d.ReconcileOnce(ctx)
	st := status(d, "app")
	if e.file("app")["DATABASE_URL"] != "good" {
		t.Fatal("previous file not restored")
	}
	if rs.count() != 2 || st.FailedRevision != v2 || st.Phase != PhaseHeld || st.LastHealthy != v1 {
		t.Fatalf("restarts=%d status=%+v", rs.count(), st)
	}
	// Held: no more restart loops on the failed revision.
	for i := 0; i < 3; i++ {
		d.ReconcileOnce(ctx)
	}
	if rs.count() != 2 {
		t.Fatal("daemon looped on a failed revision")
	}
	// Cloud state is not rolled back automatically.
	if h, _ := e.store.Head(ctx, e.refs["app"]); h.Version != v2 {
		t.Fatal("cloud state was rolled back")
	}
	// Explicit retry clears the hold.
	rs.healthy = nil
	d.workers["app"].clearHold()
	d.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "bad" || status(d, "app").LastHealthy != v2 {
		t.Fatalf("retry did not roll out: %+v", status(d, "app"))
	}
}

func TestValidationFailureHolds(t *testing.T) {
	e := newEnv(t, "app")
	d := e.daemon()
	ctx := context.Background()
	e.publish("app", map[string]string{"DATABASE_URL": "ok"})
	d.ReconcileOnce(ctx)
	v := e.publish("app", map[string]string{"OTHER": "missing required"})
	d.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "ok" {
		t.Fatal("invalid revision replaced the file")
	}
	if st := status(d, "app"); st.FailedRevision != v || st.Phase != PhaseHeld {
		t.Fatalf("status %+v", st)
	}
	if st := status(d, "app"); st.Error == nil || strings.Contains(st.Error.Message, "missing required") {
		t.Fatal("status must explain without values")
	}
}

func TestCrashDuringUpdateResumes(t *testing.T) {
	e := newEnv(t, "app")
	rs := e.rs["app"]
	rs.fileOnly = false
	ctx := context.Background()
	d := e.daemon()
	e.publish("app", map[string]string{"DATABASE_URL": "one"})
	d.ReconcileOnce(ctx)
	v2 := e.publish("app", map[string]string{"DATABASE_URL": "two"})
	// Simulate a crash right after the restart request was accepted: the
	// file and the pending record are written, the deployment not tracked.
	w := d.workers["app"]
	b, _ := e.store.Read(ctx, e.refs["app"], v2)
	content := b.Marshal()
	w.dir.write(content)
	w.st.Written, w.st.WrittenDigest = v2, digestOf(content)
	w.st.Pending = &Pending{Revision: v2, Digest: digestOf(content), Previous: w.st.LastHealthy, PreviousDigest: w.st.LastHealthyDigest, Phase: "restart", DeploymentID: "dep-crashed", RequestedAt: time.Now()}
	w.save()

	d2 := e.daemon()
	d2.ReconcileOnce(ctx)
	if len(rs.waits) == 0 || rs.waits[len(rs.waits)-1] != "dep-crashed" {
		t.Fatalf("resumed without tracking the known deployment: %v", rs.waits)
	}
	if rs.count() != 0 {
		t.Fatalf("restart repeated although a deployment was already queued (%d)", rs.count())
	}
	if st := status(d2, "app"); st.LastHealthy != v2 {
		t.Fatalf("not completed: %+v", st)
	}
}

func TestRebootClearsRuntimeDirWithoutRestart(t *testing.T) {
	e := newEnv(t, "app")
	rs := e.rs["app"]
	rs.fileOnly = false
	ctx := context.Background()
	d := e.daemon()
	e.publish("app", map[string]string{"DATABASE_URL": "one"})
	d.ReconcileOnce(ctx)
	// Reboot: tmpfs emptied, daemon state persisted.
	d.workers["app"].dir.remove()
	d2 := e.daemon()
	d2.ReconcileOnce(ctx)
	if e.file("app")["DATABASE_URL"] != "one" || rs.count() != 0 {
		t.Fatalf("reboot path: file=%v restarts=%d", e.file("app"), rs.count())
	}
}

func TestIsolationBetweenApps(t *testing.T) {
	e := newEnv(t, "alpha", "beta")
	e.rs["alpha"].fileOnly, e.rs["beta"].fileOnly = false, false
	d := e.daemon()
	ctx := context.Background()
	e.publish("alpha", map[string]string{"DATABASE_URL": "a1"})
	e.publish("beta", map[string]string{"DATABASE_URL": "b1"})
	d.ReconcileOnce(ctx)
	e.publish("alpha", map[string]string{"DATABASE_URL": "a2"})
	d.ReconcileOnce(ctx)
	if e.rs["alpha"].count() != 1 || e.rs["beta"].count() != 0 {
		t.Fatalf("restarts alpha=%d beta=%d", e.rs["alpha"].count(), e.rs["beta"].count())
	}
	if e.file("beta")["DATABASE_URL"] != "b1" || e.file("alpha")["DATABASE_URL"] != "a2" {
		t.Fatal("cross-app contamination")
	}
}

func TestSymlinkedRuntimeDirIsRejected(t *testing.T) {
	e := newEnv(t, "app")
	os.MkdirAll(e.cfg.RuntimeRoot, 0o755)
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(e.cfg.RuntimeRoot, "app")); err != nil {
		t.Fatal(err)
	}
	_, err := New(context.Background(), e.cfg, Options{Log: &bytes.Buffer{},
		Opener:    func(context.Context, string) (provider.Reader, error) { return e.store, nil },
		Restarter: func(config.Binding) Restarter { return &mockRS{} }})
	if err == nil {
		t.Fatal("symlinked runtime directory accepted")
	}
}

func TestSymlinkPlantedAsBundleFileIsNotFollowed(t *testing.T) {
	e := newEnv(t, "app")
	d := e.daemon()
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("untouched"), 0o600)
	os.Symlink(victim, filepath.Join(e.cfg.RuntimeRoot, "app", BundleFile))
	e.publish("app", map[string]string{"DATABASE_URL": "x"})
	d.ReconcileOnce(context.Background())
	if data, _ := os.ReadFile(victim); string(data) != "untouched" {
		t.Fatal("write followed a planted symlink")
	}
	fi, err := os.Lstat(filepath.Join(e.cfg.RuntimeRoot, "app", BundleFile))
	if err != nil || !fi.Mode().IsRegular() || e.file("app")["DATABASE_URL"] != "x" {
		t.Fatal("planted symlink was not replaced by the real bundle file")
	}
}

func TestStatusSocket(t *testing.T) {
	e := newEnv(t, "app")
	// Unix socket paths are length-limited; use a short directory.
	dir, err := os.MkdirTemp("/tmp", "lyn")
	if err != nil {
		t.Skip("cannot create a short socket directory")
	}
	defer os.RemoveAll(dir)
	e.cfg.Socket = filepath.Join(dir, "d.sock")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e.publish("app", map[string]string{"DATABASE_URL": "x"})
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, e.cfg, Options{Log: &bytes.Buffer{},
			Opener:    func(context.Context, string) (provider.Reader, error) { return e.store, nil },
			Restarter: func(b config.Binding) Restarter { return e.rs[b.ID] }})
	}()
	var rep Report
	for i := 0; i < 50; i++ {
		rep, err = QueryStatus(ctx, e.cfg.Socket)
		if err == nil && len(rep.Bindings) == 1 && rep.Bindings[0].Phase == PhaseHealthy {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil || rep.Bindings[0].Phase != PhaseHealthy {
		t.Fatalf("status: %v %+v", err, rep)
	}
	fi, _ := os.Stat(e.cfg.Socket)
	if fi.Mode().Perm()&0o007 != 0 {
		t.Errorf("socket accessible to others: %v", fi.Mode().Perm())
	}
	if err := RequestRetry(ctx, e.cfg.Socket, "unknown"); !errs.Is(err, errs.NotFound) {
		t.Errorf("unknown binding accepted: %v", err)
	}
	if err := RequestRetry(ctx, e.cfg.Socket, "app"); err != nil {
		t.Errorf("retry: %v", err)
	}
	cancel()
	<-done
}

func TestProvisionBeforeAppExistsRecoversWithoutRestartLoop(t *testing.T) {
	e := newEnv(t, "app")
	rs := e.rs["app"]
	rs.fileOnly = false
	up := false
	rs.healthy = func(int) bool { return up }
	d := e.daemon()
	ctx := context.Background()
	v1 := e.publish("app", map[string]string{"DATABASE_URL": "x"})
	d.ReconcileOnce(ctx)
	if st := status(d, "app"); st.Phase != PhaseHeld || e.file("app")["DATABASE_URL"] != "x" {
		t.Fatalf("expected held with the file in place: %+v", st)
	}
	n := rs.count()
	d.ReconcileOnce(ctx)
	if rs.count() != n {
		t.Fatal("restarted again while the app is absent")
	}
	// The app is deployed later and comes up on the provisioned file.
	up = true
	d.ReconcileOnce(ctx)
	if st := status(d, "app"); st.Phase != PhaseHealthy || st.LastHealthy != v1 || rs.count() != n {
		t.Fatalf("expected healthy without a restart: %+v restarts=%d", st, rs.count())
	}
}
