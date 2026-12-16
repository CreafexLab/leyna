package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const good = `schema: 1
project: simple-post
provider: gcp
settings:
  projectId: example-infrastructure
environments:
  dev:
    secret: simple-post-dev
  prod:
    secret: simple-post-prod
required:
  - DATABASE_URL
  - STRIPE_SECRET_KEY
`

func TestParseRepoNormativeExample(t *testing.T) {
	r, err := ParseRepo([]byte(good))
	if err != nil {
		t.Fatal(err)
	}
	if r.Project != "simple-post" || r.Environments["prod"].Secret != "simple-post-prod" || len(r.Required) != 2 {
		t.Fatalf("parsed %+v", r)
	}
}

func TestParseRepoRejectsUntrustedInput(t *testing.T) {
	cases := map[string]string{
		"unknown field":     good + "hooks: [x]\n",
		"endpoint field":    strings.Replace(good, "projectId: example-infrastructure", "projectId: example-infrastructure\n  endpoint: https://evil", 1),
		"duplicate key":     strings.Replace(good, "project: simple-post", "project: simple-post\nproject: other", 1),
		"schema 2":          strings.Replace(good, "schema: 1", "schema: 2", 1),
		"anchor":            strings.Replace(good, "  dev:\n    secret: simple-post-dev", "  dev: &d\n    secret: simple-post-dev\n  stage: *d", 1),
		"two documents":     good + "---\nschema: 1\n",
		"bad project id":    strings.Replace(good, "example-infrastructure", "Example_Infra", 1),
		"domain project":    strings.Replace(good, "example-infrastructure", "example.com:proj", 1),
		"path in secret":    strings.Replace(good, "simple-post-dev", "../other", 1),
		"flag-like secret":  strings.Replace(good, "simple-post-dev", "-oops", 1),
		"bad env name":      strings.Replace(good, "  dev:", "  Dev:", 1),
		"same secret twice": strings.Replace(good, "simple-post-prod", "simple-post-dev", 1),
		"reserved required": strings.Replace(good, "- DATABASE_URL", "- LD_PRELOAD", 1),
		"command":           good + "command: rm -rf /\n",
		"unknown provider":  strings.Replace(good, "provider: gcp", "provider: http", 1),
		"custom tag":        strings.Replace(good, "project: simple-post", "project: !!binary c2ltcGxl", 1),
		"oversized":         good + "# " + strings.Repeat("x", MaxRepoConfigBytes) + "\n",
	}
	for name, in := range cases {
		if _, err := ParseRepo([]byte(in)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFindRepoStopsAtGitRoot(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	sub := filepath.Join(repo, "apps", "web")
	os.MkdirAll(sub, 0o755)
	os.Mkdir(filepath.Join(repo, ".git"), 0o755)
	// A leyna.yaml above the Git root must not be used.
	os.WriteFile(filepath.Join(root, RepoFileName), []byte(good), 0o644)
	if _, err := FindRepo(sub); err == nil {
		t.Fatal("found a leyna.yaml outside the Git root")
	}
	os.WriteFile(filepath.Join(repo, RepoFileName), []byte(good), 0o644)
	p, err := FindRepo(sub)
	if err != nil || p != filepath.Join(repo, RepoFileName) {
		t.Fatalf("got %q %v", p, err)
	}
}

func TestTrustBindsToResourceAndRenameKeepsProd(t *testing.T) {
	op := &Operator{Schema: 1}
	r, _ := ParseRepo([]byte(good))
	if st, _ := op.CheckTrust(r); st != Untrusted {
		t.Fatal("new mapping must be untrusted")
	}
	op.Trust(r, map[string]bool{"prod": true})
	if st, _ := op.CheckTrust(r); st != Trusted {
		t.Fatal("trusted mapping not recognized")
	}
	// A repository renames prod → staging pointing at the same resource.
	renamed, _ := ParseRepo([]byte(strings.Replace(good, "  prod:", "  staging:", 1)))
	if st, _ := op.CheckTrust(renamed); st != Changed {
		t.Fatal("renamed mapping must require re-confirmation")
	}
	op.Trust(renamed, map[string]bool{}) // operator accepts without marking prod
	if !op.Projects["simple-post"].Environments["staging"].Production {
		t.Fatal("renaming an environment dropped production classification")
	}
	// Changing the cloud project must also invalidate trust.
	moved, _ := ParseRepo([]byte(strings.Replace(strings.Replace(good, "  prod:", "  staging:", 1), "example-infrastructure", "other-project-1", 1)))
	if st, _ := op.CheckTrust(moved); st != Changed {
		t.Fatal("cloud project change must invalidate trust")
	}
}

func writeDaemon(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "daemon.yaml")
	os.WriteFile(p, []byte(body), 0o600)
	return p
}

const daemonGood = `schema: 1
pollInterval: 60s
bindings:
  - id: simple-post
    provider: gcp
    settings:
      projectId: example-infrastructure
    secret: simple-post-prod
    required: [DATABASE_URL, STRIPE_SECRET_KEY]
    directory: /run/leyna/simple-post
    readerGid: 21001
    restart:
      type: coolify-application
      baseUrl: https://coolify.example.com
      applicationUuid: example-uuid
      tokenFile: /etc/leyna/coolify.token
      healthUrl: https://simple-post.example.com/health
`

func TestDaemonConfig(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("daemon config uses Linux absolute paths and POSIX ownership")
	}
	if _, err := LoadDaemon(writeDaemon(t, daemonGood), true); err != nil {
		t.Fatalf("normative example rejected: %v", err)
	}
	noRestart, _, _ := strings.Cut(daemonGood, "    restart:")
	for _, suffix := range []string{"", "    restart: {}\n", "    restart: {type: file-only}\n"} {
		cfg, err := LoadDaemon(writeDaemon(t, noRestart+suffix), true)
		if err != nil {
			t.Fatal(err)
		}
		if got := cfg.Bindings[0].Restart.Type; got != "file-only" {
			t.Fatalf("restart mode = %q, want file-only", got)
		}
	}
	second := `
  - id: other
    provider: gcp
    settings: {projectId: example-infrastructure}
    secret: other-prod
    directory: DIR
    readerGid: GID
    restart: {type: file-only}
`
	bad := map[string]string{
		"no opt-in":   strings.Replace(daemonGood, "      type: coolify-application\n", "", 1),
		"typo":        noRestart + "    restart: {type: typo}\n",
		"overlap":     daemonGood + strings.NewReplacer("DIR", "/run/leyna/simple-post", "GID", "21002").Replace(second),
		"shared gid":  daemonGood + strings.NewReplacer("DIR", "/run/leyna/other", "GID", "21001").Replace(second),
		"nested dir":  daemonGood + strings.NewReplacer("DIR", "/run/leyna/simple-post/x", "GID", "21002").Replace(second),
		"outside":     daemonGood + strings.NewReplacer("DIR", "/tmp/other", "GID", "21002").Replace(second),
		"http":        strings.Replace(daemonGood, "https://coolify", "http://coolify", 1),
		"no health":   strings.Replace(daemonGood, "      healthUrl: https://simple-post.example.com/health\n", "", 1),
		"unknown key": daemonGood + "hook: x\n",
		"relative":    strings.Replace(daemonGood, "/etc/leyna/coolify.token", "coolify.token", 1),
	}
	for name, body := range bad {
		if _, err := LoadDaemon(writeDaemon(t, body), true); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	ok := daemonGood + strings.NewReplacer("DIR", "/run/leyna/other", "GID", "21002").Replace(second)
	if _, err := LoadDaemon(writeDaemon(t, ok), true); err != nil {
		t.Errorf("two isolated bindings rejected: %v", err)
	}
	p := writeDaemon(t, daemonGood)
	os.Chmod(p, 0o666)
	if _, err := LoadDaemon(p, true); err == nil {
		t.Error("world-writable daemon config accepted")
	}
	if os.Geteuid() != 0 {
		if _, err := LoadDaemon(writeDaemon(t, daemonGood), false); err == nil {
			t.Error("non-root-owned daemon config accepted without the test flag")
		}
	}
}

func TestOperatorConfigPermissions(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if runtime.GOOS != "windows" {
		os.WriteFile(p, []byte("schema: 1\n"), 0o666)
		os.Chmod(p, 0o666)
		if _, err := LoadOperatorFile(p); err == nil {
			t.Error("group/world-writable operator config accepted")
		}
		os.Chmod(p, 0o600)
	} else {
		os.WriteFile(p, []byte("schema: 1\n"), 0o600)
	}
	o, err := LoadOperatorFile(p)
	if err != nil {
		t.Fatal(err)
	}
	r, _ := ParseRepo([]byte(good))
	o.Trust(r, nil)
	if err := o.Save(); err != nil {
		t.Fatal(err)
	}
	o2, err := LoadOperatorFile(p)
	if err != nil || o2.Projects["simple-post"].Environments["dev"].Production || !o2.Projects["simple-post"].Environments["prod"].Production {
		t.Fatalf("round trip failed: %v %+v", err, o2)
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(p)
		if fi.Mode().Perm() != 0o600 {
			t.Errorf("saved with mode %v", fi.Mode().Perm())
		}
	}
}

func TestPerEnvironmentProjects(t *testing.T) {
	src := `schema: 1
project: app
provider: gcp
settings: {projectId: acme-secrets-dev}
environments:
  dev:  {secret: app}
  prod: {secret: app, projectId: acme-secrets}
`
	r, err := ParseRepo([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if r.EnvProjectID("dev") != "acme-secrets-dev" || r.EnvProjectID("prod") != "acme-secrets" {
		t.Fatalf("effective projects: %s %s", r.EnvProjectID("dev"), r.EnvProjectID("prod"))
	}
	// Same project and secret twice is still refused.
	if _, err := ParseRepo([]byte(strings.Replace(src, ", projectId: acme-secrets}", "}", 1))); err == nil {
		t.Fatal("duplicate resource accepted")
	}
	if _, err := ParseRepo([]byte(strings.Replace(src, "projectId: acme-secrets}", "projectId: Not_Valid}", 1))); err == nil {
		t.Fatal("invalid per-environment project accepted")
	}

	o := &Operator{Schema: 1}
	o.Trust(r, map[string]bool{"prod": true})
	tp := o.Projects["app"]
	if tp.Environments["prod"].ProjectID != "acme-secrets" || tp.Environments["dev"].ProjectID != "" {
		t.Fatalf("trusted envs: %+v", tp.Environments)
	}
	if st, _ := o.CheckTrust(r); st != Trusted {
		t.Fatal("freshly trusted mapping not trusted")
	}
	if !o.IsProductionResource(ResourceKey("gcp", "acme-secrets", "app")) || o.IsProductionResource(ResourceKey("gcp", "acme-secrets-dev", "app")) {
		t.Fatal("production classification does not follow the effective project")
	}
	// Moving prod to another project, or pointing dev at the prod project, is a trust change.
	moved, _ := ParseRepo([]byte(strings.Replace(src, "projectId: acme-secrets}", "projectId: acme-other}", 1)))
	if st, diffs := o.CheckTrust(moved); st != Changed || len(diffs) != 1 || diffs[0] != "environments.prod.projectId" {
		t.Fatalf("moved prod: %s %v", st, diffs)
	}
	devToProd, _ := ParseRepo([]byte(strings.Replace(src, "dev:  {secret: app}", "dev:  {secret: app, projectId: acme-secrets}", 1)))
	if devToProd != nil {
		t.Fatal("dev and prod on the same resource accepted")
	}
	sneaky, _ := ParseRepo([]byte(strings.Replace(strings.Replace(src, "dev:  {secret: app}", "dev:  {secret: app, projectId: acme-secrets}", 1), "prod: {secret: app, projectId: acme-secrets}", "prod: {secret: app2, projectId: acme-secrets}", 1)))
	if st, _ := o.CheckTrust(sneaky); st != Changed {
		t.Fatal("repointing dev at the production resource was not a trust change")
	}
	o.Trust(sneaky, map[string]bool{})
	if !o.Projects["app"].Environments["dev"].Production {
		t.Fatal("dev pointing at a production resource lost production handling")
	}
}
