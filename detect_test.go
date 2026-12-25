package cidetect

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func load(t *testing.T, rules string) *Catalogue {
	t.Helper()
	catalogue, err := Load(strings.NewReader(rules))
	if err != nil {
		t.Fatal(err)
	}
	return catalogue
}

func projectAt(t *testing.T, report Report, path string) Project {
	t.Helper()
	for _, project := range report.Projects {
		if project.Dir == path {
			return project
		}
	}
	t.Fatalf("missing project %q in %+v", path, report.Projects)
	return Project{}
}

func fixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, content := range files {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestCompetingEvidenceRequiresSupersession(t *testing.T) {
	const rules = `version: 1
rules:
- id: generic
  sources: [fixture]
  match: {file: "*.cfg"}
- id: specific
  sources: [fixture]
  match: {file: build.cfg}
`
	if _, err := Load(strings.NewReader(rules)); err == nil || !strings.Contains(err.Error(), "both claim") {
		t.Fatalf("want rule claim error, got %v", err)
	}
	catalogue := load(t, rules+"  supersedes: [generic]\n")
	report, err := catalogue.Detect(fixture(t, map[string]string{"build.cfg": ""}), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	project := projectAt(t, report, ".")
	if len(project.Systems) != 1 || project.Systems[0].Rule != "specific" {
		t.Fatalf("unexpected systems: %+v", project.Systems)
	}
}

func TestReadBoundaries(t *testing.T) {
	// Existing link targets must not contribute commands or nested roots.
	catalogue := load(t, `version: 1
rules:
- id: builder
  sources: [fixture]
  match: {file: manifest.json, field: [tasks, build]}
  commands:
    build: {argv: [builder, build]}
`)
	root := fixture(t, map[string]string{"app/manifest.json": `{"tasks":{"build":true}}`})
	outside := fixture(t, map[string]string{"manifest.json": `{"tasks":{"build":true}}`})
	if err := os.Symlink(outside, filepath.Join(root, "external")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "manifest.json"), filepath.Join(root, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Projects) != 2 || len(projectAt(t, report, ".").Build) != 0 ||
		len(projectAt(t, report, "app").Build) != 1 {
		t.Fatalf("unexpected projects: %+v", report.Projects)
	}
	report, err = catalogue.Detect(root, Limits{ManifestBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 || report.Issues[0].File != "app/manifest.json" {
		t.Fatalf("want a bounded evidence read issue, got %+v", report.Issues)
	}
	if _, err := catalogue.Detect(root, Limits{Entries: 1}); err == nil {
		t.Fatal("discovery must report reaching its limit")
	}
}

func TestCaptureKeepsPathAsOneArgument(t *testing.T) {
	catalogue := load(t, `version: 1
rules:
- id: builder
  sources: [fixture]
  match: {file: "*.cfg"}
  commands:
    build:
      argv: [builder, "${target}"]
      capture:
        target: {file: "*.cfg"}
`)
	root := fixture(t, map[string]string{"one with spaces.cfg": ""})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	result := projectAt(t, report, ".")
	if len(result.Build) != 1 || !slices.Equal(result.Build[0].Argv, []string{"builder", "./one with spaces.cfg"}) {
		t.Fatalf("unexpected build proposals: %+v", result.Build)
	}
	if err := os.WriteFile(filepath.Join(root, "two.cfg"), nil, fs.FileMode(0o644)); err != nil {
		t.Fatal(err)
	}
	report, err = catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	result = projectAt(t, report, ".")
	if len(result.Build) != 0 || len(result.Conflicts) != 1 || len(result.Conflicts[0].Evidence) != 2 {
		t.Fatalf("capture ambiguity lost: %+v", result)
	}
}

func TestRankingKeepsAnEqualCountTied(t *testing.T) {
	catalogue := load(t, `version: 1
ecosystems:
  one:
    extensions: [.one]
  two:
    extensions: [.two]
  docs:
    extensions: [.md]
    auxiliary: true
rules:
- id: alphabetically-first
  ecosystem: one
  sources: [fixture]
  match: {file: one.config}
  commands:
    build: {argv: [one, build]}
- id: alphabetically-last
  ecosystem: two
  sources: [fixture]
  match: {file: two.config}
  commands:
    build: {argv: [two, build]}
- id: docs
  ecosystem: docs
  sources: [fixture]
  match: {file: docs.config}
  commands:
    build: {origin: declared, argv: [docs, build]}
order:
- slots: [build]
  prefer: [docs, alphabetically-last]
`)
	root := fixture(t, map[string]string{
		"one.config": "", "two.config": "", "docs.config": "",
		"main.one": "", "main.two": "", "src/extra.two": "",
		"docs/one.md": "", "docs/two.md": "", "docs/three.md": "",
		"independent/.git/HEAD": "", "independent/code.one": "", "independent/other.one": "",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	build := projectAt(t, report, ".").Build
	if len(build) != 3 || build[0].Rule != "alphabetically-last" || build[0].Rank != 1 ||
		build[1].Rank != 2 || build[2].Rule != "docs" || build[2].Rank != 3 ||
		build[0].Ecosystem != "two" || build[0].Auxiliary || build[2].Ecosystem != "docs" || !build[2].Auxiliary {
		t.Fatalf("want same-root source preference and auxiliary last: %+v", build)
	}

	if err := os.WriteFile(filepath.Join(root, "extra.one"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	report, err = catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	build = projectAt(t, report, ".").Build
	if len(build) != 3 || build[0].Rank != 1 || build[1].Rank != 1 || build[2].Rank != 2 {
		t.Fatalf("equal source evidence must share rank: %+v", build)
	}
}

func TestUnreadableDirectoryIsAnIssue(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can read a directory without permissions")
	}
	catalogue := load(t, `version: 1
rules:
- id: builder
  sources: [fixture]
  match: {file: manifest.json}
  commands:
    build: {argv: [builder, build]}
- id: locked
  sources: [fixture]
  match: {file: locked, directory: true}
`)
	root := fixture(t, map[string]string{"app/manifest.json": "{}", "locked/manifest.json": "{}"})
	locked := filepath.Join(root, "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Issues) != 1 || report.Issues[0].File != "locked" {
		t.Fatalf("want an issue for the unreadable directory, got %+v", report.Issues)
	}
	if len(projectAt(t, report, "app").Build) != 1 || len(projectAt(t, report, ".").Systems) != 1 {
		t.Fatalf("the rest of the tree must still be scanned: %+v", report.Projects)
	}
}
