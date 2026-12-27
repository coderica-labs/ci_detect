<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/logo-dark.svg">
    <img src="assets/logo-light.svg" alt="ci_detect" width="220">
  </picture>
</p>

# ci_detect

The Go package `cidetect` reports candidate install, build, test, fast test, lint and app start invocations
for a directory. Each candidate has an argument vector, a working directory
and the evidence that produced it. Paths are slash-separated and relative
to the scan root. An empty candidate list means the catalogue had no proposal
for that phase. Several candidates are alternatives for the caller to consider.

- **Install** fetches dependencies or prepares the checkout so it can build and test.
- **Build** produces artifacts through compilation, packaging or generation. A configured type checker is a conventional fallback when there is no build proposal.
- **Test** runs the project's full behavioral checks.
- **Fast test** runs a declared quick suite or a documented quick mode. It can run on its own.
- **Lint** analyzes code or project metadata for defects and lint findings.
- **App start** starts the local development server for a browser check.

The detector reads a checkout locally. It never invokes a command, starts a
process, loads rules from a checkout or uses the network. Use the built-in
catalogue or pass a trusted YAML document to the loader. Proposals can invoke
repository scripts, wrappers or files if a caller later runs them. The caller
chooses what to run and supplies the execution environment.

## Try it locally

With Go 1.26.1 or later, run this example from the root of this repository.
Replace `checkout` with an absolute path to a checkout to inspect. The
example builds an ordinary library caller in a temporary directory and prints
the JSON report. It uses the local copy of the module.

```sh
checkout=/absolute/path/to/checkout
module_dir=$(pwd -P)
module_path=$(go list -m)
example_dir=$(mktemp -d)

(
  set -e
  cd "$example_dir"
  go mod init example.com/ci-detect-example
  go mod edit -require="$module_path@v0.0.0" -replace="$module_path=$module_dir"
  cat > main.go <<EOF
package main

import (
    "encoding/json"
    "log"
    "os"

    "$module_path"
)

func main() {
    catalogue, err := cidetect.Builtin()
    if err != nil {
        log.Fatal(err)
    }
    report, err := catalogue.Detect(os.Args[1], cidetect.Limits{})
    if err != nil {
        log.Fatal(err)
    }
    output := json.NewEncoder(os.Stdout)
    output.SetIndent("", "  ")
    if err := output.Encode(report); err != nil {
        log.Fatal(err)
    }
}
EOF
  go mod tidy
  go run . "$checkout"
)
```

To try the bundled Go fixture, set `checkout="$PWD/testdata/cases/go"`.
Its build and test proposals are `go build ./...` and `go test ./...`.

## Results and scope

The supplied root is always in the report. The detector also reports directories
with matching rules, declared workspace members, and directories with their own
Git marker. A Git marker can be a regular file or directory. Its contents are
irrelevant to detection. Each rule matches within one directory and its Git
boundary. No search for a descendant manifest can promote a nested application
to the scan root. Member-level invocations use the member's own working directory.

Systems identify the matching rules, versions where observed, and evidence for
the matches. A repository may have several systems. Conflicts identify
incompatible signals, simultaneous variants, or non-unique captures. A conflict
between managers keeps both proposals and both sets of evidence. Variant conflicts withhold the rule’s proposals. A non-unique capture
withholds its invocation. The exact
limits and malformed evidence appear as errors or issues.

The walk skips Git metadata, directory links and ignored directory basenames.
A relative file link may supply evidence when its target is a regular file
already indexed in the same Git root. The report uses the link path to preserve
the checkout's actual invocation. The walk counts entries across the whole scan. The defaults are 500,000
entries and 32 directory levels below the root. Exceeding either fails the
scan. An unreadable directory below the root is an issue with its path, and
the scan continues without its contents. Structured and text parsing default to 2 MiB per file and 64 MiB
of total reads. A failed
evidence read is an issue with its file. Rules can see only indexed regular
files from the same Git root. The engine uses rooted filesystem operations
for access. Scan a stable checkout for a reproducible answer.

