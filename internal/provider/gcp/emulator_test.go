package gcp

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creafexlab/leyna/internal/bundle"
	"github.com/creafexlab/leyna/internal/provider"
	"github.com/creafexlab/leyna/internal/provider/contract"
)

// emulator is a minimal in-process Secret Manager REST emulator. It mirrors
// the documented semantics Leyna depends on: numeric version IDs, PATCH with
// updateMask=version_aliases replacing the alias map, FAILED_PRECONDITION
// (HTTP 400) on ETag mismatch, and CRC32C fields. It is a mock: real GCP
// behavior is validated separately by scripts/live-gcp-test.sh.
type emulator struct {
	mu      sync.Mutex
	secrets map[string]*emuSecret
	fail    map[string]string
	race    map[string]bundle.Bundle
	etagN   int
	calls   map[string]int
	// applyThenDrop applies the next write and then drops the connection.
	applyThenDrop bool
}

type emuSecret struct {
	etag     string
	aliases  map[string]string
	versions []*emuVersion
}

type emuVersion struct {
	id      int
	created time.Time
	state   string
	data    []byte
}

func newEmulator() *emulator {
	return &emulator{secrets: map[string]*emuSecret{}, fail: map[string]string{}, race: map[string]bundle.Bundle{}, calls: map[string]int{}}
}

func (e *emulator) nextEtag() string { e.etagN++; return fmt.Sprintf(`"e%x"`, e.etagN*7919) }

func writeErr(w http.ResponseWriter, code int, status string) {
	w.WriteHeader(code)
	fmt.Fprintf(w, `{"error":{"code":%d,"status":%q,"message":"SENSITIVE-PROVIDER-TEXT"}}`, code, status)
}

