package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/fake"
)

const canary = "LEYNA_CANARY_ui_51d0c3"

type harness struct {
	t      *testing.T
	base   string
	token  string
	client *http.Client
	csrf   string
	store  *fake.Store
}

func start(t *testing.T) *harness {
	op := &config.Operator{Schema: 1, Projects: map[string]config.TrustedProject{
		"app": {Provider: "fake", ProjectID: "ns", Environments: map[string]config.TrustedEnv{
			"dev": {Secret: "app-dev"}, "prod": {Secret: "app-prod", Production: true},
		}},
	}}
	op.UI.IdleMinutes = 1
	s := fake.NewMemory()
	for _, sec := range []string{"app-dev", "app-prod"} {
		ref := provider.Ref{Provider: "fake", ProjectID: "ns", Secret: sec}
		s.Create(ref)
		h, _ := s.Head(context.Background(), ref)
		s.Publish(context.Background(), ref, h, bundle.MustFromMap(map[string]string{"DATABASE_URL": canary + "-" + sec, "PLAIN": "x"}))
	}
	ws := core.NewWorkspace(op, nil)
	ws.Open = func(context.Context, *config.Operator, config.TrustedProject) (provider.Manager, error) {
		return s, nil
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, store: s}
	ready := make(chan string, 1)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go Serve(ctx, Options{Workspace: ws, Project: "app", Env: "dev", Log: io.Discard, Listener: ln, Ready: func(u string) { ready <- u }})
	u := <-ready
	h.base = strings.SplitN(u, "/#", 2)[0]
	h.token = strings.SplitN(u, "#k=", 2)[1]
	jar, _ := cookiejar.New(nil)
	h.client = &http.Client{Jar: jar, Timeout: 5 * time.Second}
	return h
}

func (h *harness) do(method, path string, body any, hdr map[string]string) (int, map[string]any, http.Header) {
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, h.base+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if method == "POST" {
		req.Header.Set("Origin", h.base)
		req.Header.Set("X-Leyna-CSRF", h.csrf)
	}
	for k, v := range hdr {
		if v == "" {
			req.Header.Del(k)
		} else {
			req.Header.Set(k, v)
		}
		if k == "Host" {
			req.Host = v
		}
	}
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]any{"_raw": string(raw)}
	}
	m["_body"] = string(raw)
	return resp.StatusCode, m, resp.Header
}

func (h *harness) login() {
	code, m, hdr := h.do("POST", "/api/session", map[string]string{"token": h.token}, nil)
	if code != 200 {
		h.t.Fatalf("login failed: %d %v", code, m)
	}
	h.csrf = m["csrf"].(string)
	sc := hdr.Get("Set-Cookie")
	if !strings.Contains(sc, "HttpOnly") || !strings.Contains(sc, "SameSite=Strict") {
		h.t.Fatalf("cookie flags missing: %s", sc)
	}
}

func TestBootstrapIsSingleUseAndUnauthenticatedIsRejected(t *testing.T) {
	h := start(t)
	if code, _, _ := h.do("GET", "/api/projects", nil, nil); code != 401 {
		t.Fatalf("unauthenticated request allowed: %d", code)
	}
	h.login()
	code, _, _ := h.do("POST", "/api/session", map[string]string{"token": h.token}, nil)
	if code != 401 {
		t.Fatal("bootstrap token reused")
	}
	if code, _, _ := h.do("GET", "/api/projects", nil, nil); code != 200 {
		t.Fatal("session not working")
	}
}

func TestHostOriginAndCSRF(t *testing.T) {
	h := start(t)
	h.login()
	// DNS rebinding: a foreign Host header is refused even with a session.
	if code, _, _ := h.do("GET", "/api/projects", nil, map[string]string{"Host": "evil.example:80"}); code == 200 {
		t.Fatal("foreign Host accepted")
	}
	if code, _, _ := h.do("GET", "/", nil, map[string]string{"Host": "localhost" + h.base[len("http://127.0.0.1"):]}); code == 200 {
		t.Fatal("non-literal host accepted")
	}
	body := map[string]any{"project": "app", "env": "dev", "version": "x", "name": "DATABASE_URL"}
	if code, _, _ := h.do("POST", "/api/reveal", body, map[string]string{"Origin": "http://evil.example"}); code != 403 {
		t.Fatalf("cross-origin POST allowed: %d", code)
	}
	if code, _, _ := h.do("POST", "/api/reveal", body, map[string]string{"Origin": ""}); code != 403 {
		t.Fatalf("POST without Origin allowed: %d", code)
	}
	if code, _, _ := h.do("POST", "/api/reveal", body, map[string]string{"X-Leyna-CSRF": "wrong"}); code != 403 {
		t.Fatalf("bad CSRF allowed: %d", code)
	}
	if code, _, _ := h.do("POST", "/api/reveal", body, map[string]string{"Content-Type": "text/plain"}); code != 415 {
		t.Fatalf("non-JSON POST allowed: %d", code)
	}
	_, _, hdr := h.do("GET", "/api/projects", nil, nil)
	if hdr.Get("Access-Control-Allow-Origin") != "" || hdr.Get("Cache-Control") != "no-store" || !strings.Contains(hdr.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatalf("headers: %v", hdr)
	}
}

