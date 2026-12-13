package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/core"
	"github.com/creafexlab/leyna/internal/errs"
	"github.com/creafexlab/leyna/internal/provider"
)

func (s *server) route(w http.ResponseWriter, r *http.Request, sess *session) {
	type handler func(context.Context, *http.Request, *session) (any, error)
	routes := map[string]handler{
		"GET /api/projects":         s.projects,
		"GET /api/session-info":     s.sessionInfo,
		"GET /api/state":            s.state,
		"GET /api/history":          s.history,
		"GET /api/compare":          s.compare,
		"POST /api/unlock":          s.unlock,
		"POST /api/lock":            s.lock,
		"POST /api/reveal":          s.revealValue,
		"POST /api/parse":           s.parse,
		"POST /api/preview":         s.preview,
		"POST /api/publish":         s.publish,
		"POST /api/restore/preview": s.restorePreview,
		"POST /api/restore":         s.restore,
		"POST /api/logout":          s.logout,
	}
	h, ok := routes[r.Method+" "+r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	v, err := h(ctx, r, sess)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return errs.New(errs.Usage, "malformed request")
	}
	return nil
}

type envInfo struct {
	Name       string `json:"name"`
	Production bool   `json:"production"`
	Resource   string `json:"resource"`
}

type projectInfo struct {
	Name     string    `json:"name"`
	Provider string    `json:"provider"`
	Envs     []envInfo `json:"envs"`
}

func (s *server) projects(_ context.Context, _ *http.Request, _ *session) (any, error) {
	var out []projectInfo
	for _, name := range s.ws.Op.ProjectNames() {
		tp := s.ws.Op.Projects[name]
		pi := projectInfo{Name: name, Provider: tp.Provider}
		for _, env := range sortedEnvs(tp.Environments) {
			t, err := s.ws.Resolve(name, env)
			if err != nil {
				continue
			}
			pi.Envs = append(pi.Envs, envInfo{Name: env, Production: t.Production, Resource: t.Ref.String()})
		}
		out = append(out, pi)
	}
	return map[string]any{"projects": out, "current": s.o.Project, "env": s.o.Env}, nil
}

func sortedEnvs[T any](m map[string]T) []string {
	var dev []string
	var rest []string
	for k := range m {
		if k == core.DefaultEnv {
			dev = append(dev, k)
		} else {
			rest = append(rest, k)
		}
	}
	sortStrings(rest)
	return append(dev, rest...)
}

func sortStrings(a []string) {
	for i := 1; i < len(a); i++ {
		for j := i; j > 0 && a[j] < a[j-1]; j-- {
			a[j], a[j-1] = a[j-1], a[j]
		}
	}
}

// target resolves and gates a project/env for this session.
func (s *server) target(sess *session, project, env string, needUnlock bool) (core.Target, error) {
	t, err := s.ws.Resolve(project, env)
	if err != nil {
		return core.Target{}, err
	}
	if t.Production && needUnlock && !s.isUnlocked(sess, t.Label()) {
		return t, errs.Newf(errs.ProdLocked, "%s is production and locked", t.Label()).WithHint("unlock it explicitly first")
	}
	return t, nil
}

func access(err error) string {
	switch errs.CategoryOf(err) {
	case errs.PermissionDenied:
		return "denied"
	case errs.Unauthenticated:
		return "unauthenticated"
	case errs.NotFound:
		return "missing"
	case errs.Unavailable:
		return "offline"
	case errs.ProdLocked:
		return "locked"
	case errs.NotPublished:
		return "unpublished"
	}
	return "error"
}

func (s *server) state(ctx context.Context, r *http.Request, sess *session) (any, error) {
	q := r.URL.Query()
	t, err := s.target(sess, q.Get("project"), q.Get("env"), false)
	if err != nil {
		return nil, err
	}
	res := map[string]any{
		"project": t.Project, "env": t.Env, "production": t.Production, "resource": t.Ref.String(),
		"required": t.Policy.Required, "locked": false,
	}
	if t.Production && !s.isUnlocked(sess, t.Label()) {
		res["locked"] = true
		res["access"] = "locked"
		return res, nil
	}
	m, snap, err := s.ws.ReadSnapshot(ctx, t)
	if err != nil {
		res["access"] = access(err)
		res["error"] = errs.Sanitize(err)
		return res, nil
	}
	res["head"] = snap.Head
	res["published"] = snap.Published()
	res["access"] = "ok"
	if !snap.Published() {
		res["access"] = "unpublished"
	}
	res["names"] = core.Names(t, snap.Bundle)
	res["report"] = t.Policy.Inspect(snap.Bundle)
	res["capabilities"] = m.Capabilities()
	return res, nil
}