func (e *emulator) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := strings.TrimPrefix(r.URL.Path, "/v1/projects/")
	parts := strings.Split(p, "/")
	if len(parts) < 3 || parts[1] != "secrets" {
		writeErr(w, 404, "NOT_FOUND")
		return
	}
	name := parts[0] + "/" + strings.SplitN(parts[2], ":", 2)[0]
	op := ""
	switch {
	case len(parts) == 3 && r.Method == "GET":
		op = "head"
	case len(parts) == 3 && r.Method == "PATCH":
		op = "alias"
	case len(parts) == 3 && strings.HasSuffix(parts[2], ":addVersion"):
		op = "add"
	case len(parts) == 4 && parts[3] == "versions":
		op = "list"
	case len(parts) == 5 && strings.HasSuffix(parts[4], ":access"):
		op = "read"
	case len(parts) == 5:
		op = "getVersion"
	}
	e.calls[op]++
	if kind, ok := e.fail[op]; ok {
		delete(e.fail, op)
		switch kind {
		case "timeout", "timeout-after":
			if kind == "timeout-after" {
				e.fail = map[string]string{}
				e.applyThenDrop = true
				break
			}
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		case "unauthenticated":
			writeErr(w, 401, "UNAUTHENTICATED")
			return
		default:
			writeErr(w, 403, "PERMISSION_DENIED")
			return
		}
	}
	s, ok := e.secrets[name]
	if !ok {
		writeErr(w, 404, "NOT_FOUND")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch op {
	case "head":
		json.NewEncoder(w).Encode(map[string]any{"name": "projects/" + name, "etag": s.etag, "versionAliases": s.aliases})
	case "alias":
		if r.URL.Query().Get("updateMask") != "version_aliases" {
			writeErr(w, 400, "INVALID_ARGUMENT")
			return
		}
		var body struct {
			VersionAliases map[string]string `json:"versionAliases"`
			Etag           string            `json:"etag"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if body.Etag != "" && body.Etag != s.etag {
			writeErr(w, 400, "FAILED_PRECONDITION")
			return
		}
		// Documented ambiguity: assume PATCH replaces the whole map.
		s.aliases = map[string]string{}
		for k, v := range body.VersionAliases {
			s.aliases[k] = v
		}
		s.etag = e.nextEtag()
		json.NewEncoder(w).Encode(map[string]any{"name": "projects/" + name, "etag": s.etag, "versionAliases": s.aliases})
	case "add":
		var body struct {
			Payload struct {
				Data       string `json:"data"`
				DataCrc32c string `json:"dataCrc32c"`
			} `json:"payload"`
		}
		b, _ := io.ReadAll(r.Body)
		json.Unmarshal(b, &body)
		data, _ := base64.StdEncoding.DecodeString(body.Payload.Data)
		if len(data) > MaxPayloadBytes {
			writeErr(w, 400, "INVALID_ARGUMENT")
			return
		}
		if body.Payload.DataCrc32c != strconv.FormatInt(crc32c(data), 10) {
			writeErr(w, 400, "INVALID_ARGUMENT")
			return
		}
		v := &emuVersion{id: len(s.versions) + 1, created: time.Now().UTC(), state: "ENABLED", data: data}
		s.versions = append(s.versions, v)
		// Pessimistic assumption: adding a version changes the Secret ETag.
		s.etag = e.nextEtag()
		if e.applyThenDrop {
			e.applyThenDrop = false
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			conn.Close()
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"name": fmt.Sprintf("projects/%s/versions/%d", name, v.id), "state": v.state, "createTime": v.created, "clientSpecifiedPayloadChecksum": true})
		if wb, ok := e.race[name]; ok {
			delete(e.race, name)
			d := wb.Marshal()
			wv := &emuVersion{id: len(s.versions) + 1, created: time.Now().UTC(), state: "ENABLED", data: d}
			s.versions = append(s.versions, wv)
			s.aliases["current"] = strconv.Itoa(wv.id)
			s.etag = e.nextEtag()
		}
	case "list":
		var out []map[string]any
		for i := len(s.versions) - 1; i >= 0; i-- {
			v := s.versions[i]
			out = append(out, map[string]any{"name": fmt.Sprintf("projects/%s/versions/%d", name, v.id), "state": v.state, "createTime": v.created})
		}
		json.NewEncoder(w).Encode(map[string]any{"versions": out})
	case "read", "getVersion":
		id := strings.SplitN(parts[4], ":", 2)[0]
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || n > len(s.versions) {
			writeErr(w, 404, "NOT_FOUND")
			return
		}
		v := s.versions[n-1]
		if op == "getVersion" {
			json.NewEncoder(w).Encode(map[string]any{"name": fmt.Sprintf("projects/%s/versions/%d", name, v.id), "state": v.state, "createTime": v.created})
			return
		}
		if v.state != "ENABLED" {
			writeErr(w, 400, "FAILED_PRECONDITION")
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"name": fmt.Sprintf("projects/%s/versions/%d", name, v.id), "payload": map[string]string{"data": base64.StdEncoding.EncodeToString(v.data), "dataCrc32c": strconv.FormatInt(crc32c(v.data), 10)}})
	default:
		writeErr(w, 404, "NOT_FOUND")
	}
}

type emuHarness struct {
	e   *emulator
	a   *Adapter
	n   int
	srv *httptest.Server
}

func (h *emuHarness) Manager() provider.Manager { return h.a }
func (h *emuHarness) NewSecret(t *testing.T) provider.Ref {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	h.n++
	id := fmt.Sprintf("s%d", h.n)
	h.e.secrets["test-project/"+id] = &emuSecret{etag: h.e.nextEtag(), aliases: map[string]string{"other": "keep"}}
	return provider.Ref{Provider: "gcp", ProjectID: "test-project", Secret: id}
}
func (h *emuHarness) MissingRef() provider.Ref {
	return provider.Ref{Provider: "gcp", ProjectID: "test-project", Secret: "missing"}
}
func (h *emuHarness) AddUnpublished(t *testing.T, ref provider.Ref, data []byte) string {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	s := h.e.secrets[ref.ProjectID+"/"+ref.Secret]
	v := &emuVersion{id: len(s.versions) + 1, created: time.Now(), state: "ENABLED", data: data}
	s.versions = append(s.versions, v)
	return strconv.Itoa(v.id)
}
func (h *emuHarness) Disable(t *testing.T, ref provider.Ref, v string) {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	n, _ := strconv.Atoi(v)
	h.e.secrets[ref.ProjectID+"/"+ref.Secret].versions[n-1].state = "DISABLED"
}
func (h *emuHarness) RemoveAlias(t *testing.T, ref provider.Ref) {
	h.e.mu.Lock()
	defer h.e.mu.Unlock()
	s := h.e.secrets[ref.ProjectID+"/"+ref.Secret]
	delete(s.aliases, "current")
	s.etag = h.e.nextEtag()
}
func (h *emuHarness) RaceNextPublish(t *testing.T, ref provider.Ref, w bundle.Bundle) {
	h.e.mu.Lock()
	h.e.race[ref.ProjectID+"/"+ref.Secret] = w
	h.e.mu.Unlock()
}
func (h *emuHarness) FailNext(op, kind string) {
	h.e.mu.Lock()
	h.e.fail[op] = kind
	h.e.mu.Unlock()
}
func (h *emuHarness) BogusVersion() string { return "999" }

func newEmuHarness(t *testing.T) *emuHarness {
	e := newEmulator()
	srv := httptest.NewServer(e)
	t.Cleanup(srv.Close)
	return &emuHarness{e: e, a: NewWithHTTP(srv.URL+"/v1", srv.Client()), srv: srv}
}

func TestContractRESTEmulator(t *testing.T) { contract.Run(t, newEmuHarness(t)) }

func TestAmbiguousAddIsReconciled(t *testing.T) {
	h := newEmuHarness(t)
	ref := h.NewSecret(t)
	ctx := t.Context()
	base, _ := h.a.Head(ctx, ref)
	h.FailNext("add", "timeout-after")
	head, err := h.a.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"}))
	if err != nil {
		t.Fatalf("reconciliation failed: %v", err)
	}
	if h.e.calls["add"] != 1 {
		t.Fatalf("version creation repeated: %d", h.e.calls["add"])
	}
	if head.Version != "1" {
		t.Fatalf("unexpected head %+v", head)
	}
}

func TestOtherAliasesPreservedAndErrorsSanitized(t *testing.T) {
	h := newEmuHarness(t)
	ref := h.NewSecret(t)
	ctx := t.Context()
	base, _ := h.a.Head(ctx, ref)
	if _, err := h.a.Publish(ctx, ref, base, bundle.MustFromMap(map[string]string{"A": "1"})); err != nil {
		t.Fatal(err)
	}
	if h.e.secrets["test-project/"+ref.Secret].aliases["other"] != "keep" {
		t.Fatal("other alias dropped")
	}
	h.FailNext("head", "denied")
	_, err := h.a.Head(ctx, ref)
	if err == nil || strings.Contains(err.Error(), "SENSITIVE") {
		t.Fatalf("provider text leaked: %v", err)
	}
}
