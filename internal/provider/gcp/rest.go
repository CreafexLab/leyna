package gcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/creafexlab/leyna/internal/errs"
)

const (
	defaultEndpoint = "https://secretmanager.googleapis.com/v1"
	cloudScope      = "https://www.googleapis.com/auth/cloud-platform"
	maxResponse     = 1 << 20
)

type restTransport struct {
	endpoint     string
	client       *http.Client
	quotaProject string
}

// Options configures the adapter. It never carries credentials.
type Options struct {
	// Credentials is "adc" (default) or "gcloud".
	Credentials  string
	GcloudPath   string
	QuotaProject string
}

// CredentialInfo describes the identity source without secrets.
type CredentialInfo struct {
	Source string `json:"source"` // adc or gcloud
	Type   string `json:"type"`   // authorized_user, service_account, external_account, metadata, ...
	File   string `json:"file,omitempty"`
}

// New creates an adapter using Application Default Credentials or the
// trusted gcloud CLI.
func New(ctx context.Context, o Options) (*Adapter, CredentialInfo, error) {
	switch o.Credentials {
	case "", "adc":
		creds, err := google.FindDefaultCredentials(ctx, cloudScope)
		if err != nil {
			return nil, CredentialInfo{Source: "adc"}, errs.New(errs.Unauthenticated, "no Google Application Default Credentials found").
				WithHint("run gcloud auth application-default login, or attach a workload identity")
		}
		info := CredentialInfo{Source: "adc", Type: credType(creds.JSON)}
		client := oauth2.NewClient(ctx, creds.TokenSource)
		client.Timeout = 30 * time.Second
		return &Adapter{t: &restTransport{endpoint: defaultEndpoint, client: client, quotaProject: o.QuotaProject}, supportsPaging: true}, info, nil
	case "gcloud":
		g, err := newGcloud(o.GcloudPath)
		if err != nil {
			return nil, CredentialInfo{Source: "gcloud"}, err
		}
		return &Adapter{t: g}, CredentialInfo{Source: "gcloud", Type: "gcloud", File: g.bin}, nil
	default:
		return nil, CredentialInfo{}, errs.New(errs.Config, "unknown credentials source")
	}
}

// NewWithHTTP creates a REST adapter for tests against a fake endpoint.
func NewWithHTTP(endpoint string, client *http.Client) *Adapter {
	return &Adapter{t: &restTransport{endpoint: endpoint, client: client}, supportsPaging: true}
}

func credType(js []byte) string {
	if len(js) == 0 {
		return "metadata"
	}
	var v struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(js, &v) != nil || v.Type == "" {
		return "unknown"
	}
	return v.Type
}

type apiError struct {
	Error struct {
		Code   int    `json:"code"`
		Status string `json:"status"`
	} `json:"error"`
}

// mapHTTP converts an HTTP failure to a sanitized error. The provider's
// message text is deliberately discarded.
func mapHTTP(op string, code int, body []byte, mutating bool) error {
	var ae apiError
	_ = json.Unmarshal(body, &ae)
	st := ae.Error.Status
	switch {
	case code == 401 || st == "UNAUTHENTICATED":
		return errs.New(errs.Unauthenticated, "Google rejected the credentials").
			WithHint("refresh them with gcloud auth application-default login, or check the workload identity configuration")
	case code == 403 || st == "PERMISSION_DENIED":
		return errs.New(errs.PermissionDenied, "Google Cloud IAM denied the request").
			WithHint("verify the GCP project ID and Secret Manager API, and ensure you hold the reader or writer role (for production, obtain a temporary grant such as Google PAM)")
	case code == 404 || st == "NOT_FOUND":
		return errs.New(errs.NotFound, "the secret or version does not exist").
			WithHint("provision the secret first; see docs/gcp-iam.md")
	case st == "FAILED_PRECONDITION" && op == "patch":
		return errs.New(errs.Conflict, "the secret's ETag changed (another publication won)")
	case st == "FAILED_PRECONDITION" && op == "access":
		return errs.New(errs.NotFound, "the version is disabled or destroyed")
	case code == 409 || st == "ABORTED":
		return errs.New(errs.Conflict, "the provider reported a concurrent modification")
	case code == 429 || st == "RESOURCE_EXHAUSTED":
		return errs.New(errs.Unavailable, "Secret Manager quota exceeded; retry later")
	case code >= 500:
		if mutating {
			return errs.New(errs.Ambiguous, "the provider failed while processing a write")
		}
		return errs.New(errs.Unavailable, "Secret Manager is temporarily unavailable")
	case code == 400:
		return errs.New(errs.Validation, "Secret Manager rejected the request as invalid")
	default:
		return errs.Newf(errs.Unavailable, "unexpected Secret Manager response (HTTP %d)", code)
	}
}

func transportErr(err error, mutating bool) error {
	var re *oauth2.RetrieveError
	if errors.As(err, &re) {
		return errs.New(errs.Unauthenticated, "could not obtain a Google access token").
			WithHint("refresh credentials with gcloud auth application-default login")
	}
	if errors.Is(err, context.Canceled) {
		return errs.New(errs.Cancelled, "request cancelled")
	}
	var ne net.Error
	if mutating && (errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) || !isDialError(err)) {
		return errs.New(errs.Ambiguous, "the write request timed out or lost its connection")
	}
	return errs.New(errs.Unavailable, "cannot reach Secret Manager").WithHint("check network access to secretmanager.googleapis.com and oauth2.googleapis.com")
}

func isDialError(err error) bool {
	var oe *net.OpError
	return errors.As(err, &oe) && oe.Op == "dial"
}