func TestMaskedStateRevealAndProdLock(t *testing.T) {
	h := start(t)
	h.login()
	_, st, _ := h.do("GET", "/api/state?project=app&env=dev", nil, nil)
	if strings.Contains(st["_body"].(string), canary) {
		t.Fatal("initial state contains a value")
	}
	head := st["head"].(map[string]any)
	code, rv, _ := h.do("POST", "/api/reveal", map[string]any{"project": "app", "env": "dev", "version": head["version"], "name": "DATABASE_URL"}, nil)
	if code != 200 || rv["value"] != canary+"-app-dev" {
		t.Fatalf("reveal failed: %d %v", code, rv)
	}
	// Production is locked: state does not fetch, reveal is refused.
	_, pst, _ := h.do("GET", "/api/state?project=app&env=prod", nil, nil)
	if pst["locked"] != true || strings.Contains(pst["_body"].(string), canary) {
		t.Fatalf("prod not locked: %v", pst)
	}
	reads := h.store.ReadCalls.Load()
	h.do("GET", "/api/compare?project=app&left=dev&right=prod", nil, nil)
	code, _, _ = h.do("POST", "/api/reveal", map[string]any{"project": "app", "env": "prod", "version": "x", "name": "DATABASE_URL"}, nil)
	if code != 403 {
		t.Fatalf("locked prod reveal: %d", code)
	}
	if code, _, _ := h.do("POST", "/api/unlock", map[string]any{"project": "app", "env": "prod", "confirm": "yes"}, nil); code == 200 {
		t.Fatal("unlock without exact confirmation")
	}
	if h.store.ReadCalls.Load() != reads+1 { // only the dev side of the comparison
		t.Fatalf("prod fetched while locked (%d reads)", h.store.ReadCalls.Load()-reads)
	}
	if code, _, _ := h.do("POST", "/api/unlock", map[string]any{"project": "app", "env": "prod", "confirm": "app/prod"}, nil); code != 200 {
		t.Fatal("unlock failed")
	}
	_, pst, _ = h.do("GET", "/api/state?project=app&env=prod", nil, nil)
	if pst["locked"] == true || strings.Contains(pst["_body"].(string), canary) {
		t.Fatal("unlocked prod state must still be masked")
	}
}

func TestPublishConflictAndConfirm(t *testing.T) {
	h := start(t)
	h.login()
	_, st, _ := h.do("GET", "/api/state?project=app&env=dev", nil, nil)
	base := st["head"]
	edit := map[string]any{"project": "app", "env": "dev", "base": base, "set": map[string]string{"NEW": "multi\nline $X"}, "unset": []string{"PLAIN"}, "confirm": "wrong"}
	if code, _, _ := h.do("POST", "/api/publish", edit, nil); code == 200 {
		t.Fatal("published without naming the target")
	}
	code, pv, _ := h.do("POST", "/api/preview", edit, nil)
	if code != 200 || strings.Contains(pv["_body"].(string), "multi") {
		t.Fatalf("preview: %d %v", code, pv)
	}
	edit["confirm"] = "app/dev"
	if code, r, _ := h.do("POST", "/api/publish", edit, nil); code != 200 || r["published"] != true {
		t.Fatalf("publish: %d %v", code, r)
	}
	// A second editor based on the old revision gets a conflict.
	stale := map[string]any{"project": "app", "env": "dev", "base": base, "set": map[string]string{"PLAIN": "y"}, "confirm": "app/dev"}
	code, r, _ := h.do("POST", "/api/publish", stale, nil)
	if code != 409 {
		t.Fatalf("stale publish not rejected: %d %v", code, r)
	}
	if !strings.Contains(r["_body"].(string), "NEW") || strings.Contains(r["_body"].(string), "multi") {
		t.Fatalf("conflict must list changed names only: %s", r["_body"])
	}
	// Prod publish needs unlock and the typed label.
	_, _, _ = h.do("POST", "/api/unlock", map[string]any{"project": "app", "env": "prod", "confirm": "app/prod"}, nil)
	_, pst, _ := h.do("GET", "/api/state?project=app&env=prod", nil, nil)
	pe := map[string]any{"project": "app", "env": "prod", "base": pst["head"], "set": map[string]string{"X": "1"}, "confirm": "app/dev"}
	if code, _, _ := h.do("POST", "/api/publish", pe, nil); code == 200 {
		t.Fatal("prod publish accepted with the wrong target confirmation")
	}
}

func TestStaticAssetsHaveNoThirdPartyReferences(t *testing.T) {
	for _, n := range []string{"index.html", "app.js", "app.css"} {
		data, err := assets.ReadFile("assets/" + n)
		if err != nil {
			t.Fatal(err)
		}
		s := string(data)
		if strings.Contains(s, "http://") || strings.Contains(s, "https://") || strings.Contains(s, "localStorage") || strings.Contains(s, "sessionStorage") || strings.Contains(s, "indexedDB") || strings.Contains(s, "innerHTML") {
			t.Errorf("%s references remote content, browser storage or innerHTML", n)
		}
	}
}

func TestLogoutEndsSession(t *testing.T) {
	h := start(t)
	h.login()
	if code, _, _ := h.do("POST", "/api/logout", map[string]any{}, nil); code != 200 {
		t.Fatal("logout failed")
	}
	if code, _, _ := h.do("GET", "/api/projects", nil, nil); code != 401 {
		t.Fatal("session survived logout")
	}
}

func TestIdleExpiryUnit(t *testing.T) {
	s := &server{idle: time.Minute, sessions: map[string]*session{"a": {id: "a", lastSeen: time.Now().Add(-2 * time.Minute)}}, cookie: "c"}
	r, _ := http.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "c", Value: "a"})
	if s.authenticate(r) != nil {
		t.Fatal("idle session accepted")
	}
	if len(s.sessions) != 0 {
		t.Fatal("expired session not removed")
	}
}
