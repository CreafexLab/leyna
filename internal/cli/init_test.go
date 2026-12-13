package cli

import (
	"strings"
	"testing"

	"github.com/creafexlab/leyna/internal/config"
)

func TestParseEnvSpecs(t *testing.T) {
	specs, err := parseEnvSpecs([]string{
		"dev=acme-secrets-dev",
		"staging",
		"qa=/custom-qa",
		"prod=acme-secrets/legacy-prod",
	})
	if err != nil {
		t.Fatalf("parseEnvSpecs: %v", err)
	}
	if len(specs) != 4 {
		t.Fatalf("got %d specs, want 4", len(specs))
	}
	want := []envSpec{
		{Name: "dev", ProjectID: "acme-secrets-dev"},
		{Name: "staging"},
		{Name: "qa", Secret: "custom-qa"},
		{Name: "prod", ProjectID: "acme-secrets", Secret: "legacy-prod"},
	}
	for i := range want {
		if specs[i] != want[i] {
			t.Errorf("spec[%d] = %+v, want %+v", i, specs[i], want[i])
		}
	}

	bad := [][]string{
		{""},
		{"DEV=acme-secrets"},
		{"dev="},
		{"dev=a=b"},
		{"dev=acme/"},
		{"dev=acme/a/b"},
		{"dev=acme-secrets", "dev=acme-secrets-2"},
	}
	for _, tc := range bad {
		if _, err := parseEnvSpecs(tc); err == nil {
			t.Errorf("expected error for %v", tc)
		}
	}
}

func TestParseEnvList(t *testing.T) {
	specs, err := parseEnvList("local, staging, prod")
	if err != nil {
		t.Fatalf("parseEnvList: %v", err)
	}
	if len(specs) != 3 || specs[0].Name != "local" || specs[1].Name != "staging" || specs[2].Name != "prod" {
		t.Fatalf("unexpected specs: %+v", specs)
	}
	for _, bad := range []string{"", " , ", "dev, dev", "1bad", "UPPER"} {
		if _, err := parseEnvList(bad); err == nil {
			t.Errorf("expected error for %q", bad)
		}
	}
}

func TestSuggestAppName(t *testing.T) {
	cases := map[string]string{
		"leyna-playground": "leyna-playground",
		"My_Cool App!":     "my-cool-app",
		"---":              "",
	}
	for in, want := range cases {
		if got := suggestAppName(in); got != want {
			t.Errorf("suggestAppName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScaffoldYAML(t *testing.T) {
	t.Run("symmetric per-env projects omits settings", func(t *testing.T) {
		y, err := scaffoldYAML("leyna-playground", "gcp", "", []envSpec{
			{Name: "dev", ProjectID: "creafexlab-secrets-dev"},
			{Name: "staging", ProjectID: "creafexlab-secrets-dev"},
			{Name: "prod", ProjectID: "creafexlab-secrets", Secret: "custom-prod"},
		})
		if err != nil {
			t.Fatalf("scaffoldYAML: %v", err)
		}
		if strings.Contains(y, "settings:") {
			t.Fatalf("expected settings omitted when envs have distinct projects:\n%s", y)
		}
		r, err := config.ParseRepo([]byte(y))
		if err != nil {
			t.Fatalf("ParseRepo: %v", err)
		}
		if r.EnvProjectID("dev") != "creafexlab-secrets-dev" ||
			r.EnvProjectID("staging") != "creafexlab-secrets-dev" ||
			r.EnvProjectID("prod") != "creafexlab-secrets" ||
			r.Environments["prod"].Secret != "custom-prod" {
			t.Fatalf("unexpected parsed repo: %+v", r)
		}
	})

	t.Run("shared project hoists settings.projectId", func(t *testing.T) {
		y, err := scaffoldYAML("simple-post", "gcp", "", []envSpec{
			{Name: "local", ProjectID: "acme-secrets"},
			{Name: "prod", ProjectID: "acme-secrets"},
		})
		if err != nil {
			t.Fatalf("scaffoldYAML: %v", err)
		}
		if !strings.Contains(y, "settings:\n  projectId: acme-secrets\n") {
			t.Fatalf("expected shared settings.projectId:\n%s", y)
		}
		if strings.Count(y, "projectId:") != 1 {
			t.Fatalf("expected only one projectId:\n%s", y)
		}
	})
}
