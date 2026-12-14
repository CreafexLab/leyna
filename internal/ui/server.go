// Package ui serves Leyna's local web UI.
//
// Security model: bound to a literal loopback address on a random port;
// strict Host and Origin checks (DNS rebinding protection); a single-use
// bootstrap token passed in the URL fragment and exchanged for an ephemeral
// HttpOnly SameSite=Strict session cookie; a CSRF token header on every state
// change; no CORS; restrictive CSP; no-store responses; embedded assets only.
// Responses carry masked summaries; values travel only in explicit
// field-level reveal responses and in the user's own edit requests.
package ui

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
)

//go:embed assets
var assets embed.FS

// Options configures the UI server.
type Options struct {
	Workspace   *core.Workspace
	Project     string
	Env         string
	OpenBrowser bool
	Log         io.Writer
	// Listener overrides the loopback listener (tests).
	Listener net.Listener
	// Ready receives the bootstrap URL (tests).
	Ready func(url string)
}

const maxBody = 256 * 1024

type session struct {
	id       string
	csrf     string
	lastSeen time.Time
	unlocked map[string]time.Time // target label → expiry
}

type server struct {
	ws      *core.Workspace
	o       Options
	host    string
	origin  string
	cookie  string
	idle    time.Duration
	reveal  time.Duration
	unlockD time.Duration

	mu        sync.Mutex
	bootstrap string
	bootExp   time.Time
	sessions  map[string]*session
	// edit serializes publication requests from this UI process.
	edit sync.Mutex
}

func randToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Serve runs the UI until ctx is cancelled.
func Serve(ctx context.Context, o Options) error {
	ln := o.Listener
	if ln == nil {
		var err error
		ln, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return errs.New(errs.Unavailable, "cannot listen on the loopback interface")
		}
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		ln.Close()
		return errs.New(errs.Config, "the UI must bind to a literal loopback address")
	}
	s := newServer(o, addr)
	srv := &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		ErrorLog:          nil,
	}
	url := "http://" + s.host + "/#k=" + s.bootstrap
	go func() {
		<-ctx.Done()
		sc, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sc)
	}()
	if o.Ready != nil {
		o.Ready(url)
	}
	if o.OpenBrowser {
		if err := openBrowser(s.ws, url); err != nil {
			fmt.Fprintf(o.Log, "Could not open a browser. Open this one-time URL manually (it expires in 2 minutes):\n  %s\n", url)
		} else {
			fmt.Fprintf(o.Log, "Leyna UI running at http://%s (opened in your browser). Press Ctrl-C to stop.\n", s.host)
		}
	} else if o.Ready == nil {
		fmt.Fprintf(o.Log, "Open this one-time URL (expires in 2 minutes; do not share it):\n  %s\nPress Ctrl-C to stop.\n", url)
	}
	err := srv.Serve(ln)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return errs.New(errs.Unavailable, "the UI server stopped unexpectedly")
}

func defaultUIEnv(ws *core.Workspace, project string) string {
	if ws != nil && ws.Op != nil && project != "" {
		if tp, ok := ws.Op.Projects[project]; ok && len(tp.Environments) > 0 {
			if _, ok := tp.Environments[core.DefaultEnv]; ok {
				return core.DefaultEnv
			}
			envs := sortedEnvs(tp.Environments)
			for _, name := range envs {
				if t, err := ws.Resolve(project, name); err == nil && !t.Production {
					return name
				}
			}
			return envs[0]
		}
	}
	return core.DefaultEnv
}

func newServer(o Options, addr *net.TCPAddr) *server {
	if o.Env == "" {
		o.Env = defaultUIEnv(o.Workspace, o.Project)
	}
	host := fmt.Sprintf("127.0.0.1:%d", addr.Port)
	idle := 15 * time.Minute
	reveal := 20 * time.Second
	if op := o.Workspace.Op; op != nil {
		if op.UI.IdleMinutes > 0 {
			idle = time.Duration(op.UI.IdleMinutes) * time.Minute
		}
		if op.UI.RevealSeconds > 0 {
			reveal = time.Duration(op.UI.RevealSeconds) * time.Second
		}
	}
	return &server{
		ws: o.Workspace, o: o, host: host, origin: "http://" + host,
		cookie: fmt.Sprintf("leyna_session_%d", addr.Port), idle: idle, reveal: reveal, unlockD: 10 * time.Minute,
		bootstrap: randToken(32), bootExp: time.Now().Add(2 * time.Minute), sessions: map[string]*session{},
	}
}

