package rootmod

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func root(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for n, s := range files {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const mainTF = `terraform {
  backend "local" {}
}
# variable "commented" {}
variable "slug" { type = string }
variable "sources" {
  type     = list(string)
  nullable = false
}
variable "code" {
  type      = map(string)
  ephemeral = true
  sensitive = true
}
variable "backup" {
  type    = object({ keep_local = number, recipients = optional(list(string), []) })
  default = null
}
variable "untyped" {}
locals { x = "variable \"fake\" {}" }
`

// The variables are read by parsing (HCL, HCL JSON, .tofu over .tf), never by a pattern: a comment
// or a string that looks like a declaration is none.
func TestTheDeclaredVariablesAreParsedNotMatched(t *testing.T) {
	dir := root(t, map[string]string{
		"main.tf":      mainTF,
		"extra.tf":     `variable "only_in_tf" {}`,
		"extra.tofu":   `variable "only_in_tofu" { type = bool }`,
		"vars.tf.json": `{"variable": {"json_list": {"type": "list(number)"}, "json_any": {}}}`,
		"notes.txt":    `variable "not_a_root_file" {}`,
		".hidden.tf":   `variable "hidden" {}`,
	})
	r, err := Read(dir, "local")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"slug", "sources", "code", "backup", "untyped", "only_in_tofu", "json_list", "json_any"} {
		if r.Variables[want] == nil {
			t.Errorf("%s not read", want)
		}
	}
	for _, not := range []string{"commented", "fake", "only_in_tf", "not_a_root_file", "hidden"} {
		if r.Variables[not] != nil {
			t.Errorf("%s read", not)
		}
	}
	if c := r.Variables["code"]; !c.Ephemeral || !c.Sensitive || c.Literal() {
		t.Errorf("code: %+v", c)
	}
	if s := r.Variables["sources"]; s.Nullable || s.HasDefault {
		t.Errorf("sources: %+v", s)
	}
	if !r.Variables["untyped"].Literal() || r.Variables["json_list"].Literal() {
		t.Error("parsing modes")
	}
}

// Rule 3: a value is given only when compatible with the declared type.
func TestAValueIsCheckedAgainstTheDeclaredType(t *testing.T) {
	r, err := Read(root(t, map[string]string{"main.tf": mainTF}), "local")
	if err != nil {
		t.Fatal(err)
	}
	ok := map[string]any{
		"slug": "acme", "sources": []any{"192.0.2.1/32"}, "code": map[string]any{"a": "x"},
		"backup": map[string]any{"keep_local": 7}, "untyped": "x",
	}
	for k, v := range ok {
		if _, err := r.Variables[k].Convert(v); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	bad := map[string]any{
		"slug": map[string]any{"a": "b"}, "sources": "192.0.2.1/32", "code": []any{"x"},
		"backup": map[string]any{"recipients": "x"},
	}
	for k, v := range bad {
		if _, err := r.Variables[k].Convert(v); err == nil {
			t.Errorf("%s: %v taken", k, v)
		}
	}
	if _, err := r.Variables["sources"].Convert(nil); err == nil {
		t.Error("null taken by a variable that refuses it")
	}
}

// A value reaches TF_VAR_* as OpenTofu reads it there: a string or primitive literally, anything
// else as an HCL expression.
func TestAnEnvironmentValueIsWrittenAsOpenTofuReadsIt(t *testing.T) {
	r, err := Read(root(t, map[string]string{"main.tf": mainTF}), "local")
	if err != nil {
		t.Fatal(err)
	}
	if s, err := r.Variables["slug"].EnvValue(`a "quoted" ${x}`); err != nil || s != `a "quoted" ${x}` {
		t.Fatalf("%q %v", s, err)
	}
	s, err := r.Variables["code"].EnvValue(map[string]any{"relay-1": `c"o${de}`})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s, `relay-1 = "c\"o$${de}"`) {
		t.Fatalf("%q", s)
	}
	if _, err := r.Variables["untyped"].EnvValue([]any{"x"}); err == nil {
		t.Fatal("a list taken for an untyped variable's text")
	}
}

// Rules 1 and 2: one empty backend of the cloud's kind, no override file, no encryption block but
// the contract's.
func TestARootBreakingRulesOneOrTwoIsRefused(t *testing.T) {
	enc := func(kp, m string) string {
		return `terraform {
  backend "local" {}
  encryption {
    key_provider "pbkdf2" "` + kp + `" { passphrase = "x" }
    method "aes_gcm" "` + m + `" { keys = key_provider.pbkdf2.` + kp + ` }
  }
}`
	}
	if _, err := Read(root(t, map[string]string{"main.tf.json": `{"terraform": {"backend": {"local": {}}}}`}), "local"); err != nil {
		t.Fatalf("an empty JSON backend refused: %v", err)
	}
	if _, err := Read(root(t, map[string]string{"main.tf": enc("state", "state")}), "local"); err != nil {
		t.Fatalf("the contract's own block refused: %v", err)
	}
	for want, files := range map[string]map[string]string{
		"rule 1: wrong kind":     {"main.tf": mainTF},
		"rule 1: none":           {"main.tf": `variable "x" {}`},
		"rule 1: two":            {"main.tf": mainTF, "b.tf": `terraform { backend "s3" {} }`},
		"rule 1: override":       {"main.tf": mainTF, "backend_override.tf": `terraform { backend "local" {} }`},
		"rule 1: override json":  {"main.tf": mainTF, "override.tf.json": `{}`},
		"rule 2: another name":   {"main.tf": enc("mine", "state")},
		"rule 2: another method": {"main.tf": enc("state", "other")},
		"no root":                {"notes.md": "x"},
		"rule 1: a setting":      {"main.tf": strings.Replace(mainTF, `backend "local" {}`, "backend \"local\" {\n    path = \"x.tfstate\"\n  }", 1)},
		"rule 1: a nested block": {"main.tf": strings.Replace(mainTF, `backend "local" {}`, "backend \"local\" {\n    x {}\n  }", 1)},
		"rule 1: a JSON setting": {"main.tf.json": `{"terraform": {"backend": {"local": {"path": "x"}}}}`},
		"declared twice":         {"main.tf": mainTF, "b.tf": `variable "slug" {}`},
		"unparsable":             {"main.tf": `variable "x" {`},
	} {
		kind := "local"
		if want == "rule 1: wrong kind" {
			kind = "s3"
		}
		if _, err := Read(root(t, files), kind); err == nil {
			t.Errorf("%s: taken", want)
		}
	}
}
