package cidetect

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBundledCataloguePassesLint(t *testing.T) {
	file, err := os.Open("catalogue.yaml")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	samples, err := filepath.Glob("testdata/cases/*")
	if err != nil {
		t.Fatal(err)
	}
	findings, err := Lint(file, samples, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		if finding.Level == "error" || finding.Level == "warning" {
			t.Errorf("%+v", finding)
		}
	}
}

func TestLintFindsUndeclaredCommandPair(t *testing.T) {
	const rules = `version: 1
ecosystems:
  fixture: {}
rules:
- id: first
  ecosystem: fixture
  sources: [fixture]
  match: {file: first.json, field: [mode], equals: primary}
  commands:
    test: {argv: [first, test]}
  variants:
  - id: unreachable
    match: {file: first.json, field: [mode], equals: secondary}
- id: second
  ecosystem: fixture
  sources: [fixture]
  match: {file: second.json}
  commands:
    test: {argv: [second, test]}
order:
- slots: [build]
  prefer: [first, second]
`
	root := fixture(t, map[string]string{"first.json": `{"mode":"primary"}`, "second.json": "{}"})
	findings, err := Lint(strings.NewReader(rules), []string{root}, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct {
		kind  string
		rules []string
		slot  string
	}{
		{"dead", []string{"first/unreachable"}, ""},
		{"redundant", []string{"first", "second"}, ""},
		{"contradiction", []string{"first", "second"}, "test"},
		{"unordered-sample", []string{"first", "second"}, "test"},
	} {
		if !slices.ContainsFunc(findings, func(f Finding) bool {
			return f.Kind == want.kind && slices.Equal(f.Rules, want.rules) &&
				f.Slot == want.slot && f.Certainty == "proven"
		}) {
			t.Fatalf("missing %s finding for %v: %+v", want.kind, want.rules, findings)
		}
	}
	ordered := strings.Replace(rules, "slots: [build]", "slots: [test]", 1)
	findings, err = Lint(strings.NewReader(ordered), []string{root}, Limits{})
	if err != nil || slices.ContainsFunc(findings, func(f Finding) bool {
		return slices.Equal(f.Rules, []string{"first", "second"})
	}) {
		t.Fatalf("declared precedence should settle the pair: %+v, %v", findings, err)
	}
}

func TestLintReportsUnreadSampleEvidence(t *testing.T) {
	const rules = `version: 1
rules:
- id: fixture
  sources: [fixture]
  match: {file: "manifest-*.json", field: [build]}
  commands:
    build: {argv: [builder, build]}
`
	bad := fixture(t, map[string]string{
		"manifest-bad.json":       "{",
		"app/manifest-large.json": `{"build":"` + strings.Repeat("x", 64) + `"}`,
	})
	good := fixture(t, map[string]string{"manifest-ok.json": `{"build":true}`})
	findings, err := Lint(strings.NewReader(rules), []string{bad, good}, Limits{ManifestBytes: 32})
	if err != nil || len(findings) != 2 {
		t.Fatalf("want both evidence findings, got %+v, %v", findings, err)
	}
	for i, file := range []string{"app/manifest-large.json", "manifest-bad.json"} {
		finding := findings[i]
		if finding.Level != "error" || finding.Kind != "sample-evidence" || finding.Sample != bad ||
			!slices.Equal(finding.Evidence, []string{file}) || finding.Message == "" {
			t.Errorf("want an error naming %q in %q, got %+v", file, bad, finding)
		}
	}
}