func openBrowser(ws *core.Workspace, url string) error {
	var cmd *exec.Cmd
	if ws.Op != nil && ws.Op.UI.Browser != "" {
		cmd = exec.Command(ws.Op.UI.Browser, url)
	} else if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", url)
	} else if runtime.GOOS == "windows" {
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	} else {
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

func securityHeaders(h http.Header) {
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; form-action 'none'; frame-ancestors 'none'; base-uri 'none'")
	h.Set("Cache-Control", "no-store")
	h.Set("Pragma", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Embedder-Policy", "require-corp")
	h.Set("Permissions-Policy", "clipboard-read=(), camera=(), microphone=(), geolocation=()")
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, err error) {
	e := errs.Sanitize(err)
	code := http.StatusBadRequest
	switch e.Category {
	case errs.Conflict, errs.Ambiguous:
		code = http.StatusConflict
	case errs.Unauthenticated:
		code = http.StatusBadGateway
	case errs.PermissionDenied, errs.ProdLocked, errs.Trust:
		code = http.StatusForbidden
	case errs.NotFound, errs.NotPublished:
		code = http.StatusNotFound
	case errs.Unavailable:
		code = http.StatusServiceUnavailable
	case errs.Internal:
		code = http.StatusInternalServerError
	}
	writeJSON(w, code, map[string]any{"error": e})
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	securityHeaders(w.Header())
	// DNS rebinding protection: the Host must be our literal address.
	if r.Host != s.host {
		http.Error(w, "invalid host", http.StatusMisdirectedRequest)
		return
	}
	// No cross-origin access of any kind.
	if o := r.Header.Get("Origin"); o != "" && o != s.origin {
		http.Error(w, "cross-origin request rejected", http.StatusForbidden)
		return
	}
	if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
		http.Error(w, "cross-site request rejected", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodOptions {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.URL.Path, "/api/") {
		s.static(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if r.Method == http.MethodPost {
		if r.Header.Get("Origin") != s.origin {
			http.Error(w, "missing or invalid Origin", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
			return
		}
	}
	if r.URL.Path == "/api/session" && r.Method == http.MethodPost {
		s.exchange(w, r)
		return
	}
	sess := s.authenticate(r)
	if sess == nil {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": errs.New(errs.Unauthenticated, "no valid UI session").WithHint("run leyna ui again to get a new one-time link")})
		return
	}
	if r.Method == http.MethodPost {
		got := r.Header.Get("X-Leyna-CSRF")
		if subtle.ConstantTimeCompare([]byte(got), []byte(sess.csrf)) != 1 {
			http.Error(w, "CSRF token missing or invalid", http.StatusForbidden)
			return
		}
	}
	s.route(w, r, sess)
}

func (s *server) static(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" {
		name = "index.html"
	}
	types := map[string]string{"index.html": "text/html; charset=utf-8", "app.js": "text/javascript; charset=utf-8", "app.css": "text/css; charset=utf-8", "favicon.svg": "image/svg+xml"}
	ct, ok := types[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(assets, "assets/"+name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	_, _ = w.Write(data)
}

func (s *server) exchange(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	valid := s.bootstrap != "" && time.Now().Before(s.bootExp) && subtle.ConstantTimeCompare([]byte(req.Token), []byte(s.bootstrap)) == 1
	if valid {
		s.bootstrap = "" // single use
	}
	var sess *session
	if valid {
		sess = &session{id: randToken(32), csrf: randToken(32), lastSeen: time.Now(), unlocked: map[string]time.Time{}}
		s.sessions[sess.id] = sess
	}
	s.mu.Unlock()
	if !valid {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": errs.New(errs.Unauthenticated, "this one-time link was already used or has expired").WithHint("run leyna ui again")})
		return
	}
	http.SetCookie(w, &http.Cookie{Name: s.cookie, Value: sess.id, Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, http.StatusOK, map[string]any{"csrf": sess.csrf, "project": s.o.Project, "env": s.o.Env, "revealSeconds": int(s.reveal.Seconds()), "idleMinutes": int(s.idle.Minutes())})
}

func (s *server) authenticate(r *http.Request) *session {
	c, err := r.Cookie(s.cookie)
	if err != nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, ok := s.sessions[c.Value]
	if !ok {
		return nil
	}
	if time.Since(sess.lastSeen) > s.idle {
		delete(s.sessions, c.Value)
		return nil
	}
	sess.lastSeen = time.Now()
	return sess
}

func (s *server) isUnlocked(sess *session, label string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := sess.unlocked[label]
	if !ok || time.Now().After(exp) {
		delete(sess.unlocked, label)
		return false
	}
	return true
}