When a known system has a conventional command for a slot, the catalogue
supplies it with the evidence that identified the system. A bare package
manifest uses npm when no manager is selected. A Python project gets a
unittest discovery proposal, or pytest when a dependency, test directory or
configuration supports it. Build and test conventions include Gradle
assemble and check, Bazel //... and CMake or Meson with a conventional build
directory. The CMake, Meson and Autotools build proposals include their
configuration step when needed. The install slot covers dependency setup.
Nx and Turbo
can propose a named orchestrator task when the package does not declare a
script for that slot. A named script can preserve choices a tool default
cannot, such as an alternate suite or workspace scope. Django's system
check is a lint proposal because it diagnoses invalid settings, model
definitions and registrations without running behavioral tests.
An Odoo addon, identified by its `__manifest__.py`, installs its
requirements file but gets no package build or unittest proposal. Its
tests run inside an Odoo server against a database the caller chooses.

The Deno install proposal uses Deno 2 semantics. Workspace membership
comes from declared member lists in supported manifest formats. Go use
directives, Maven reactor XML and Gradle’s evaluated settings stay with
those tools.

## Choosing a candidate

Fast-test candidates identical to a full test invocation in the same
directory are omitted. The catalogue uses named quick checks and modes
that run tests on a clean checkout. A type checker contributes a build candidate only if
the project has no artifact build candidate. Application scripts can set
their own address or port; the answer includes defaults only when a tool
documents them for the proposed invocation.

Each command slot puts project commands ahead of auxiliary commands such
as documentation builds and configuration lint. Within each group,
**declared** candidates come before **conventional** candidates.
A declared candidate runs an entry point named by the repository, such as
a package script or a Make target. A conventional candidate uses the tool's
standard command for the evidence found. Within an origin, an explicit order entry takes precedence over the
ecosystem's order. For otherwise unrelated ecosystems, the detector counts
source files with the configured extensions under the project within the
same Git root. Proposals at the same rank are tied. The order
of candidates within that rank conveys no preference.

- Choose the project's own command from candidates with `auxiliary: false`.
  An auxiliary-only slot has no project command. Use its proposals for the
  specific supporting task, such as checking workflow YAML.
- With one declared candidate at the leading rank, prefer it when its cwd and scope fit the
  operation and its evidence has no unresolved conflict.
- With several declared candidates at the leading rank, use project guidance or CI to choose
  the applicable one. Retain the alternatives when the scope is unclear.
- With no declared candidate, assess the conventional candidates against
  the desired scope and prerequisites. An empty phase calls for project
  guidance or explicit configuration.

## Report contract

The Go Report returned by Detect encodes as JSON with the following field
names. Report version 2 uses arrays, including empty arrays, for collections
except optional System.variants. The table marks fields that may be omitted.
All paths, including evidence files, are relative to the scanned root and
use slash separators. A dot denotes the scanned root. Command arguments
that carry a relative path resolve from that command’s cwd.

