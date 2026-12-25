package cidetect

import (
	"cmp"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// Report contains detection results in directory order. All paths use slash
// separators and are relative to the supplied root. An empty GitRoot means
// there was no Git marker in the scanned ancestry.
type Report struct {
	Version  int       `json:"version"`
	Projects []Project `json:"projects"`
	GitRoots []string  `json:"git_roots"`
	Issues   []Issue   `json:"issues"`
}

type Project struct {
	Dir        string                `json:"directory"`
	GitRoot    string                `json:"git_root,omitempty"`
	Workspaces []Workspace           `json:"workspaces"`
	MemberOf   []WorkspaceMembership `json:"member_of"`
	Systems    []System              `json:"systems"`
	Install    []Candidate           `json:"install"`
	Build      []Candidate           `json:"build"`
	Test       []Candidate           `json:"test"`
	Lint       []Candidate           `json:"lint"`
	FastTest   []Candidate           `json:"fast_test"`
	AppStart   []Candidate           `json:"app_start"`
	Conflicts  []Conflict            `json:"conflicts"`
}

type Workspace struct {
	Rule     string     `json:"rule"`
	Members  []string   `json:"members"`
	Evidence []Evidence `json:"evidence"`
}

type WorkspaceMembership struct {
	Dir  string `json:"directory"`
	Rule string `json:"rule"`
}

type System struct {
	Rule          string     `json:"rule"`
	Variants      []string   `json:"variants,omitempty"`
	Version       string     `json:"version,omitempty"`
	InheritedFrom string     `json:"inherited_from,omitempty"`
	Evidence      []Evidence `json:"evidence"`
}

// CandidateOrigin distinguishes a repository-declared entry point from a
// tool's conventional invocation for the observed project.
type CandidateOrigin string

const (
	OriginDeclared     CandidateOrigin = "declared"
	OriginConventional CandidateOrigin = "conventional"
)

type Candidate struct {
	Rule        string          `json:"rule"`
	Variant     string          `json:"variant,omitempty"`
	Origin      CandidateOrigin `json:"origin"`
	Ecosystem   string          `json:"ecosystem"`
	Auxiliary   bool            `json:"auxiliary"`
	Rank        int             `json:"rank"`
	Dir         string          `json:"cwd"`
	Argv        []string        `json:"argv"`
	Evidence    []Evidence      `json:"evidence"`
	DefaultHost string          `json:"default_host,omitempty"`
	DefaultPort int             `json:"default_port,omitempty"`
	typeCheck   bool
	launcher    string
}

type Evidence struct {
	File  string   `json:"file"`
	Field []string `json:"field,omitempty"`
	Value string   `json:"value,omitempty"` // observed scalar or text capture
}

type Conflict struct {
	Kind     string     `json:"kind"` // signals, variants, or capture
	Subject  string     `json:"subject"`
	Options  []string   `json:"options"`
	Evidence []Evidence `json:"evidence"`
}

type Issue struct {
	File    string `json:"file"`
	Message string `json:"message"`
}

type observation struct {
	evidence Evidence
	value    any
}

type scan struct {
	tree    *tree
	issues  map[Issue]bool
	sources map[string]map[string]int
}

// Detect applies a loaded catalogue without executing anything in the target.
// Each proposal supplies an independently launchable argv.
func (c *Catalogue) Detect(rootPath string, limits Limits) (Report, error) {
	return c.detect(rootPath, limits, nil)
}

func (c *Catalogue) detect(rootPath string, limits Limits, observe func(Project)) (Report, error) {
	report := Report{Version: 2, Projects: []Project{}, GitRoots: []string{}, Issues: []Issue{}}
	limits, err := limits.defaults()
	if err != nil {
		return report, err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return report, err
	}
	defer func() { _ = root.Close() }()
	t := &tree{root: root, limits: limits, directories: make(map[string]*directory),
		cache: make(map[documentKey]parsedDocument)}
	if err := t.walk(".", "", 0, c.ignore); err != nil {
		return report, err
	}
	t.indexFileLinks()
	s := scan{tree: t, issues: make(map[Issue]bool), sources: t.countSources(c.extensions)}
	for _, issue := range t.issues {
		s.issues[issue] = true
	}
	members := make(map[string][]membership)
	for _, name := range t.order {
		dir := t.directories[name]
		project := Project{
			Dir: name, GitRoot: dir.git, Workspaces: []Workspace{},
			MemberOf: []WorkspaceMembership{}, Systems: []System{},
			Install: []Candidate{}, Build: []Candidate{}, Test: []Candidate{}, Lint: []Candidate{},
			FastTest: []Candidate{}, AppStart: []Candidate{}, Conflicts: []Conflict{},
		}
		if dir.git == name {
			report.GitRoots = append(report.GitRoots, name)
		}
		s.rules(c, dir, &project, members)
		c.prepareCandidates(&project)
		if slices.ContainsFunc(project.Build, func(candidate Candidate) bool { return !candidate.Auxiliary && !candidate.typeCheck }) {
			project.Build = slices.DeleteFunc(project.Build, func(candidate Candidate) bool { return !candidate.Auxiliary && candidate.typeCheck })
		}
		project.FastTest = slices.DeleteFunc(project.FastTest, func(quick Candidate) bool {
			return slices.ContainsFunc(project.Test, func(full Candidate) bool {
				return quick.Dir == full.Dir && slices.Equal(quick.Argv, full.Argv)
			})
		})
		for _, slot := range commandSlots {
			phase := project.candidates(slot)
			s.orderCandidates(c, dir, slot, *phase)
		}
		if observe != nil {
			observe(project)
		}
		if name == "." || dir.git == name || len(project.Systems) > 0 || len(members[name]) > 0 {
			report.Projects = append(report.Projects, project)
		}
	}
	for issue := range s.issues {
		report.Issues = append(report.Issues, issue)
	}
	slices.SortFunc(report.Issues, func(a, b Issue) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Message, b.Message))
	})
	return report, nil
}

