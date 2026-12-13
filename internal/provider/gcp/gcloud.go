package gcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/creafexlab/leyna/internal/errs"
)

// gcloudTransport invokes the trusted gcloud CLI directly with argument
// arrays (never a shell) and parses captured output in memory. Output is
// never logged; failures are mapped from well-known status words only.
//
// It exists for hosted identities (e.g. Codex Cloud OIDC) that are verified
// to work through supported gcloud operations but not through Go ADC.
type gcloudTransport struct {
	bin string
}

func newGcloud(p string) (*gcloudTransport, error) {
	if p == "" {
		lp, err := exec.LookPath("gcloud")
		if err != nil {
			return nil, errs.New(errs.Config, "gcloud was not found").WithHint("install the Google Cloud CLI or set gcloudPath in the operator profile")
		}
		p = lp
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return nil, errs.New(errs.Config, "cannot resolve the gcloud path")
	}
	fi, err := os.Stat(abs)
	if err != nil || fi.IsDir() || fi.Mode()&0o111 == 0 {
		return nil, errs.New(errs.Config, "the configured gcloud path is not an executable file")
	}
	return &gcloudTransport{bin: abs}, nil
}

func (g *gcloudTransport) run(ctx context.Context, op string, stdin []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	full := append(args, "--format=json", "--quiet", "--verbosity=error")
	cmd := exec.CommandContext(ctx, g.bin, full...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	mutating := op == "add" || op == "patch"
	err := cmd.Run()
	if ctx.Err() != nil {
		if mutating {
			return nil, errs.New(errs.Ambiguous, "gcloud timed out during a write")
		}
		return nil, errs.New(errs.Unavailable, "gcloud timed out")
	}
	if err != nil {
		return nil, mapGcloud(op, stderr.String(), mutating)
	}
	return out.Bytes(), nil
}

func mapGcloud(op, stderr string, mutating bool) error {
	s := strings.ToUpper(stderr)
	switch {
	case strings.Contains(s, "UNAUTHENTICATED") || strings.Contains(s, "REAUTH") || strings.Contains(s, "LOGIN"):
		return errs.New(errs.Unauthenticated, "gcloud has no valid credentials").WithHint("authenticate gcloud for this environment")
	case strings.Contains(s, "PERMISSION_DENIED") || strings.Contains(s, "PERMISSION DENIED"):
		return errs.New(errs.PermissionDenied, "Google Cloud IAM denied the request").
			WithHint("ask for the documented reader or writer role; for production, obtain a temporary grant and retry")
	case strings.Contains(s, "NOT_FOUND"):
		return errs.New(errs.NotFound, "the secret or version does not exist")
	case strings.Contains(s, "FAILED_PRECONDITION") && op == "patch", strings.Contains(s, "ETAG"):
		return errs.New(errs.Conflict, "the secret's ETag changed (another publication won)")
	case strings.Contains(s, "FAILED_PRECONDITION"):
		return errs.New(errs.NotFound, "the version is disabled or destroyed")
	case strings.Contains(s, "ABORTED"):
		return errs.New(errs.Conflict, "the provider reported a concurrent modification")
	case mutating:
		return errs.New(errs.Ambiguous, "gcloud failed during a write; the outcome is unknown")
	default:
		return errs.New(errs.Unavailable, "gcloud failed").WithHint("run leyna doctor")
	}
}

type gcloudSecret struct {
	Etag           string            `json:"etag"`
	VersionAliases map[string]string `json:"versionAliases"`
}

type gcloudVersion struct {
	Name       string    `json:"name"`
	CreateTime time.Time `json:"createTime"`
	State      string    `json:"state"`
}

func (v gcloudVersion) meta() versionMeta {
	return versionMeta{ID: path.Base(v.Name), Created: v.CreateTime, State: v.State}
}

func (g *gcloudTransport) getSecret(ctx context.Context, project, secret string) (secretMeta, error) {
	out, err := g.run(ctx, "get", nil, "secrets", "describe", secret, "--project="+project)
	if err != nil {
		return secretMeta{}, err
	}
	var s gcloudSecret
	if json.Unmarshal(out, &s) != nil {
		return secretMeta{}, errs.New(errs.Unavailable, "unexpected gcloud output")
	}
	return secretMeta{Etag: s.Etag, Aliases: normalizeAliases(s.VersionAliases)}, nil
}

func (g *gcloudTransport) access(ctx context.Context, project, secret, version string) ([]byte, *int64, error) {
	out, err := g.run(ctx, "access", nil, "secrets", "versions", "access", version, "--secret="+secret, "--project="+project)
	if err != nil {
		return nil, nil, err
	}
	var r struct {
		Payload struct {
			Data       string `json:"data"`
			DataCrc32c string `json:"dataCrc32c"`
		} `json:"payload"`
	}
	if json.Unmarshal(out, &r) != nil {
		return nil, nil, errs.New(errs.Unavailable, "unexpected gcloud output")
	}
	data, err := base64.StdEncoding.DecodeString(r.Payload.Data)
	if err != nil {
		// gcloud may use URL-safe base64.
		data, err = base64.URLEncoding.DecodeString(r.Payload.Data)
		if err != nil {
			return nil, nil, errs.New(errs.Validation, "payload is not valid base64")
		}
	}
	var crc *int64
	if r.Payload.DataCrc32c != "" {
		v, err := strconv.ParseInt(r.Payload.DataCrc32c, 10, 64)
		if err == nil {
			crc = &v
		}
	}
	return data, crc, nil
}

func (g *gcloudTransport) addVersion(ctx context.Context, project, secret string, data []byte, _ int64) (versionMeta, error) {
	out, err := g.run(ctx, "add", data, "secrets", "versions", "add", secret, "--project="+project, "--data-file=-")
	if err != nil {
		return versionMeta{}, err
	}
	var v gcloudVersion
	if json.Unmarshal(out, &v) != nil || v.Name == "" {
		return versionMeta{}, errs.New(errs.Ambiguous, "unexpected gcloud output after adding a version")
	}
	return v.meta(), nil
}

func (g *gcloudTransport) patchAliases(ctx context.Context, project, secret string, aliases map[string]string, etag string) (secretMeta, error) {
	// --update-version-aliases merges into the existing map, preserving
	// other aliases; only "current" is sent.
	out, err := g.run(ctx, "patch", nil, "secrets", "update", secret, "--project="+project,
		"--update-version-aliases="+Alias+"="+aliases[Alias], "--etag="+etag)
	if err != nil {
		return secretMeta{}, err
	}
	var s gcloudSecret
	if json.Unmarshal(out, &s) != nil {
		return secretMeta{}, errs.New(errs.Ambiguous, "unexpected gcloud output after the alias update")
	}
	return secretMeta{Etag: s.Etag, Aliases: normalizeAliases(s.VersionAliases)}, nil
}

func (g *gcloudTransport) listVersions(ctx context.Context, project, secret, _ string, pageSize int) ([]versionMeta, string, error) {
	out, err := g.run(ctx, "list", nil, "secrets", "versions", "list", secret, "--project="+project, "--limit="+strconv.Itoa(pageSize), "--sort-by=~createTime")
	if err != nil {
		return nil, "", err
	}
	var vs []gcloudVersion
	if json.Unmarshal(out, &vs) != nil {
		return nil, "", errs.New(errs.Unavailable, "unexpected gcloud output")
	}
	res := make([]versionMeta, 0, len(vs))
	for _, v := range vs {
		res = append(res, v.meta())
	}
	return res, "", nil
}

func (g *gcloudTransport) getVersion(ctx context.Context, project, secret, version string) (versionMeta, error) {
	out, err := g.run(ctx, "getVersion", nil, "secrets", "versions", "describe", version, "--secret="+secret, "--project="+project)
	if err != nil {
		return versionMeta{}, err
	}
	var v gcloudVersion
	if json.Unmarshal(out, &v) != nil {
		return versionMeta{}, errs.New(errs.Unavailable, "unexpected gcloud output")
	}
	return v.meta(), nil
}
