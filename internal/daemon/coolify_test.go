//go:build unix

package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
)

func TestCoolifyRestartTracksDeploymentAndHealth(t *testing.T) {
	var polls atomic.Int32
	var healthy atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/applications/app-uuid/restart", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer 1|secret-token" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"message": "Restart request queued.", "deployment_uuid": "dep-1"})
	})
	mux.HandleFunc("GET /api/v1/deployments/dep-1", func(w http.ResponseWriter, r *http.Request) {
		st := "queued"
		switch n := polls.Add(1); {
		case n == 2:
			st = "in_progress"
		case n >= 3:
			st = "finished"
			healthy.Store(true)
		}
		json.NewEncoder(w).Encode(map[string]string{"deployment_uuid": "dep-1", "status": st})
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.WriteHeader(503)
		}
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	tok := filepath.Join(t.TempDir(), "coolify.token")
	os.WriteFile(tok, []byte("1|secret-token\n"), 0o600)
	r := config.Restart{Type: "coolify-application", BaseURL: srv.URL, ApplicationUUID: "app-uuid", TokenFile: tok, HealthURL: srv.URL + "/health",
		DeployTimeout: config.Duration{Duration: 10 * time.Second}, HealthTimeout: config.Duration{Duration: 5 * time.Second}}
	c := newRestarter(r, true).(*coolify)
	c.client = srv.Client()
	c.poll = 10 * time.Millisecond
	c.every = 10 * time.Millisecond
	ctx := context.Background()
	if err := c.Healthy(ctx); err == nil {
		// health before deployment is not required to fail, but our fake is down
		t.Log("health unexpectedly ok before deploy")
	}
	id, err := c.Restart(ctx)
	if err != nil || id != "dep-1" {
		t.Fatalf("restart: %q %v", id, err)
	}
	if err := c.Wait(ctx, id); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if polls.Load() < 3 {
		t.Fatal("a queued deployment was treated as complete")
	}
	if err := c.Healthy(ctx); err != nil {
		t.Fatalf("health: %v", err)
	}

	// Token file protections.
	os.Chmod(tok, 0o644)
	if _, err := c.Restart(ctx); !errs.Is(err, errs.Config) {
		t.Fatalf("readable token file accepted: %v", err)
	}
}

func TestCoolifyFailedDeployment(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/deployments/dep-x", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"status": "failed"})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "t")
	os.WriteFile(tok, []byte("tok"), 0o600)
	c := newRestarter(config.Restart{Type: "coolify-application", BaseURL: srv.URL, ApplicationUUID: "u", TokenFile: tok,
		DeployTimeout: config.Duration{Duration: time.Second}, HealthTimeout: config.Duration{Duration: time.Second}}, true).(*coolify)
	c.client = srv.Client()
	if err := c.Wait(context.Background(), "dep-x"); err == nil {
		t.Fatal("failed deployment reported as success")
	}
}

func TestCoolifyRejectsUntrustedCertificate(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"deployment_uuid": "d"})
	}))
	defer srv.Close()
	tok := filepath.Join(t.TempDir(), "t")
	os.WriteFile(tok, []byte("tok"), 0o600)
	c := newRestarter(config.Restart{Type: "coolify-application", BaseURL: srv.URL, ApplicationUUID: "u", TokenFile: tok,
		DeployTimeout: config.Duration{Duration: time.Second}, HealthTimeout: config.Duration{Duration: time.Second}}, true).(*coolify)
	// Default client verifies TLS: the self-signed test certificate must fail.
	if _, err := c.Restart(context.Background()); err == nil {
		t.Fatal("TLS verification is not enforced")
	}
}