| Object | Field | Meaning |
|---|---|---|
| Report | `version` | Integer wire version, currently 2. This is independent of the catalogue’s grammar version. |
| Report | `projects` | Project records in parent-before-child directory order, including the scan root. |
| Report | `git_roots` | Directories with a Git marker, in traversal order. |
| Report | `issues` | Directory read, evidence read or interpretation issues, ordered by file and message. |
| Project | `directory` | Project directory. |
| Project | `git_root` | Nearest Git root, including the project itself if applicable. Omitted outside recognized Git roots. |
| Project | `workspaces` | Workspaces declared by this project. |
| Project | `member_of` | Workspace ownership links from this project to the declarations that include it. |
| Project | `systems` | Direct and inherited systems that apply at this directory. |
| Project | `install`, `build`, `test`, `lint`, `fast_test`, `app_start` | The candidate arrays for each command slot. An empty array means the scan supplied no candidate. |
| Project | `conflicts` | Unresolved competing evidence for this project. |
| Workspace | `rule` | ID of the owning system rule at the declaring project. |
| Workspace | `members` | Member project directories discovered in the scan. Look them up by `directory`. |
| Workspace | `evidence` | Member and exclusion fields supplying the membership scope. |
| Workspace membership | `directory`, `rule` | Declaring directory and ID of its workspace rule. Together they identify one declaration. |
| System | `rule` | ID of the catalogue rule. |
| System | `variants` | Matched variant IDs. Omitted when there are none. Several IDs explain a variant conflict. |
| System | `version` | Version derived from evidence. Omitted when unresolved. |
| System | `inherited_from` | Directory that supplied an inherited manager. Omitted for a local match. |
| System | `evidence` | File or field observations supporting this system. |
| Candidate | `rule` | Rule that supplied the invocation. |
| Candidate | `variant` | Sole selected variant when present. |
| Candidate | `origin` | Either declared or conventional. |
| Candidate | `ecosystem` | Ecosystem of the proposing rule. An empty string means the rule has no ecosystem. |
| Candidate | `auxiliary` | True for a supporting command such as a documentation build or a configuration linter. |
| Candidate | `rank` | One-based precedence within this slot. Equal ranks are tied. |
| Candidate | `cwd` | Directory to use when launching the invocation. |
| Candidate | `argv` | Executable and its arguments, in order. |
| Candidate | `default_host`, `default_port` | Optional development-server defaults documented by the tool. Checkout configuration can override them. |
| Candidate | `evidence` | File or field observations supporting the invocation and its selection. |
| Evidence | `file` | File supplying the observation. |
| Evidence | `field` | Literal key path when selecting a structured value. Omitted for file evidence. |
| Evidence | `value` | Observed scalar when captured or tested, or the value captured from text. Omitted for presence checks and non-scalar fields. |
| Conflict | `kind` | One of `signals`, `variants` or `capture`. |
| Conflict | `subject` | Exclusive group, rule ID, or rule and capture name, according to the kind. |
| Conflict | `options` | The competing rule IDs, variant IDs, or owning rule ID for a capture. Competing captured paths appear in the evidence. |
| Conflict | `evidence` | Observations that support the competing alternatives. |
| Issue | `file`, `message` | Affected file or directory and human-readable detail. |

Evidence lists retain the observed value for a structured file and field
once. For example, a packageManager value of pnpm@10.19.0 remains that full
value in evidence. The derived system version is 10.19.0. A field
observation also establishes the file’s presence.

A workspace root exposes its discovered members and the owning rule under
`workspaces`. A member links back through `member_of` and receives the
owner’s manager and version in `systems` when the rule declares inheritance
and the member has no local manager in that exclusive class. This applies
even when the member has no scripts. A conflict between managers at the
owner is also reported on members that inherit from it. Those members
receive no inherited commands from the conflicting group. Install proposals
from the owner stay at the owner’s directory. An inherited build, test, fast test, lint or app-start
candidate evaluates the script condition at the member and uses that
member’s directory as cwd.

The following excerpts are from create-t3-turbo at 8f945b7. The root lists
13 pnpm members and proposes a root install. The Expo member reports the
same manager even though it has no build or test proposal.

```json
{
  "version": 2,
  "git_roots": ["."],
  "issues": [],
  "projects": [
    {
      "directory": ".",
      "workspaces": [{
        "rule": "pnpm",
        "members": ["apps/expo", "apps/nextjs", "apps/tanstack-start",
          "packages/api", "packages/auth", "packages/db", "packages/ui",
          "packages/validators", "tooling/eslint", "tooling/github",
          "tooling/prettier", "tooling/tailwind", "tooling/typescript"],
        "evidence": [{"file": "pnpm-workspace.yaml", "field": ["packages"]}]
      }],
      "install": [{
        "rule": "pnpm",
        "variant": "locked",
        "origin": "conventional",
        "ecosystem": "javascript",
        "auxiliary": false,
        "rank": 1,
        "cwd": ".",
        "argv": ["pnpm", "install", "--frozen-lockfile"],
        "evidence": [
          {"file": "package.json", "field": ["packageManager"], "value": "pnpm@10.19.0"},
          {"file": "pnpm-lock.yaml"},
          {"file": "pnpm-workspace.yaml"}
        ]
      }]
    },
    {
      "directory": "apps/expo",
      "member_of": [{"directory": ".", "rule": "pnpm"}],
      "systems": [{
        "rule": "pnpm",
        "variants": ["locked"],
        "version": "10.19.0",
        "inherited_from": ".",
        "evidence": [
          {"file": "package.json", "field": ["packageManager"], "value": "pnpm@10.19.0"},
          {"file": "pnpm-lock.yaml"},
          {"file": "pnpm-workspace.yaml", "field": ["packages"]}
        ]
      }],
      "install": [],
      "build": [],
      "test": []
    }
  ]
}
```

