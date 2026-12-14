//go:build unix

package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/creafexlab/leyna/internal/config"
	"github.com/creafexlab/leyna/internal/errs"
)

// Restarter restarts one application and reports health.
type Restarter interface {
	// Restart requests a restart and returns a deployment ID (may be empty
	// for restarters without deployment tracking). errs.Ambiguous means
	// the request may or may not have been accepted.
	Restart(ctx context.Context) (string, error)
	// Wait blocks until the deployment finishes; it returns an error if it
	// failed, was cancelled or did not finish within the timeout.
	Wait(ctx context.Context, deployment string) error
	// FindSince looks for a deployment queued at or after t, to reconcile
	// an ambiguous restart request. ok=false if none was found or the API
	// cannot answer.
	FindSince(ctx context.Context, t time.Time) (deployment string, ok bool)
	// Healthy waits for the health endpoint to succeed within the timeout.
	Healthy(ctx context.Context) error
	// CanRestart reports whether Restart is supported (false: file-only).
	CanRestart() bool
}

// httpClient builds a client with TLS verification and bounded timeouts.
func httpClient() *http.Client {
	tr := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		MaxIdleConns:          4,
		IdleConnTimeout:       60 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
}

// healthChecker polls a health URL.
type healthChecker struct {
	url     string
	timeout time.Duration
	client  *http.Client
	every   time.Duration
}

func (h *healthChecker) Healthy(ctx context.Context) error {
	if h.url == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, h.timeout)
	defer cancel()
	every := h.every
	if every == 0 {
		every = 2 * time.Second
	}
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.url, nil)
		resp, err := h.client.Do(req)
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(resp.Body, 64*1024))
			resp.Body.Close()
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return errs.New(errs.Unavailable, "the application did not become healthy within the health timeout")
		case <-time.After(every):
		}
	}
}

// fileOnly is a Restarter for applications that reload the file themselves.
type fileOnly struct{ healthChecker }

func (fileOnly) Restart(context.Context) (string, error) { return "", nil }
func (fileOnly) Wait(context.Context, string) error      { return nil }
func (fileOnly) FindSince(context.Context, time.Time) (string, bool) {
	return "", false
}
func (fileOnly) CanRestart() bool { return false }

// coolify restarts a Coolify application through its documented API using a
// host-only token file.
type coolify struct {
	healthChecker
	base      string
	uuid      string
	tokenFile string
	deploy    time.Duration
	poll      time.Duration
	allowUser bool
}

func newRestarter(r config.Restart, allowNonRoot bool) Restarter {
	hc := healthChecker{url: r.HealthURL, timeout: r.HealthTimeout.Duration, client: httpClient()}
	if r.Type == "file-only" {
		return &fileOnly{hc}
	}
	return &coolify{healthChecker: hc, base: strings.TrimRight(r.BaseURL, "/"), uuid: r.ApplicationUUID,
		tokenFile: r.TokenFile, deploy: r.DeployTimeout.Duration, poll: 3 * time.Second, allowUser: allowNonRoot}
}

func (c *coolify) CanRestart() bool { return true }

func (c *coolify) token() (string, error) {
	if err := config.CheckRootOwned(c.tokenFile, c.allowUser); err != nil {
		return "", errs.New(errs.Config, "the Coolify token file must be root-owned and not writable by others")
	}
	fi, err := os.Stat(c.tokenFile)
	if err != nil || fi.Mode().Perm()&0o077 != 0 {
		return "", errs.New(errs.Config, "the Coolify token file must have mode 0600 or stricter")
	}
	data, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return "", errs.New(errs.Config, "cannot read the Coolify token file")
	}
	t := strings.TrimSpace(string(data))
	if t == "" || strings.ContainsAny(t, "\r\n") {
		return "", errs.New(errs.Config, "the Coolify token file is empty or malformed")
	}
	return t, nil
}

func (c *coolify) call(ctx context.Context, method, path string, out any) (int, error) {
	tok, err := c.token()
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1"+path, nil)
	if err != nil {
		return 0, errs.New(errs.Internal, "cannot build the Coolify request")
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	resp, err := c.client.Do(req)
	if err != nil {
		if method != http.MethodGet {
			var oe *net.OpError
			if errors.As(err, &oe) && oe.Op == "dial" {
				return 0, errs.New(errs.Unavailable, "cannot reach Coolify")
			}
			return 0, errs.New(errs.Ambiguous, "the Coolify request timed out or lost its connection")
		}
		return 0, errs.New(errs.Unavailable, "cannot reach Coolify")
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return resp.StatusCode, errs.New(errs.PermissionDenied, "Coolify rejected the API token")
	case resp.StatusCode == 404:
		return resp.StatusCode, errs.New(errs.NotFound, "Coolify resource not found")
	case resp.StatusCode == 429:
		return resp.StatusCode, errs.New(errs.Unavailable, "Coolify is rate limiting or its deployment queue is full")
	case resp.StatusCode >= 500 && method != http.MethodGet:
		return resp.StatusCode, errs.New(errs.Ambiguous, "Coolify failed while handling the restart request")
	case resp.StatusCode/100 != 2:
		return resp.StatusCode, errs.Newf(errs.Unavailable, "unexpected Coolify response (HTTP %d)", resp.StatusCode)
	}
	if out != nil && json.NewDecoder(bytes.NewReader(body)).Decode(out) != nil {
		return resp.StatusCode, errs.New(errs.Unavailable, "unexpected Coolify response format")
	}
	return resp.StatusCode, nil
}

func (c *coolify) Restart(ctx context.Context) (string, error) {
	var r struct {
		Message        string `json:"message"`
		DeploymentUUID string `json:"deployment_uuid"`
	}
	if _, err := c.call(ctx, http.MethodPost, "/applications/"+url.PathEscape(c.uuid)+"/restart", &r); err != nil {
		return "", err
	}
	if r.DeploymentUUID == "" {
		return "", errs.New(errs.Ambiguous, "Coolify accepted the restart without returning a deployment ID")
	}
	return r.DeploymentUUID, nil
}

type deployment struct {
	DeploymentUUID string    `json:"deployment_uuid"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"created_at"`
}

func (c *coolify) Wait(ctx context.Context, id string) error {
	if id == "" {
		return errs.New(errs.Ambiguous, "no deployment to track")
	}
	ctx, cancel := context.WithTimeout(ctx, c.deploy)
	defer cancel()
	fails := 0
	for {
		var d deployment
		_, err := c.call(ctx, http.MethodGet, "/deployments/"+url.PathEscape(id), &d)
		if err == nil {
			fails = 0
			switch d.Status {
			case "finished":
				return nil
			case "failed", "cancelled-by-user", "cancelled", "error":
				return errs.Newf(errs.Unavailable, "the Coolify deployment ended with status %q", d.Status)
			}
		} else if fails++; fails > 10 {
			return errs.New(errs.Unavailable, "cannot track the Coolify deployment")
		}
		select {
		case <-ctx.Done():
			return errs.New(errs.Unavailable, "the Coolify deployment did not finish within the deploy timeout")
		case <-time.After(c.poll):
		}
	}
}

func (c *coolify) FindSince(ctx context.Context, t time.Time) (string, bool) {
	var list []deployment
	if _, err := c.call(ctx, http.MethodGet, "/deployments/applications/"+url.PathEscape(c.uuid)+"?skip=0&take=10", &list); err != nil {
		return "", false
	}
	for _, d := range list {
		if !d.CreatedAt.Before(t.Add(-5 * time.Second)) {
			return d.DeploymentUUID, true
		}
	}
	return "", false
}
