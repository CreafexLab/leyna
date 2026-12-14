//go:build unix

// Package daemon implements the Linux host daemon. It polls published
// metadata for each configured binding, writes the validated bundle
// atomically into a private memory-backed runtime directory, restarts only
// the affected Coolify application, tracks the deployment to completion and
// checks health. It never reads an application's repository or runs hooks.
package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

// Options controls a daemon run.
type Options struct {
	Once bool
	Log  io.Writer
	// Opener overrides provider creation (tests).
	Opener func(ctx context.Context, name string) (provider.Reader, error)
	// Restarter overrides restart behavior (tests).
	Restarter func(b config.Binding) Restarter
}

// Report is the status socket response.
type Report struct {
	Bindings []BindingStatus `json:"bindings"`
}

// Daemon is a running daemon.
type Daemon struct {
	cfg     *config.Daemon
	workers map[string]*worker
	order   []string
}

// New prepares workers and runtime directories.
func New(ctx context.Context, cfg *config.Daemon, o Options) (*Daemon, error) {
	if o.Log == nil {
		o.Log = os.Stderr
	}
	if err := prepareRoot(cfg.RuntimeRoot, cfg.AllowDiskRuntime, cfg.AllowNonRoot); err != nil {
		return nil, err
	}
	store := stateStore{dir: cfg.StateDir}
	if err := store.prepare(cfg.AllowNonRoot); err != nil {
		return nil, err
	}
	clients := map[string]provider.Reader{}
	open := func(name string) (provider.Reader, error) {
		if c, ok := clients[name]; ok {
			return c, nil
		}
		var c provider.Reader
		var err error
		if o.Opener != nil {
			c, err = o.Opener(ctx, name)
		} else {
			c, _, err = core.OpenProvider(ctx, name, cfg.Providers.GCP, cfg.Providers.FakeStoreDir)
		}
		if err != nil {
			return nil, err
		}
		clients[name] = c
		return c, nil
	}
	d := &Daemon{cfg: cfg, workers: map[string]*worker{}}
	for _, b := range cfg.Bindings {
		m, err := open(b.Provider)
		if err != nil {
			return nil, err
		}
		st, err := store.load(b.ID)
		if err != nil {
			return nil, err
		}
		dir := &runtimeDir{path: b.Directory, gid: b.ReaderGID, allowNonRoot: cfg.AllowNonRoot}
		if err := dir.prepare(); err != nil {
			return nil, err
		}
		var rs Restarter
		if o.Restarter != nil {
			rs = o.Restarter(b)
		} else {
			rs = newRestarter(b.Restart, cfg.AllowNonRoot)
		}
		w := &worker{
			b: b, ref: provider.Ref{Provider: b.Provider, ProjectID: b.Settings.ProjectID, Secret: b.Secret},
			policy: bundle.Policy{Required: b.Required, AllowCredentialNames: b.AllowCredentialNames},
			m:      m, rs: rs, dir: dir, store: store, every: cfg.PollInterval.Duration, log: o.Log,
			st: st, retry: make(chan struct{}, 1), cache: map[string]bundle.Bundle{},
		}
		w.status = BindingStatus{ID: b.ID, Phase: PhaseStarting}
		w.syncStatusLocked()
		d.workers[b.ID] = w
		d.order = append(d.order, b.ID)
	}
	return d, nil
}

// Status returns a snapshot of every binding.
func (d *Daemon) Status() Report {
	r := Report{}
	for _, id := range d.order {
		r.Bindings = append(r.Bindings, d.workers[id].snapshot())
	}
	return r
}