func (t *restTransport) do(ctx context.Context, op, method, p string, query url.Values, body any, out any) error {
	u := t.endpoint + p
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return errs.Wrap(errs.Internal, err, "cannot encode request")
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return errs.Wrap(errs.Internal, err, "cannot build request")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if t.quotaProject != "" {
		req.Header.Set("x-goog-user-project", t.quotaProject)
	}
	mutating := method != http.MethodGet
	resp, err := t.client.Do(req)
	if err != nil {
		return transportErr(err, mutating)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return transportErr(err, mutating)
	}
	if resp.StatusCode/100 != 2 {
		return mapHTTP(op, resp.StatusCode, data, mutating)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return errs.New(errs.Unavailable, "unexpected Secret Manager response format")
		}
	}
	return nil
}

func secretPath(project, secret string) string {
	return "/projects/" + url.PathEscape(project) + "/secrets/" + url.PathEscape(secret)
}

type restSecret struct {
	Etag           string            `json:"etag"`
	VersionAliases map[string]string `json:"versionAliases"`
}

type restVersion struct {
	Name                           string    `json:"name"`
	CreateTime                     time.Time `json:"createTime"`
	State                          string    `json:"state"`
	ClientSpecifiedPayloadChecksum bool      `json:"clientSpecifiedPayloadChecksum"`
}

func (v restVersion) meta() versionMeta {
	return versionMeta{ID: path.Base(v.Name), Created: v.CreateTime, State: v.State}
}

func normalizeAliases(m map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (t *restTransport) getSecret(ctx context.Context, project, secret string) (secretMeta, error) {
	var s restSecret
	if err := t.do(ctx, "get", http.MethodGet, secretPath(project, secret), nil, nil, &s); err != nil {
		return secretMeta{}, err
	}
	return secretMeta{Etag: s.Etag, Aliases: normalizeAliases(s.VersionAliases)}, nil
}

type restPayload struct {
	Data       string `json:"data"`
	DataCrc32c string `json:"dataCrc32c,omitempty"`
}

func (t *restTransport) access(ctx context.Context, project, secret, version string) ([]byte, *int64, error) {
	var r struct {
		Payload restPayload `json:"payload"`
	}
	p := secretPath(project, secret) + "/versions/" + url.PathEscape(version) + ":access"
	if err := t.do(ctx, "access", http.MethodGet, p, nil, nil, &r); err != nil {
		return nil, nil, err
	}
	data, err := base64.StdEncoding.DecodeString(r.Payload.Data)
	if err != nil {
		return nil, nil, errs.New(errs.Validation, "payload is not valid base64")
	}
	var crc *int64
	if r.Payload.DataCrc32c != "" {
		v, err := strconv.ParseInt(r.Payload.DataCrc32c, 10, 64)
		if err != nil {
			return nil, nil, errs.New(errs.Validation, "payload checksum is malformed")
		}
		crc = &v
	}
	return data, crc, nil
}

func (t *restTransport) addVersion(ctx context.Context, project, secret string, data []byte, crc int64) (versionMeta, error) {
	body := map[string]any{"payload": restPayload{Data: base64.StdEncoding.EncodeToString(data), DataCrc32c: strconv.FormatInt(crc, 10)}}
	var v restVersion
	if err := t.do(ctx, "add", http.MethodPost, secretPath(project, secret)+":addVersion", nil, body, &v); err != nil {
		return versionMeta{}, err
	}
	if !v.ClientSpecifiedPayloadChecksum {
		return versionMeta{}, errs.New(errs.Validation, "Secret Manager did not confirm the payload checksum; the candidate was not published")
	}
	return v.meta(), nil
}

func (t *restTransport) patchAliases(ctx context.Context, project, secret string, aliases map[string]string, etag string) (secretMeta, error) {
	q := url.Values{"updateMask": {"version_aliases"}}
	body := map[string]any{"versionAliases": aliases, "etag": etag}
	var s restSecret
	if err := t.do(ctx, "patch", http.MethodPatch, secretPath(project, secret), q, body, &s); err != nil {
		return secretMeta{}, err
	}
	return secretMeta{Etag: s.Etag, Aliases: normalizeAliases(s.VersionAliases)}, nil
}

func (t *restTransport) listVersions(ctx context.Context, project, secret, pageToken string, pageSize int) ([]versionMeta, string, error) {
	q := url.Values{"pageSize": {strconv.Itoa(pageSize)}}
	if pageToken != "" {
		if len(pageToken) > 1024 || strings.ContainsAny(pageToken, "\r\n") {
			return nil, "", errs.New(errs.Usage, "invalid history cursor")
		}
		q.Set("pageToken", pageToken)
	}
	var r struct {
		Versions      []restVersion `json:"versions"`
		NextPageToken string        `json:"nextPageToken"`
	}
	if err := t.do(ctx, "list", http.MethodGet, secretPath(project, secret)+"/versions", q, nil, &r); err != nil {
		return nil, "", err
	}
	out := make([]versionMeta, 0, len(r.Versions))
	for _, v := range r.Versions {
		out = append(out, v.meta())
	}
	return out, r.NextPageToken, nil
}

func (t *restTransport) getVersion(ctx context.Context, project, secret, version string) (versionMeta, error) {
	var v restVersion
	if err := t.do(ctx, "getVersion", http.MethodGet, secretPath(project, secret)+"/versions/"+url.PathEscape(version), nil, nil, &v); err != nil {
		return versionMeta{}, err
	}
	return v.meta(), nil
}