func (c *Catalogue) prepareCandidates(project *Project) {
	for _, slot := range commandSlots {
		phase := project.candidates(slot)
		ready := (*phase)[:0]
		for _, candidate := range *phase {
			candidate.Ecosystem = c.index[candidate.Rule].Ecosystem
			candidate.Auxiliary = c.auxiliary(candidate.Rule)
			if c.applyLauncher(project.Systems, &candidate) {
				ready = append(ready, candidate)
			}
		}
		*phase = ready
	}
}

func (c *Catalogue) applyLauncher(systems []System, candidate *Candidate) bool {
	if candidate.launcher == "" {
		return true
	}
	prefixes := c.launchers[candidate.launcher]
	prefix := prefixes["default"]
	var manager string
	for _, system := range systems {
		if c.index[system.Rule].Exclusive != candidate.launcher {
			continue
		}
		if manager != "" && manager != system.Rule {
			return false
		}
		manager = system.Rule
		prefix = prefixes[manager]
		candidate.Evidence = append(candidate.Evidence, system.Evidence...)
	}
	candidate.Argv = append(slices.Clone(prefix), candidate.Argv...)
	candidate.Evidence = uniqueEvidence(candidate.Evidence)
	candidate.launcher = ""
	return true
}

func (s scan) selectFiles(dir *directory, selector selector) ([]observation, bool) {
	parent := s.tree.directories[path.Join(dir.path, path.Dir(selector.File))]
	if parent == nil || parent.git != dir.git {
		return nil, true
	}
	valid := true
	var found []observation
	names := parent.files
	if selector.Directory {
		names = parent.children
	}
	for _, base := range names {
		if !slices.ContainsFunc(selector.patterns, func(pattern string) bool {
			matched, _ := path.Match(pattern, base)
			return matched
		}) {
			continue
		}
		file := path.Join(parent.path, base)
		if selector.Directory && s.tree.directories[file].git != dir.git {
			continue
		}
		fileValue := "./" + path.Join(path.Dir(selector.File), base)
		if selector.Format == "" && len(selector.Field) == 0 && selector.Equals == nil && selector.Prefix == "" && selector.regex == nil {
			found = append(found, observation{evidence: Evidence{File: file}, value: fileValue})
			continue
		}
		value, err := s.tree.document(file, selectorFormat(base, selector.Format))
		if err != nil {
			s.issues[Issue{file, err.Error()}] = true
			valid = false
			continue
		}
		lookup(value, selector.Field, func(value any, fields []string) {
			item := observation{evidence: Evidence{File: file, Field: slices.Clone(fields)}, value: fileValue}
			if len(fields) > 0 {
				item.value = value
			}
			if selector.Equals != nil || selector.Prefix != "" || selector.regex != nil {
				text, ok := value.(string)
				if boolean, isBool := value.(bool); isBool && selector.Equals != nil {
					text, ok = strconv.FormatBool(boolean), true
				}
				if !ok || selector.Equals != nil && *selector.Equals != text || !strings.HasPrefix(text, selector.Prefix) {
					return
				}
				if len(fields) > 0 {
					item.evidence.Value = text
				}
				if selector.regex != nil {
					match := selector.regex.FindStringSubmatch(text)
					if match == nil {
						return
					}
					if len(match) > 1 {
						item.value = match[1]
						if len(fields) == 0 {
							item.evidence.Value = match[1]
						}
					}
				}
			}
			found = append(found, item)
		})
	}
	return found, valid
}