// ReconcileOnce runs one reconciliation for every binding.
func (d *Daemon) ReconcileOnce(ctx context.Context) error {
	var first error
	for _, id := range d.order {
		if err := d.workers[id].reconcile(ctx); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// Run starts the daemon and blocks until ctx is cancelled.
func Run(ctx context.Context, cfg *config.Daemon, o Options) error {
	if o.Log == nil {
		o.Log = os.Stderr
	}
	d, err := New(ctx, cfg, o)
	if err != nil {
		return err
	}
	if o.Once {
		return d.ReconcileOnce(ctx)
	}
	ln, err := listen(cfg)
	if err != nil {
		return err
	}
	defer ln.Close()
	go d.serve(ctx, ln)

	var wg sync.WaitGroup
	var readyWG sync.WaitGroup
	readyWG.Add(len(d.order))
	for _, id := range d.order {
		w := d.workers[id]
		wg.Add(1)
		var once sync.Once
		go func() {
			defer wg.Done()
			w.loop(ctx, func() { once.Do(readyWG.Done) })
		}()
	}
	go func() {
		readyWG.Wait()
		sdNotify("READY=1")
	}()
	<-ctx.Done()
	sdNotify("STOPPING=1")
	wg.Wait()
	return nil
}

func listen(cfg *config.Daemon) (net.Listener, error) {
	dir := filepath.Dir(cfg.Socket)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, errs.Newf(errs.Config, "cannot create %s", dir)
	}
	if fi, err := os.Lstat(cfg.Socket); err == nil {
		if fi.Mode()&os.ModeSocket == 0 {
			return nil, errs.Newf(errs.Config, "%s exists and is not a socket", cfg.Socket)
		}
		_ = os.Remove(cfg.Socket)
	}
	ln, err := net.Listen("unix", cfg.Socket)
	if err != nil {
		return nil, errs.Newf(errs.Config, "cannot listen on %s", cfg.Socket)
	}
	if err := os.Chmod(cfg.Socket, 0o660); err != nil {
		ln.Close()
		return nil, errs.New(errs.Config, "cannot restrict the status socket")
	}
	if cfg.SocketGID > 0 {
		if err := os.Chown(cfg.Socket, os.Geteuid(), cfg.SocketGID); err != nil && !cfg.AllowNonRoot {
			ln.Close()
			return nil, errs.New(errs.Config, "cannot set the status socket group")
		}
	}
	return ln, nil
}

type request struct {
	Op      string `json:"op"`
	Binding string `json:"binding,omitempty"`
}

type response struct {
	OK     bool        `json:"ok"`
	Report *Report     `json:"report,omitempty"`
	Error  *errs.Error `json:"error,omitempty"`
}

func (d *Daemon) serve(ctx context.Context, ln net.Listener) {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		go d.handle(c)
	}
}

func (d *Daemon) handle(c net.Conn) {
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(io.LimitReader(c, 4096)).ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return
	}
	var req request
	resp := response{}
	if json.Unmarshal(line, &req) != nil {
		resp.Error = errs.New(errs.Usage, "malformed request")
	} else {
		switch req.Op {
		case "status":
			r := d.Status()
			resp.OK, resp.Report = true, &r
		case "retry":
			w, ok := d.workers[req.Binding]
			if !ok || !config.ValidBindingID(req.Binding) {
				resp.Error = errs.New(errs.NotFound, "unknown binding")
			} else {
				w.clearHold()
				resp.OK = true
			}
		default:
			resp.Error = errs.New(errs.Usage, "unknown operation")
		}
	}
	_ = json.NewEncoder(c).Encode(resp)
}

func call(ctx context.Context, socket string, req request) (response, error) {
	var dl net.Dialer
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := dl.DialContext(ctx, "unix", socket)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return response{}, errs.Newf(errs.PermissionDenied, "not allowed to use %s", socket).WithHint("run as root or a member of the daemon's socket group")
		}
		return response{}, errs.Newf(errs.Unavailable, "the Leyna daemon is not reachable at %s", socket)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return response{}, errs.New(errs.Unavailable, "cannot talk to the daemon")
	}
	var resp response
	if err := json.NewDecoder(io.LimitReader(c, 1<<20)).Decode(&resp); err != nil {
		return response{}, errs.New(errs.Unavailable, "malformed daemon response")
	}
	if resp.Error != nil {
		return resp, resp.Error
	}
	return resp, nil
}

// QueryStatus asks a running daemon for its status.
func QueryStatus(ctx context.Context, socket string) (Report, error) {
	resp, err := call(ctx, socket, request{Op: "status"})
	if err != nil {
		return Report{}, err
	}
	if resp.Report == nil {
		return Report{}, errs.New(errs.Unavailable, "empty daemon response")
	}
	return *resp.Report, nil
}

// RequestRetry clears the failure hold on one binding.
func RequestRetry(ctx context.Context, socket, binding string) error {
	_, err := call(ctx, socket, request{Op: "retry", Binding: binding})
	return err
}

// sdNotify implements the systemd readiness protocol without dependencies.
func sdNotify(state string) {
	sock := os.Getenv("NOTIFY_SOCKET")
	if sock == "" {
		return
	}
	if sock[0] == '@' {
		sock = "\x00" + sock[1:]
	}
	c, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		return
	}
	defer c.Close()
	_, _ = c.Write([]byte(state))
}
