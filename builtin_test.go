package cidetect

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestBundledCatalogueFixtures(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	type expectation struct {
		Rule, Variant, Version                         string
		Install, Build, Test, Lint, FastTest, AppStart []string
	}
	body, err := os.ReadFile("testdata/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]expectation
	if err := json.Unmarshal(body, &cases); err != nil {
		t.Fatal(err)
	}

	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			report, err := catalogue.Detect(filepath.Join("testdata", "cases", name), Limits{})
			if err != nil {
				t.Fatal(err)
			}
			project := projectAt(t, report, ".")
			match := slices.ContainsFunc(project.Systems, func(system System) bool {
				return system.Rule == want.Rule && len(system.Evidence) > 0 &&
					(want.Version == "" || system.Version == want.Version) &&
					(want.Variant == "" || slices.Equal(system.Variants, []string{want.Variant}))
			})
			if !match || len(report.Issues) > 0 || len(project.Conflicts) > 0 {
				t.Fatalf("expected rule %s variant %q, got %+v / %+v / %+v",
					want.Rule, want.Variant, project.Systems, project.Conflicts, report.Issues)
			}
			for _, phase := range []struct {
				name string
				got  []Candidate
				want []string
			}{
				{"install", project.Install, want.Install},
				{"build", project.Build, want.Build},
				{"test", project.Test, want.Test},
				{"lint", project.Lint, want.Lint},
				{"fast_test", project.FastTest, want.FastTest},
				{"app_start", project.AppStart, want.AppStart},
			} {
				if phase.want == nil {
					continue
				}
				if len(phase.want) == 0 && len(phase.got) == 0 {
					continue
				}
				if len(phase.got) != 1 || phase.got[0].Dir != "." || len(phase.got[0].Evidence) == 0 ||
					!slices.Equal(phase.got[0].Argv, phase.want) {
					t.Errorf("%s: want %v, got %+v", phase.name, phase.want, phase.got)
				}
			}
		})
	}
}

