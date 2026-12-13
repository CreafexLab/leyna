package bundle

import (
	"strings"
	"testing"

	"github.com/creafexlab/leyna/internal/errs"
)

var special = map[string]string{
	"UNICODE":   "héllo — 日本語 🚀",
	"EMPTY":     "",
	"SPACES":    "  a  b  ",
	"QUOTES":    `it's "q" \ \n literal`,
	"DOLLAR":    "$HOME ${PATH} $(id) `id`",
	"EQUALS":    "a=b==",
	"MULTILINE": "l1\nl2\r\nl3\n",
	"HTML":      "<b>&amp;</b>",
}

func TestMarshalRoundTripPreservesEverything(t *testing.T) {
	b := MustFromMap(special)
	data := b.Marshal()
	got, err := ParseJSON(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(b) {
		t.Fatal("round trip changed values")
	}
	if string(MustFromMap(special).Marshal()) != string(data) {
		t.Fatal("serialization is not stable")
	}
	if !strings.HasPrefix(string(data), `{"DOLLAR":`) {
		t.Fatalf("keys not sorted: %s", data[:20])
	}
}

func TestParseJSONStrict(t *testing.T) {
	bad := map[string]string{
		"duplicate":      `{"A":"1","A":"2"}`,
		"number":         `{"A":1}`,
		"null":           `{"A":null}`,
		"nested":         `{"A":{"B":"c"}}`,
		"array":          `["A"]`,
		"trailing":       `{"A":"1"} {}`,
		"nul":            `{"A":"x\u0000y"}`,
		"lone surrogate": `{"A":"\ud800"}`,
		"bad name":       `{"1A":"x"}`,
		"dash name":      `{"A-B":"x"}`,
		"control":        "{\"A\":\"x\ty\"}",
		"unterminated":   `{"A":"x`,
		"empty input":    ``,
	}
	for name, in := range bad {
		if _, err := ParseJSON([]byte(in), 0); err == nil {
			t.Errorf("%s: accepted %q", name, in)
		}
	}
	if _, err := ParseJSON([]byte(`{"A":"`+strings.Repeat("x", 100)+`"}`), 50); !errs.Is(err, errs.Limit) {
		t.Errorf("size limit not enforced: %v", err)
	}
	b, err := ParseJSON([]byte(` {"A":"🚀","B":"\/"} `), 0)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := b.Get("A"); v != "🚀" {
		t.Errorf("surrogate pair decoded as %q", v)
	}
}

func TestErrorsNeverEchoValues(t *testing.T) {
	canary := "CANARY_" + "9f1c2e"
	inputs := []string{
		`{"A":"` + canary + `", "A":"x"}`,
		`{"` + canary + `-bad":"x"}`,
		`{"A":"` + canary + `"`,
	}
	for _, in := range inputs {
		_, err := ParseJSON([]byte(in), 0)
		if err == nil || strings.Contains(err.Error(), canary) {
			t.Errorf("error leaks input: %v", err)
		}
	}
	_, err := ParseDotenv([]byte("A="+canary+"\n"+canary+" oops\n"), 0)
	if err == nil || strings.Contains(err.Error(), canary) {
		t.Errorf("dotenv error leaks input: %v", err)
	}
}

func TestDotenv(t *testing.T) {
	in := "# comment\n" +
		"export A=plain value  # trailing comment\n" +
		"B='single $HOME \"q\" #notcomment'\n" +
		"C=\"double\\nline \\\"q\\\" \\$X ${Y}\"\n" +
		"D=\"real\nmultiline\"\n" +
		"E=\n" +
		"F=a=b=c\n" +
		"G=$(rm -rf /)\n" +
		"  H = spaced\n" +
		"I=x#notcomment\n" +
		"\r\n"
	b, err := ParseDotenv([]byte(in), 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"A": "plain value", "B": `single $HOME "q" #notcomment`, "C": "double\nline \"q\" $X ${Y}",
		"D": "real\nmultiline", "E": "", "F": "a=b=c", "G": "$(rm -rf /)", "H": "spaced", "I": "x#notcomment",
	}
	for k, v := range want {
		if got, _ := b.Get(k); got != v {
			t.Errorf("%s = %q, want %q", k, got, v)
		}
	}
	if b.Len() != len(want) {
		t.Errorf("got %d entries", b.Len())
	}
	for _, bad := range []string{"A=1\nA=2", "NOEQUALS", "1A=x", "A='unterminated", "A=\"x\" junk", "A-B=1"} {
		if _, err := ParseDotenv([]byte(bad), 0); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestPolicy(t *testing.T) {
	b := MustFromMap(map[string]string{"PATH": "/x", "LD_PRELOAD": "x", "DYLD_INSERT_LIBRARIES": "x", "NODE_OPTIONS": "x", "BASH_ENV": "x", "GOOGLE_APPLICATION_CREDENTIALS": "x", "AWS_SECRET_ACCESS_KEY": "x", "OK": "1", "REQ": ""})
	r := Policy{Required: []string{"REQ", "MISSING"}}.Inspect(b)
	for _, n := range []string{"PATH", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "NODE_OPTIONS", "BASH_ENV", "GOOGLE_APPLICATION_CREDENTIALS", "AWS_SECRET_ACCESS_KEY"} {
		found := false
		for _, x := range r.Reserved {
			found = found || x == n
		}
		if !found {
			t.Errorf("%s not reserved", n)
		}
	}
	if len(r.Missing) != 1 || len(r.Empty) != 1 || r.OK() {
		t.Errorf("required handling wrong: %+v", r)
	}
	allowed := Policy{AllowCredentialNames: []string{"AWS_SECRET_ACCESS_KEY"}}.Inspect(MustFromMap(map[string]string{"AWS_SECRET_ACCESS_KEY": "x"}))
	if !allowed.OK() {
		t.Error("trusted allow list not honored")
	}
	if ValidateAllowList([]string{"PATH"}) == nil || ValidateAllowList([]string{"LD_PRELOAD"}) == nil {
		t.Error("process-control names must never be allowable")
	}
}

func TestMergeEnvPrecedenceAndStrip(t *testing.T) {
	b := MustFromMap(map[string]string{"APP": "bundle", "NEW": "x=y"})
	env := MergeEnv([]string{"APP=inherited", "HOME=/h", "GOOGLE_APPLICATION_CREDENTIALS=/c.json", "CLOUDSDK_CONFIG=/x"}, b, IsInheritedProviderCredential)
	got := strings.Join(env, "|")
	if strings.Contains(got, "APP=inherited") || !strings.Contains(got, "APP=bundle") {
		t.Errorf("bundle must take precedence: %s", got)
	}
	if strings.Contains(got, "GOOGLE_APPLICATION_CREDENTIALS") || strings.Contains(got, "CLOUDSDK_CONFIG") {
		t.Errorf("provider credentials not stripped: %s", got)
	}
	if !strings.Contains(got, "HOME=/h") || !strings.Contains(got, "NEW=x=y") {
		t.Errorf("unexpected env: %s", got)
	}
}

func TestDiffAndCompare(t *testing.T) {
	a := MustFromMap(map[string]string{"A": "1", "B": "2", "C": "3"})
	b := MustFromMap(map[string]string{"A": "1", "B": "x", "D": "4"})
	s := Diff(a, b)
	if strings.Join(s.Added, ",") != "D" || strings.Join(s.Changed, ",") != "B" || strings.Join(s.Removed, ",") != "C" || strings.Join(s.Unchanged, ",") != "A" {
		t.Errorf("diff %+v", s)
	}
	rows := CompareBundles(&a, &b)
	want := map[string]Compare{"A": Same, "B": Different, "C": OnlyLeft, "D": OnlyRight}
	for _, r := range rows {
		if want[r.Name] != r.State {
			t.Errorf("%s: %s", r.Name, r.State)
		}
	}
	for _, r := range CompareBundles(&a, nil) {
		if r.State != Inaccessible {
			t.Error("nil side must be inaccessible")
		}
	}
}