func evidence(observations []observation) []Evidence {
	var result []Evidence
	for _, item := range observations {
		result = append(result, item.evidence)
	}
	return result
}

// The second result records whether a read failed. In particular a failed read
// cannot become positive evidence through Not.
func (s scan) match(dir *directory, condition condition, version string) ([]Evidence, bool, bool) {
	switch {
	case condition.rangeCheck != nil:
		return nil, condition.rangeCheck.matches(version), true
	case condition.File != "":
		observations, valid := s.selectFiles(dir, condition.selector)
		return evidence(observations), len(observations) > 0, valid
	case condition.Not != nil:
		_, matches, valid := s.match(dir, *condition.Not, version)
		return nil, valid && !matches, valid
	case condition.Every != nil:
		var found []Evidence
		matches, valid := true, true
		for _, child := range condition.Every {
			proof, yes, readable := s.match(dir, child, version)
			found = append(found, proof...)
			matches = matches && yes
			valid = valid && readable
		}
		return found, matches, valid
	default:
		var found []Evidence
		matches, valid := false, true
		for _, child := range condition.Some {
			proof, yes, readable := s.match(dir, child, version)
			if yes {
				found = append(found, proof...)
			}
			matches = matches || yes
			valid = valid && readable
		}
		return found, matches, valid
	}
}

type matchedRule struct {
	rule  rule
	proof []Evidence
}

func (s scan) rules(c *Catalogue, dir *directory, project *Project, members map[string][]membership) {
	var matches []matchedRule
	suppressed := make(map[string]bool)
	groups := make(map[string][]matchedRule)
	for _, entry := range c.rules {
		proof, yes, _ := s.match(dir, entry.Match, "")
		if !yes {
			continue
		}
		if entry.When != nil {
			context, allowed, _ := s.match(dir, *entry.When, "")
			if !allowed {
				continue
			}
			proof = append(proof, context...)
		}
		matches = append(matches, matchedRule{entry, proof})
		for _, id := range c.superseded[entry.ID] {
			suppressed[id] = true
		}
	}
	for _, member := range members[dir.path] {
		if !member.inherit || slices.ContainsFunc(matches, func(local matchedRule) bool {
			return member.exclusive != "" && local.rule.Exclusive == member.exclusive && !suppressed[local.rule.ID]
		}) {
			continue
		}
		// The inherited manager also replaces a generic local fallback.
		for _, id := range c.superseded[member.system.Rule] {
			suppressed[id] = true
		}
	}
	matches = slices.DeleteFunc(matches, func(match matchedRule) bool { return suppressed[match.rule.ID] })
	for _, match := range matches {
		entry := match.rule
		if entry.Exclusive != "" {
			groups[entry.Exclusive] = append(groups[entry.Exclusive], match)
		}
	}
	groupConflicts := make(map[string]*Conflict)
	var names []string
	for group := range groups {
		names = append(names, group)
	}
	slices.Sort(names)
	for _, name := range names {
		if len(groups[name]) < 2 {
			continue
		}
		conflict := Conflict{Kind: "signals", Subject: name}
		for _, match := range groups[name] {
			conflict.Options = append(conflict.Options, match.rule.ID)
			conflict.Evidence = append(conflict.Evidence, match.proof...)
		}
		conflict.Evidence = uniqueEvidence(conflict.Evidence)
		groupConflicts[name] = &conflict
	}
	for _, match := range matches {
		entry := match.rule
		system, selected, variant := s.result(dir, project, match)
		for _, workspace := range entry.Workspaces {
			inherited := commands{}
			if workspace.Inherit {
				inherited = selected
				inherited.Install = nil
			}
			s.workspace(dir, project, workspace, members, membership{
				owner: dir.path, system: system, variant: variant, commands: inherited,
				exclusive: entry.Exclusive, conflict: groupConflicts[entry.Exclusive], inherit: workspace.Inherit,
			})
		}
	}
	reportedConflicts := make(map[*Conflict]bool)
	for _, member := range members[dir.path] {
		project.MemberOf = append(project.MemberOf, WorkspaceMembership{Dir: member.owner, Rule: member.system.Rule})
		if !member.inherit {
			continue
		}
		// An explicitly matched local manager describes this project's own
		// commands. Inherit only when the member supplied no manager evidence.
		if member.exclusive != "" && len(groups[member.exclusive]) > 0 {
			continue
		}
		inherited := member.system
		inherited.InheritedFrom = member.owner
		project.Systems = append(project.Systems, inherited)
		if conflict := member.conflict; conflict != nil {
			if !reportedConflicts[conflict] {
				project.Conflicts = append(project.Conflicts, *conflict)
				reportedConflicts[conflict] = true
			}
			continue
		}
		s.commands(dir, project, inherited, member.variant, member.commands)
	}
	for _, name := range names {
		if conflict := groupConflicts[name]; conflict != nil {
			project.Conflicts = append(project.Conflicts, *conflict)
		}
	}
}