## Rule document

An **ecosystems** entry names file **extensions**, an optional **prefer**
list of rules from that ecosystem, and an optional **auxiliary** flag.
Each rule refers to its ecosystem by name. Extensions include the leading
dot. A preference list orders its members for every command slot. When a
rule has no declared relation to another rule in its ecosystem, the linter
asks for one if the two can answer the same slot differently.

```yaml
ecosystems:
  native:
    extensions: [.c, .cc, .cpp, .h, .hpp]
    prefer:
    - autotools
    - meson
    - cmake
```

The top-level **order** list declares precedence by command slot. Each item
names the applicable **slots**, at least two rule IDs in **prefer** order,
and an optional **when** condition on evidence in the current project.
The list forms a chain and the preference is transitive. Rule file position
does not set command order. The loader checks explicit relations in each slot for cycles.
An explicit relation can reverse a group preference. When a group edge
would complete a cycle with explicit relations, detection drops that
weaker edge.

```yaml
order:
- slots: [install, build, test, lint]
  prefer: [cargo, uv]
  when:
    file: pyproject.toml
    field: [build-system, build-backend]
    equals: maturin
```

A document has **version: 1**, an optional list of directory basenames to
**ignore**, and a **rules** list. Unknown keys and invalid paths fail loading.
Each rule has a unique **id**, **sources** with official documentation first,
and **match** containing evidence owned by the rule. Optional **when** supplies
shared context without claiming that context as evidence. Optional
**supersedes** lists weaker rule IDs. If both rules match in a directory, only
the stronger rule supplies results. Supersession is transitive and acyclic.
An **exclusive** label marks rules whose simultaneous evidence is a repository
conflict, such as competing JavaScript package managers.

A command with **launcher** names an exclusive group in the top-level
**launchers** map. Each group maps member rule IDs to literal argv prefixes
and includes a **default** prefix. The only matched local or inherited
manager supplies the prefix and supporting evidence. Competing managers
withhold the binary proposal. With no manager evidence, use the default.
For example, `launcher: javascript-manager` and `argv: [eslint, "."]`
use `bun x eslint .` under Bun, `pnpm exec eslint .` under pnpm, and
`npx eslint .` under npm or with no identified manager.

Conditions are **every**, **some**, **not**, **version**, or a file selector.
The positive selectors in a rule's match claim a filename pattern and field
within the candidate cwd. Load rejects overlapping claims without supersession.
Explicit equality and prefix tests on a shared field can prove claims disjoint.
The engine treats other overlapping regex selectors on the same file and field
as potential conflicts. Put shared context in **when**. The negative side of a
condition owns no evidence.

File selectors support a literal relative path, single-star basename globs
and a single brace group of basename alternatives. Parent directories are
literal. A **field** is a list of keys, so keys may contain dots or slashes.
A key of `"*"` matches each map key or list index at that level. Evidence
uses the actual key or index. A selector with **directory: true** matches
an indexed directory in the same Git root and reads no file contents. **format** optionally selects json, jsonc, yaml, toml
or text. The extension supplies the default. Unrecognized extensions
default to text. A bare
selector checks presence. **equals** and **prefix** check string values.
An equality test can also compare a boolean to `"true"` or `"false"`.
**matches** applies an RE2 pattern to a selected string or the file's text. A
capture group supplies the first captured value. A bare file capture supplies
its cwd-relative path with a leading dot-slash. Files named by selectors cannot
resolve across a nested Git boundary.

A rule's **version** list contains ordered selectors, each with an optional
**when**. The first enabled selector with one nonempty string supplies the
version. A condition such as **version: ">=2"** compares its numeric major
version. The comparisons
are =, <, <=, > and >=. These comparisons refer to generations, so a prerelease
still belongs to its numeric major. Version conditions are available in variants
and invocations. Variants can use independent evidence such
as a lockfile header in the same condition. Each variant has **id**, **match**,
and optional **commands**. A sole matching variant overlays the rule's commands
phase by phase. Competing variants are reported together. Bun's binary and
text lockfiles use this same mechanism.