func TestWorkspacesAndNestedRepositories(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		".git/HEAD":                                "ref: refs/heads/main",
		"package.json":                             `{"packageManager":"pnpm@10.19.0"}`,
		"pnpm-lock.yaml":                           "lockfileVersion: '9.0'",
		"pnpm-workspace.yaml":                      "packages:\n  - 'apps/*'\n  - '!apps/standalone'\n",
		"apps/quiet/package.json":                  "{}",
		"apps/quiet/eslint.config.js":              "export default [];",
		"apps/member/package.json":                 `{"scripts":{"test":"node --test"}}`,
		"apps/standalone/package.json":             `{"packageManager":"npm@11.2.0","scripts":{"test":"node --test"}}`,
		"apps/foreign/.git":                        "gitdir: /elsewhere/.git",
		"apps/foreign/package.json":                `{"scripts":{"test":"node --test"}}`,
		"apps/foreign/sub/deeper/.git/HEAD":        "ref: refs/heads/main",
		"apps/foreign/sub/deeper/src/Example.slnx": "<Solution/>",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(report.GitRoots, []string{".", "apps/foreign", "apps/foreign/sub/deeper"}) {
		t.Fatalf("unexpected Git roots: %v", report.GitRoots)
	}
	top := projectAt(t, report, ".")
	if len(top.Test) != 0 || len(top.Build) != 0 || len(top.Install) != 1 || top.Systems[0].Version != "10.19.0" {
		t.Fatalf("nested evidence changed the repository root: %+v", top)
	}
	if report.Version != 2 || len(top.Workspaces) != 1 || top.Workspaces[0].Rule != "pnpm" ||
		!slices.Equal(top.Workspaces[0].Members, []string{"apps/member", "apps/quiet"}) {
		t.Fatalf("root lost declared workspace members: %+v", top.Workspaces)
	}
	var managerEvidence []Evidence
	for _, item := range top.Systems[0].Evidence {
		if item.File == "package.json" {
			managerEvidence = append(managerEvidence, item)
		}
	}
	if len(managerEvidence) != 1 || managerEvidence[0].Value != "pnpm@10.19.0" ||
		!slices.Equal(managerEvidence[0].Field, []string{"packageManager"}) {
		t.Fatalf("packageManager evidence should identify one observed fact: %+v", managerEvidence)
	}
	member := projectAt(t, report, "apps/member")
	owners := []WorkspaceMembership{{Dir: ".", Rule: "pnpm"}}
	if !slices.Equal(member.MemberOf, owners) || len(member.Install) != 0 || len(member.Test) != 1 ||
		member.Test[0].Dir != member.Dir || !slices.Equal(member.Test[0].Argv, []string{"pnpm", "run", "test"}) {
		t.Fatalf("workspace commands scoped incorrectly: %+v", member)
	}
	quiet := projectAt(t, report, "apps/quiet")
	if !slices.Equal(quiet.MemberOf, owners) || len(quiet.Install) != 0 ||
		!slices.ContainsFunc(quiet.Systems, func(system System) bool {
			return system.Rule == "pnpm" && system.Version == "10.19.0" && system.InheritedFrom == "."
		}) {
		t.Fatalf("member without scripts lost inherited manager: %+v", quiet)
	}
	if len(quiet.Lint) != 1 || !slices.Equal(quiet.Lint[0].Argv, []string{"pnpm", "exec", "eslint", "."}) ||
		!slices.ContainsFunc(quiet.Lint[0].Evidence, func(item Evidence) bool { return item.File == "pnpm-workspace.yaml" }) {
		t.Fatalf("member binary did not use its inherited manager: %+v", quiet.Lint)
	}
	wire, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"version":2`, `"directory":"."`, `"workspaces":[{`, `"cwd":"apps/member"`, `"inherited_from":"."`, `"member_of":[]`, `"ecosystem":"javascript"`, `"auxiliary":false`} {
		if !strings.Contains(string(wire), field) {
			t.Errorf("missing report contract field %s", field)
		}
	}
	standalone := projectAt(t, report, "apps/standalone")
	if len(standalone.MemberOf) != 0 || len(standalone.Test) != 1 || standalone.Test[0].Rule != "npm" {
		t.Fatalf("negated member must keep its own manager: %+v", standalone)
	}
	foreign := projectAt(t, report, "apps/foreign")
	if len(foreign.MemberOf) != 0 || len(foreign.Test) != 1 || foreign.Test[0].Rule != "node-manifest" {
		t.Fatalf("outer workspace crossed a Git boundary: %+v", foreign)
	}
	deep := projectAt(t, report, "apps/foreign/sub/deeper/src")
	if deep.GitRoot != "apps/foreign/sub/deeper" || len(deep.Build) != 1 || deep.Build[0].Rule != "dotnet" {
		t.Fatalf("deep project lost its Git root: %+v", deep)
	}
}

func TestWorkspaceMemberReportsOwnerManagerConflict(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"package.json":                 `{"workspaces":["apps/*"]}`,
		"pnpm-workspace.yaml":          "packages: ['apps/*']",
		"yarn.lock":                    "# yarn lockfile v1\n",
		"apps/member/package.json":     `{"scripts":{"build":"node build.js","test":"node --test"}}`,
		"apps/member/eslint.config.js": "export default [];",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	owner := projectAt(t, report, ".")
	member := projectAt(t, report, "apps/member")
	if len(owner.Conflicts) != 1 || !reflect.DeepEqual(member.Conflicts, owner.Conflicts) {
		t.Fatalf("member lost the owner's conflict: owner %+v, member %+v", owner.Conflicts, member.Conflicts)
	}
	if len(member.MemberOf) != 2 || len(member.Install)+len(member.Build)+len(member.Test)+len(member.Lint) != 0 {
		t.Fatalf("conflicted member must report both memberships without commands: %+v", member)
	}
}

func TestDeclaredCommandsComeFirst(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"go.mod":           "module example.org/workspace\n",
		"requirements.txt": "codespell\n",
		"Makefile":         "build: ; @true\ntest: ; @true\nlint: ; @true\n",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	project := projectAt(t, report, ".")
	if len(project.Install) != 2 || project.Install[0].Rule != "go" || project.Install[1].Rule != "python" {
		t.Fatalf("expected the explicit Go precedence to order the installers: %+v", project.Install)
	}
	for _, phase := range [][]Candidate{project.Build, project.Test, project.Lint} {
		if len(phase) < 2 ||
			phase[0].Rule != "make" || phase[0].Origin != OriginDeclared ||
			phase[1].Rule != "go" || phase[1].Origin != OriginConventional {
			t.Fatalf("expected Make declaration before Go convention: %+v", phase)
		}
	}
}

func TestLaravelDevScriptComesBeforeTheFrontend(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"artisan":           "#!/usr/bin/env php\n",
		"composer.json":     `{"scripts":{"dev":"npx concurrently"}}`,
		"package.json":      `{"scripts":{"dev":"vite"}}`,
		"package-lock.json": "{}",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	start := projectAt(t, report, ".").AppStart
	if len(start) < 2 || start[0].Rule != "composer" || start[1].Rule != "npm" {
		t.Fatalf("expected the Composer dev script first: %+v", start)
	}
}

func TestLinkedMakefileStaysInItsGitRoot(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		".git/HEAD":           "ref: refs/heads/main",
		"build/root/Makefile": "all: ; @true\ncheck test: all\n",
		"foreign/.git/HEAD":   "ref: refs/heads/main",
		"foreign/Makefile":    "all: ; @true\n",
		"child/README":        "",
	})
	if err := os.Symlink("build/root/Makefile", filepath.Join(root, "Makefile")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../foreign/Makefile", filepath.Join(root, "child", "Makefile")); err != nil {
		t.Fatal(err)
	}
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	top := projectAt(t, report, ".")
	if len(top.Build) != 1 || !slices.Equal(top.Build[0].Argv, []string{"make", "-f", "./Makefile", "all"}) ||
		len(top.Test) != 1 || top.Test[0].Evidence[0].File != "Makefile" {
		t.Fatalf("lost the linked Makefile's build and test evidence: %+v", top)
	}
	for _, project := range report.Projects {
		if project.Dir == "child" {
			t.Fatalf("file link crossed a nested Git root: %+v", project)
		}
	}
}

func TestIndependentAppsHaveNoRootCommand(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"samples/web/package.json":     `{"packageManager":"npm@11.2.0","scripts":{"build":"node build.js"}}`,
		"samples/worker/lib/go.mod":    "module example.org/worker",
		"samples/api/sub/app/app.slnx": "<Solution/>",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Projects) != 4 {
		t.Fatalf("want three independent projects and root, got %+v", report)
	}
	top := projectAt(t, report, ".")
	if len(top.Systems)+len(top.Install)+len(top.Build)+len(top.Test) != 0 {
		t.Fatalf("root got a nested project's command: %+v", top)
	}
}

func TestRepositoryConflictsKeepBothSignals(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"lockfiles/package.json":        "{}",
		"lockfiles/yarn.lock":           "# yarn lockfile v1\n",
		"lockfiles/pnpm-lock.yaml":      "lockfileVersion: '9.0'",
		"declaration/package.json":      `{"packageManager":"pnpm@10.19.0"}`,
		"declaration/package-lock.json": "{}",
		"generations/package.json":      `{"packageManager":"yarn@4.0.0"}`,
		"generations/yarn.lock":         "# yarn lockfile v1\n",
		"bun/package.json":              "{}",
		"bun/bun.lock":                  "{}",
		"bun/bun.lockb":                 "",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		path, kind string
		files      []string
	}{
		{"lockfiles", "signals", []string{"yarn.lock", "pnpm-lock.yaml"}},
		{"declaration", "signals", []string{"package.json", "package-lock.json"}},
		{"generations", "variants", []string{"package.json", "yarn.lock"}},
		{"bun", "variants", []string{"bun.lock", "bun.lockb"}},
	} {
		project := projectAt(t, report, test.path)
		if len(project.Conflicts) != 1 || project.Conflicts[0].Kind != test.kind {
			t.Fatalf("lost %s conflict: %+v", test.path, project)
		}
		for _, file := range test.files {
			if !slices.ContainsFunc(project.Conflicts[0].Evidence, func(evidence Evidence) bool {
				return evidence.File == test.path+"/"+file
			}) {
				t.Errorf("missing %s from %+v", file, project.Conflicts)
			}
		}
		if test.kind == "signals" && len(project.Install) != 2 {
			t.Errorf("manager ambiguity hid a proposal: %+v", project)
		}
		if test.kind == "variants" && len(project.Install) > 0 {
			t.Errorf("conflicting variants emitted an install: %+v", project)
		}
	}
}

func TestRepoCannotLoadItsOwnCatalogue(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"catalogue.yaml": "version: 1\nrules: [{id: injected, sources: [local], match: {file: go.mod}, commands: {build: {argv: [unexpected]}}}]",
		"go.mod":         "module example.org/sample\n",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	project := projectAt(t, report, ".")
	if len(project.Build) != 1 || strings.Join(project.Build[0].Argv, " ") != "go build ./..." {
		t.Fatalf("repository catalogue changed proposals: %+v", project)
	}
}

func TestCMakeSubdirectoryIsNotAProject(t *testing.T) {
	catalogue, err := Builtin()
	if err != nil {
		t.Fatal(err)
	}
	root := fixture(t, map[string]string{
		"CMakeLists.txt":          "cmake_minimum_required(VERSION 3.20)\nPROJECT (sample)\nadd_subdirectory(core)\n",
		"core/CMakeLists.txt":     "add_library(core core.c)\n",
		"external/CMakeLists.txt": "cmake_minimum_required(VERSION 3.20)\n  project(external C)\n",
	})
	report, err := catalogue.Detect(root, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	var directories []string
	for _, project := range report.Projects {
		directories = append(directories, project.Dir)
	}
	if !slices.Equal(directories, []string{".", "external"}) || len(projectAt(t, report, ".").Build) != 1 {
		t.Fatalf("want only CMake projects that call project(): %+v", report.Projects)
	}
}