func (s scan) result(dir *directory, project *Project, match matchedRule) (System, commands, string) {
	entry := match.rule
	system := System{Rule: entry.ID, Evidence: slices.Clone(match.proof)}
	for _, source := range entry.Version {
		if source.When != nil {
			_, allowed, _ := s.match(dir, *source.When, "")
			if !allowed {
				continue
			}
		}
		found, valid := s.selectFiles(dir, source.selector)
		if valid && len(found) == 1 {
			version, ok := found[0].value.(string)
			if !ok || version == "" {
				continue
			}
			system.Version = version
			system.Evidence = append(system.Evidence, found[0].evidence)
			break
		}
	}
	var variants []variant
	for _, variant := range entry.Variants {
		proof, yes, _ := s.match(dir, variant.Match, system.Version)
		if yes {
			system.Variants = append(system.Variants, variant.ID)
			system.Evidence = append(system.Evidence, proof...)
			variants = append(variants, variant)
		}
	}
	system.Evidence = uniqueEvidence(system.Evidence)
	project.Systems = append(project.Systems, system)
	switch len(variants) {
	case 0:
		s.commands(dir, project, system, "", entry.Commands)
		return system, entry.Commands, ""
	case 1:
		selected := mergeCommands(entry.Commands, variants[0].Commands)
		s.commands(dir, project, system, variants[0].ID, selected)
		return system, selected, variants[0].ID
	default:
		project.Conflicts = append(project.Conflicts, Conflict{
			Kind: "variants", Subject: entry.ID, Options: slices.Clone(system.Variants), Evidence: system.Evidence,
		})
		return system, commands{}, ""
	}
}

func mergeCommands(base, override commands) commands {
	for _, slot := range commandSlots {
		if command := *override.at(slot); command != nil {
			*base.at(slot) = command
		}
	}
	return base
}

func (s scan) commands(dir *directory, project *Project, system System, variant string, commands commands) {
	for _, slot := range commandSlots {
		if candidate, ok := s.proposal(dir, project, system, variant, *commands.at(slot)); ok {
			output := project.candidates(slot)
			*output = append(*output, candidate)
		}
	}
}

func (s scan) proposal(dir *directory, project *Project, system System, variant string, command *invocation) (Candidate, bool) {
	if command == nil {
		return Candidate{}, false
	}
	proof := slices.Clone(system.Evidence)
	if command.When != nil {
		context, yes, _ := s.match(dir, *command.When, system.Version)
		if !yes {
			return Candidate{}, false
		}
		proof = append(proof, context...)
	}
	argv := slices.Clone(command.Argv)
	for i, argument := range argv {
		if !strings.HasPrefix(argument, "${") {
			continue
		}
		name := argument[2 : len(argument)-1]
		found, valid := s.selectFiles(dir, command.Capture[name])
		if len(found) > 1 {
			conflict := Conflict{"capture", system.Rule + "." + name, []string{system.Rule}, evidence(found)}
			if !slices.ContainsFunc(project.Conflicts, func(existing Conflict) bool {
				return existing.Kind == conflict.Kind && existing.Subject == conflict.Subject
			}) {
				project.Conflicts = append(project.Conflicts, conflict)
			}
		}
		if !valid || len(found) != 1 {
			return Candidate{}, false
		}
		value, ok := found[0].value.(string)
		if !ok || value == "" || len(value) > 4096 || strings.HasPrefix(value, "-") || strings.ContainsRune(value, 0) {
			s.issues[Issue{found[0].evidence.File, "capture is not a usable argv value"}] = true
			return Candidate{}, false
		}
		argv[i] = value
		if found[0].evidence.Value == "" && len(found[0].evidence.Field) > 0 {
			found[0].evidence.Value = value
		}
		proof = append(proof, found[0].evidence)
	}
	for _, tail := range command.Append {
		context, yes, valid := s.match(dir, tail.When, system.Version)
		if !valid {
			return Candidate{}, false
		}
		if yes {
			proof = append(proof, context...)
			argv = append(argv, tail.Argv...)
		}
	}
	return Candidate{
		Rule: system.Rule, Variant: variant, Origin: command.Origin, Dir: dir.path,
		Argv: argv, Evidence: uniqueEvidence(proof),
		DefaultHost: command.DefaultHost, DefaultPort: command.DefaultPort, typeCheck: command.TypeCheck, launcher: command.Launcher,
	}, true
}