type targetReq struct {
	Project string `json:"project"`
	Env     string `json:"env"`
}

func (s *server) unlock(_ context.Context, r *http.Request, sess *session) (any, error) {
	var req struct {
		targetReq
		Confirm string `json:"confirm"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	t, err := s.target(sess, req.Project, req.Env, false)
	if err != nil {
		return nil, err
	}
	if !t.Production {
		return map[string]any{"unlocked": true}, nil
	}
	if req.Confirm != t.Label() {
		return nil, errs.New(errs.Cancelled, "confirmation did not match; production stays locked")
	}
	s.mu.Lock()
	sess.unlocked[t.Label()] = time.Now().Add(s.unlockD)
	s.mu.Unlock()
	return map[string]any{"unlocked": true, "expiresInSeconds": int(s.unlockD.Seconds())}, nil
}

func (s *server) lock(_ context.Context, r *http.Request, sess *session) (any, error) {
	var req targetReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	s.mu.Lock()
	delete(sess.unlocked, req.Project+"/"+req.Env)
	s.mu.Unlock()
	return map[string]any{"locked": true}, nil
}

func (s *server) logout(_ context.Context, _ *http.Request, sess *session) (any, error) {
	s.mu.Lock()
	delete(s.sessions, sess.id)
	s.mu.Unlock()
	return map[string]any{"ok": true}, nil
}

func (s *server) revealValue(ctx context.Context, r *http.Request, sess *session) (any, error) {
	var req struct {
		targetReq
		Version string `json:"version"`
		Name    string `json:"name"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	t, err := s.target(sess, req.Project, req.Env, true)
	if err != nil {
		return nil, err
	}
	if req.Version == "" {
		return nil, errs.New(errs.Usage, "version is required")
	}
	b, err := s.ws.ReadVersion(ctx, t, req.Version)
	if err != nil {
		return nil, err
	}
	v, ok := b.Get(req.Name)
	if !ok {
		return nil, errs.New(errs.NotFound, "no such variable in this revision")
	}
	return map[string]any{"name": req.Name, "value": v, "maskAfterSeconds": int(s.reveal.Seconds())}, nil
}

func (s *server) parse(_ context.Context, r *http.Request, _ *session) (any, error) {
	var req struct {
		Text   string `json:"text"`
		Format string `json:"format"`
	}
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	var b bundle.Bundle
	var err error
	switch req.Format {
	case "json":
		b, err = bundle.ParseJSON([]byte(req.Text), bundle.DefaultMaxBytes)
	case "dotenv", "":
		b, err = bundle.ParseDotenv([]byte(req.Text), bundle.DefaultMaxBytes)
	default:
		return nil, errs.New(errs.Usage, "format must be dotenv or json")
	}
	if err != nil {
		return nil, err
	}
	// The user pasted these values; they are returned once so the browser can
	// hold them as pending edits in memory (never in browser storage).
	return map[string]any{"entries": b.Map(), "names": b.Names()}, nil
}

type changeReq struct {
	targetReq
	Base    provider.Head     `json:"base"`
	Set     map[string]string `json:"set"`
	Unset   []string          `json:"unset"`
	Confirm string            `json:"confirm"`
}

// plan rebuilds the reviewed candidate from the exact base revision the
// browser saw. If the published revision moved, it is a conflict.
func (s *server) plan(ctx context.Context, sess *session, req changeReq, build func(base core.Snapshot) (bundle.Bundle, error)) (core.Plan, error) {
	t, err := s.target(sess, req.Project, req.Env, true)
	if err != nil {
		return core.Plan{}, err
	}
	m, cur, err := s.ws.ReadSnapshot(ctx, t)
	if err != nil {
		return core.Plan{}, err
	}
	if cur.Head.Version != req.Base.Version {
		var base bundle.Bundle
		if req.Base.Version != "" {
			if b, err := m.Read(ctx, t.Ref, req.Base.Version); err == nil {
				base = b
			}
		}
		return core.Plan{}, errs.New(errs.Conflict, "the published revision changed since you loaded this page; your edits are kept").
			WithNames(bundle.Diff(base, cur.Bundle).Affected()).
			WithHint("reload, then review your pending changes again")
	}
	// Same published version as reviewed: use the fresh pointer token.
	base := core.Snapshot{Head: cur.Head, Bundle: cur.Bundle}
	next, err := build(base)
	if err != nil {
		return core.Plan{}, err
	}
	return core.NewPlan(t, m, base, next)
}

func planView(p core.Plan) map[string]any {
	return map[string]any{
		"target": p.Target.Label(), "resource": p.Target.Ref.String(), "production": p.Target.Production,
		"base": p.Base.Head.Version, "summary": p.Summary, "report": p.Report, "noop": p.NoOp(),
	}
}

func applyChanges(req changeReq) func(core.Snapshot) (bundle.Bundle, error) {
	return func(base core.Snapshot) (bundle.Bundle, error) {
		return base.Bundle.Apply(req.Set, req.Unset)
	}
}

func (s *server) preview(ctx context.Context, r *http.Request, sess *session) (any, error) {
	var req changeReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	p, err := s.plan(ctx, sess, req, applyChanges(req))
	if err != nil {
		return nil, err
	}
	return planView(p), nil
}

func (s *server) publish(ctx context.Context, r *http.Request, sess *session) (any, error) {
	var req changeReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	s.edit.Lock()
	defer s.edit.Unlock()
	p, err := s.plan(ctx, sess, req, applyChanges(req))
	if err != nil {
		return nil, err
	}
	if req.Confirm != p.Target.Label() {
		return nil, errs.New(errs.Cancelled, "the confirmation must name the exact target")
	}
	if p.NoOp() {
		return map[string]any{"published": false, "noop": true, "head": p.Base.Head}, nil
	}
	h, err := s.ws.Publish(ctx, p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"published": true, "head": h, "summary": p.Summary}, nil
}

func (s *server) history(ctx context.Context, r *http.Request, sess *session) (any, error) {
	q := r.URL.Query()
	t, err := s.target(sess, q.Get("project"), q.Get("env"), true)
	if err != nil {
		return nil, err
	}
	return s.ws.History(ctx, t, q.Get("cursor"))
}

type restoreReq struct {
	targetReq
	Version string        `json:"version"`
	Base    provider.Head `json:"base"`
	Confirm string        `json:"confirm"`
}

func (s *server) restorePlan(ctx context.Context, sess *session, req restoreReq) (core.Plan, error) {
	if req.Version == "" {
		return core.Plan{}, errs.New(errs.Usage, "version is required")
	}
	var old *bundle.Bundle
	return s.plan(ctx, sess, changeReq{targetReq: req.targetReq, Base: req.Base}, func(base core.Snapshot) (bundle.Bundle, error) {
		if req.Version == base.Head.Version {
			return bundle.Bundle{}, errs.New(errs.Usage, "that version is already published")
		}
		if old == nil {
			t, _ := s.ws.Resolve(req.Project, req.Env)
			b, err := s.ws.ReadVersion(ctx, t, req.Version)
			if err != nil {
				return bundle.Bundle{}, err
			}
			old = &b
		}
		return *old, nil
	})
}

func (s *server) restorePreview(ctx context.Context, r *http.Request, sess *session) (any, error) {
	var req restoreReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	p, err := s.restorePlan(ctx, sess, req)
	if err != nil {
		return nil, err
	}
	return planView(p), nil
}

func (s *server) restore(ctx context.Context, r *http.Request, sess *session) (any, error) {
	var req restoreReq
	if err := decode(r, &req); err != nil {
		return nil, err
	}
	s.edit.Lock()
	defer s.edit.Unlock()
	p, err := s.restorePlan(ctx, sess, req)
	if err != nil {
		return nil, err
	}
	if req.Confirm != p.Target.Label() {
		return nil, errs.New(errs.Cancelled, "the confirmation must name the exact destination")
	}
	if p.NoOp() {
		return map[string]any{"published": false, "noop": true, "head": p.Base.Head}, nil
	}
	h, err := s.ws.Publish(ctx, p)
	if err != nil {
		return nil, err
	}
	return map[string]any{"published": true, "head": h, "summary": p.Summary}, nil
}

func (s *server) compare(ctx context.Context, r *http.Request, sess *session) (any, error) {
	q := r.URL.Query()
	project := q.Get("project")
	lt, err := s.target(sess, project, q.Get("left"), false)
	if err != nil {
		return nil, err
	}
	rt, err := s.target(sess, project, q.Get("right"), false)
	if err != nil {
		return nil, err
	}
	gate := func(t core.Target) *errs.Error {
		if t.Production && !s.isUnlocked(sess, t.Label()) {
			return errs.Newf(errs.ProdLocked, "%s is locked; unlock it to compare", t.Label())
		}
		return nil
	}
	return s.ws.Compare(ctx, lt, rt, gate(lt), gate(rt)), nil
}

// sessionInfo lets an already-authenticated page (after a reload) recover its
// CSRF token. Cross-origin pages cannot read it: there is no CORS, and Host
// and Origin are checked.
func (s *server) sessionInfo(_ context.Context, _ *http.Request, sess *session) (any, error) {
	return map[string]any{"csrf": sess.csrf, "project": s.o.Project, "env": s.o.Env, "revealSeconds": int(s.reveal.Seconds()), "idleMinutes": int(s.idle.Minutes())}, nil
}