**commands** maps install, build, test, fast_test, lint and app_start to invocations. Each has **argv**,
an optional **when**, and an optional **capture** map from names to selectors.
Set **origin: declared** when the evidence names the entry point. The
default origin is **conventional**.
A placeholder occupies a whole non-executable argument. Its selector must
produce exactly one usable value. **append** can add literal arguments when
its **when** condition holds. YAML anchors may reuse conditions inside a trusted
document. A conventional build invocation can set
**type_check: true** to participate only as a fallback. An app_start
invocation can specify **default_host** and **default_port**.

**workspaces** lists **members** selectors for arrays of path globs, an
optional **exclude** selector and a member **manifest** basename. Prefix a
member pattern with an exclamation mark to exclude it. Workspace patterns
apply within the owning rule's Git root. Set **inherit: true** to offer its
build and test invocations at member cwd with their conditions evaluated there,
when no local rule in the same exclusive class already supplies the manager.
Inheritance keeps install proposals at the owning project.

For npm, pnpm and Yarn the catalogue reads top-level packageManager first
and uses devEngines.packageManager when the top-level field is absent.
The latter can establish the manager even when it gives a version range.
Only an exact version supplies a numeric generation from that field.

The dotnet version is the SDK version in global.json. The node and ruby
rules read the runtime version files .nvmrc, .node-version and
.ruby-version. They propose no commands. The runtime and its version
appear in `systems`, and the project's other rules supply the invocations.
A version file that names an alias, such as lts/iron, identifies the
runtime without a version.

## Contributing a rule

Start with a fixture supplying the evidence you expect to see on a checkout.
Add the rule or variant to catalogue.yaml and its expected invocations to
testdata/cases.json. Link the tool's documentation and each source of borrowed
knowledge in the rule and in ACKNOWLEDGEMENTS. Prefer a smaller positive claim
and explicit context. If a rule can find a tool but has no supported invocation,
make the missing choice clear in the rule's fixture and documentation.

From the repository root, run the tests with the race detector.

    go test -race ./...

The engine and fixtures use the [Apache 2.0 license](LICENSE). See
[ACKNOWLEDGEMENTS](ACKNOWLEDGEMENTS) for sources and the libraries used.

## Linting a rule file

Open the same trusted YAML document you would pass to Load. Pass its reader
and any local checkouts to the Go linter. Omit the sample roots for a static
check. The detector does not run the proposed commands during this check.

    findings, err := cidetect.Lint(ruleFile, sampleRoots, cidetect.Limits{})

| Finding | Meaning |
|---|---|
| invalid | The rule document has a loader error such as an unknown field or rule ID, or a precedence or supersession cycle. |
| overlap | Two rules claim the same evidence with no exclusive group or supersession. Such a claim is an error. An existing relation accounts for the overlap. |
| contradiction | Two rules can propose different invocations in one slot and origin within one ecosystem without an applicable relation. This is a static warning. |
| unordered-sample | Rules from one ecosystem tied at the reported path and slot without an applicable relation. This is an error. |
| sample-evidence | A sample file could not supply usable evidence, for example because parsing failed or the file exceeded the read limit. This is an error with the sample root and relative file path. |
| dead | The conditions of a rule or variant cannot all hold. |
| variant-overlap | Two variants can match the same project. Use variant_conflicts to acknowledge a deliberate pair, such as a Yarn version and an incompatible lock header. Runtime reports still show the conflict. |
| shadowed | A superseding rule always suppresses the rule, or a variant always has a competing match and cannot emit its command. |
| redundant | A rule or variant is unreachable and can be removed, or a precedence declaration cannot affect any pair of proposals. |

Each finding includes its level, certainty and resolution. It includes rule
IDs and evidence where applicable. File or fixed-value facts can prove an
intersection or exclusion. For globs and regexes, possible means the linter
could not prove the conditions apart. The test suite lints the bundled
catalogue against its fixtures. To run just that check, use

    go test -run '^TestBundledCataloguePassesLint$' -count=1 .