func uniqueEvidence(values []Evidence) []Evidence {
	result := make([]Evidence, 0, len(values))
	for _, value := range values {
		if len(value.Field) == 0 && value.Value == "" && slices.ContainsFunc(values, func(other Evidence) bool {
			return value.File == other.File && (len(other.Field) > 0 || other.Value != "")
		}) {
			continue
		}
		index := slices.IndexFunc(result, func(other Evidence) bool {
			return value.File == other.File && slices.Equal(value.Field, other.Field) &&
				(len(value.Field) > 0 || value.Value == other.Value)
		})
		if index < 0 {
			result = append(result, value)
		} else if result[index].Value == "" {
			result[index].Value = value.Value
		}
	}
	return result
}

type membership struct {
	owner     string
	system    System
	variant   string
	commands  commands
	exclusive string
	conflict  *Conflict
	inherit   bool
}

func (s scan) workspace(dir *directory, project *Project, workspace workspace, members map[string][]membership, member membership) {
	include, proof := s.patterns(dir, workspace.Members)
	if len(proof) == 0 {
		return
	}
	var exclude []string
	if workspace.Exclude != nil {
		patterns, exclusionProof := s.patterns(dir, *workspace.Exclude)
		exclude = patterns
		proof = append(proof, exclusionProof...)
	}
	member.system.Evidence = uniqueEvidence(append(slices.Clone(member.system.Evidence), proof...))
	index := slices.IndexFunc(project.Workspaces, func(other Workspace) bool { return other.Rule == member.system.Rule })
	if index < 0 {
		index = len(project.Workspaces)
		project.Workspaces = append(project.Workspaces, Workspace{Rule: member.system.Rule, Members: []string{}})
	}
	declared := &project.Workspaces[index]
	declared.Evidence = uniqueEvidence(append(declared.Evidence, proof...))
	positive := include[:0]
	for _, pattern := range include {
		if negative, ok := strings.CutPrefix(pattern, "!"); ok {
			exclude = append(exclude, negative)
		} else {
			positive = append(positive, pattern)
		}
	}
	for _, name := range s.tree.order {
		relative := name
		if dir.path != "." {
			var child bool
			relative, child = strings.CutPrefix(name, dir.path+"/")
			if !child {
				continue
			}
		}
		target := s.tree.directories[name]
		if name == dir.path || target.git != dir.git || !slices.Contains(target.files, workspace.Manifest) {
			continue
		}
		if matchesGlob(positive, relative) && !matchesGlob(exclude, relative) {
			if !slices.Contains(declared.Members, name) {
				declared.Members = append(declared.Members, name)
			}
			if !slices.ContainsFunc(members[name], func(other membership) bool {
				return other.owner == dir.path && other.system.Rule == member.system.Rule
			}) {
				members[name] = append(members[name], member)
			}
		}
	}
}

func matchesGlob(patterns []string, relative string) bool {
	return slices.ContainsFunc(patterns, func(pattern string) bool {
		match, _ := doublestar.Match(pattern, relative)
		return match
	})
}

func (s scan) patterns(dir *directory, selector selector) ([]string, []Evidence) {
	var patterns []string
	var proof []Evidence
	observations, _ := s.selectFiles(dir, selector)
	for _, observation := range observations {
		list, ok := observation.value.([]any)
		if !ok {
			continue
		}
		proof = append(proof, observation.evidence)
		for _, item := range list {
			pattern, ok := item.(string)
			pattern = strings.TrimPrefix(pattern, "./")
			if !ok || !localPath(strings.TrimPrefix(pattern, "!")) || !doublestar.ValidatePattern(strings.TrimPrefix(pattern, "!")) {
				s.issues[Issue{observation.evidence.File, "invalid workspace path pattern"}] = true
				continue
			}
			patterns = append(patterns, pattern)
		}
	}
	return patterns, proof
}
