// Package cidetect proposes repository commands from declarative evidence.
package cidetect

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Catalogue is an immutable set of validated detection rules.
type Catalogue struct {
	rules      []rule
	ignore     []string
	superseded map[string][]string
	order      []ordering
	index      map[string]*rule
	ecosystems map[string]ecosystem
	extensions map[string][]string
	launchers  map[string]map[string][]string
}

type document struct {
	Version    int                            `yaml:"version"`
	Ignore     []string                       `yaml:"ignore"`
	Rules      []rule                         `yaml:"rules"`
	Order      []ordering                     `yaml:"order"`
	Ecosystems map[string]ecosystem           `yaml:"ecosystems"`
	Launchers  map[string]map[string][]string `yaml:"launchers"`
}

type rule struct {
	ID               string          `yaml:"id"`
	Ecosystem        string          `yaml:"ecosystem"`
	Sources          []string        `yaml:"sources"`
	Match            condition       `yaml:"match"`
	When             *condition      `yaml:"when"`
	Exclusive        string          `yaml:"exclusive"`
	Supersedes       []string        `yaml:"supersedes"`
	Version          []versionSource `yaml:"version"`
	Variants         []variant       `yaml:"variants"`
	VariantConflicts [][2]string     `yaml:"variant_conflicts"`
	Commands         commands        `yaml:"commands"`
	Workspaces       []workspace     `yaml:"workspaces"`
}

type versionSource struct {
	When     *condition `yaml:"when"`
	selector `yaml:",inline"`
}

type variant struct {
	ID       string    `yaml:"id"`
	Match    condition `yaml:"match"`
	Commands commands  `yaml:"commands"`
}

type commands struct {
	Install  *invocation `yaml:"install"`
	Build    *invocation `yaml:"build"`
	Test     *invocation `yaml:"test"`
	Lint     *invocation `yaml:"lint"`
	FastTest *invocation `yaml:"fast_test"`
	AppStart *invocation `yaml:"app_start"`
}

type invocation struct {
	Origin      CandidateOrigin     `yaml:"origin"`
	Argv        []string            `yaml:"argv"`
	Launcher    string              `yaml:"launcher"`
	When        *condition          `yaml:"when"`
	Capture     map[string]selector `yaml:"capture"`
	Append      []conditionalArgs   `yaml:"append"`
	TypeCheck   bool                `yaml:"type_check"`
	DefaultHost string              `yaml:"default_host"`
	DefaultPort int                 `yaml:"default_port"`
}

type conditionalArgs struct {
	When condition `yaml:"when"`
	Argv []string  `yaml:"argv"`
}

type workspace struct {
	Members  selector  `yaml:"members"`
	Exclude  *selector `yaml:"exclude"`
	Manifest string    `yaml:"manifest"`
	Inherit  bool      `yaml:"inherit"`
}

type condition struct {
	Every      []condition `yaml:"every"`
	Some       []condition `yaml:"some"`
	Not        *condition  `yaml:"not"`
	Version    string      `yaml:"version"`
	rangeCheck *majorCheck
	selector   `yaml:",inline"`
}

type selector struct {
	File      string   `yaml:"file"`
	Directory bool     `yaml:"directory"`
	Field     []string `yaml:"field"`
	Format    string   `yaml:"format"`
	Equals    *string  `yaml:"equals"`
	Prefix    string   `yaml:"prefix"`
	Matches   string   `yaml:"matches"`
	regex     *regexp.Regexp
	patterns  []string
}

// Load reads a trusted rule document. It rejects unknown fields, ambiguous
// evidence claims, and cycles in supersession.
func Load(reader io.Reader) (*Catalogue, error) {
	catalogue, err := parseCatalogue(reader)
	if err != nil {
		return nil, err
	}
	for _, finding := range catalogue.claimFindings() {
		if finding.Level == "error" {
			return nil, errors.New(finding.Message + "; " + finding.Resolution)
		}
	}
	return catalogue, nil
}

func parseCatalogue(reader io.Reader) (*Catalogue, error) {
	const maxCatalogueBytes = 2 << 20
	content, err := io.ReadAll(io.LimitReader(reader, maxCatalogueBytes+1))
	if err != nil {
		return nil, err
	}
	if len(content) > maxCatalogueBytes {
		return nil, errors.New("catalogue exceeds size limit")
	}
	decoder := yaml.NewDecoder(strings.NewReader(string(content)))
	decoder.KnownFields(true)
	var doc document
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode catalogue: %w", err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("expected one catalogue document")
	}
	if doc.Version != 1 || len(doc.Rules) == 0 {
		return nil, errors.New("expected catalogue version 1 with at least one rule")
	}
	for _, name := range doc.Ignore {
		if !localPath(name) || name == "." || path.Base(name) != name {
			return nil, fmt.Errorf("invalid ignored directory %q", name)
		}
	}
	index := make(map[string]*rule, len(doc.Rules))
	for i := range doc.Rules {
		entry := &doc.Rules[i]
		if entry.ID == "" || index[entry.ID] != nil {
			return nil, fmt.Errorf("empty or repeated rule ID %q", entry.ID)
		}
		index[entry.ID] = entry
		if err := entry.validate(); err != nil {
			return nil, fmt.Errorf("rule %s: %w", entry.ID, err)
		}
	}
	if err := validateLaunchers(doc.Launchers, index); err != nil {
		return nil, err
	}

	reaches := make(map[string]map[string]bool, len(index))
	for _, entry := range doc.Rules {
		seen := make(map[string]bool)
		var visit func(string) error
		visit = func(id string) error {
			if id == entry.ID {
				return fmt.Errorf("supersedes cycle through %s", id)
			}
			target := index[id]
			if target == nil {
				return fmt.Errorf("%s supersedes unknown rule %s", entry.ID, id)
			}
			if seen[id] {
				return nil
			}
			seen[id] = true
			for _, next := range target.Supersedes {
				if err := visit(next); err != nil {
					return err
				}
			}
			return nil
		}
		for _, id := range entry.Supersedes {
			if err := visit(id); err != nil {
				return nil, err
			}
		}
		reaches[entry.ID] = seen
	}
	superseded := make(map[string][]string, len(reaches))
	for id, targets := range reaches {
		for target := range targets {
			superseded[id] = append(superseded[id], target)
		}
	}
	if err := validateOrder(doc.Order, index); err != nil {
		return nil, err
	}
	catalogue := &Catalogue{rules: doc.Rules, ignore: doc.Ignore, superseded: superseded,
		order: doc.Order, index: index, ecosystems: doc.Ecosystems, launchers: doc.Launchers}
	if err := catalogue.indexEcosystems(); err != nil {
		return nil, err
	}
	return catalogue, nil
}

func validateLaunchers(launchers map[string]map[string][]string, rules map[string]*rule) error {
	for group, prefixes := range launchers {
		if group == "" || len(prefixes["default"]) == 0 {
			return fmt.Errorf("launcher %q requires a group and a default prefix", group)
		}
		for id, prefix := range prefixes {
			if id != "default" && (rules[id] == nil || rules[id].Exclusive != group) {
				return fmt.Errorf("launcher %s names rule %s outside the group", group, id)
			}
			if len(prefix) == 0 || slices.ContainsFunc(prefix, func(arg string) bool {
				return arg == "" || strings.Contains(arg, "${") || strings.ContainsRune(arg, 0)
			}) {
				return fmt.Errorf("launcher %s for %s needs a literal argv prefix", group, id)
			}
		}
	}
	for _, entry := range rules {
		if prefixes := launchers[entry.Exclusive]; prefixes != nil && len(prefixes[entry.ID]) == 0 {
			return fmt.Errorf("launcher %s needs a prefix for %s", entry.Exclusive, entry.ID)
		}
		sets := []commands{entry.Commands}
		for _, variant := range entry.Variants {
			sets = append(sets, variant.Commands)
		}
		for _, set := range sets {
			for _, slot := range commandSlots {
				if command := *set.at(slot); command != nil && command.Launcher != "" && launchers[command.Launcher] == nil {
					return fmt.Errorf("rule %s names unknown launcher %s", entry.ID, command.Launcher)
				}
			}
		}
	}
	return nil
}

func localPath(value string) bool {
	return fs.ValidPath(value) && !strings.ContainsAny(value, "\\:\x00")
}

func (entry *rule) validate() error {
	if len(entry.Sources) == 0 || slices.Contains(entry.Sources, "") {
		return errors.New("sources are required")
	}
	if err := entry.Match.validate(false); err != nil {
		return err
	}
	if len(entry.Match.claims()) == 0 {
		return errors.New("match must claim positive file evidence")
	}
	if entry.When != nil {
		if err := entry.When.validate(false); err != nil {
			return err
		}
	}
	for i := range entry.Version {
		source := &entry.Version[i]
		if err := source.selector.validate(); err != nil {
			return err
		}
		if source.When != nil {
			if err := source.When.validate(false); err != nil {
				return err
			}
		}
	}
	ids := make(map[string]bool)
	for i := range entry.Variants {
		variant := &entry.Variants[i]
		if variant.ID == "" || ids[variant.ID] {
			return fmt.Errorf("empty or repeated variant %q", variant.ID)
		}
		ids[variant.ID] = true
		if err := variant.Match.validate(len(entry.Version) > 0); err != nil {
			return err
		}
		if err := variant.Commands.validate(len(entry.Version) > 0); err != nil {
			return err
		}
	}
	for _, pair := range entry.VariantConflicts {
		if pair[0] == pair[1] || !ids[pair[0]] || !ids[pair[1]] {
			return fmt.Errorf("variant_conflicts names an invalid pair %q", pair)
		}
	}
	for i := range entry.Workspaces {
		workspace := &entry.Workspaces[i]
		if !localPath(workspace.Manifest) || workspace.Manifest == "." || path.Base(workspace.Manifest) != workspace.Manifest {
			return fmt.Errorf("invalid workspace member manifest %q", workspace.Manifest)
		}
		if err := workspace.Members.validate(); err != nil {
			return err
		}
		if workspace.Exclude != nil {
			if err := workspace.Exclude.validate(); err != nil {
				return err
			}
		}
	}
	return entry.Commands.validate(len(entry.Version) > 0)
}

func (set commands) validate(versionAvailable bool) error {
	for _, slot := range commandSlots {
		command := *set.at(slot)
		if command == nil {
			continue
		}
		switch command.Origin {
		case "":
			command.Origin = OriginConventional
		case OriginDeclared, OriginConventional:
		default:
			return fmt.Errorf("invalid command origin %q", command.Origin)
		}
		if command.TypeCheck && (slot != buildSlot || command.Origin != OriginConventional) {
			return errors.New("type_check requires a conventional build command")
		}
		if (command.DefaultHost != "" || command.DefaultPort != 0) && slot != appStartSlot {
			return errors.New("address defaults require an app_start command")
		}
		if command.DefaultPort < 0 || command.DefaultPort > 65535 {
			return fmt.Errorf("invalid default port %d", command.DefaultPort)
		}
		if len(command.Argv) == 0 || command.Argv[0] == "" || strings.Contains(command.Argv[0], "${") {
			return errors.New("argv requires a literal executable")
		}
		if command.When != nil {
			if err := command.When.validate(versionAvailable); err != nil {
				return err
			}
		}
		used := make(map[string]bool)
		for name, source := range command.Capture {
			if name == "" || strings.ContainsAny(name, "${}") {
				return fmt.Errorf("invalid capture name %q", name)
			}
			if err := source.validate(); err != nil {
				return err
			}
			command.Capture[name] = source
		}
		for _, arg := range command.Argv {
			if strings.ContainsRune(arg, 0) {
				return errors.New("NUL in argv")
			}
			if !strings.Contains(arg, "${") {
				continue
			}
			name, open := strings.CutPrefix(arg, "${")
			name, close := strings.CutSuffix(name, "}")
			if _, ok := command.Capture[name]; !open || !close || !ok {
				return fmt.Errorf("argument %q must be a whole capture reference", arg)
			}
			used[name] = true
		}
		if len(used) != len(command.Capture) {
			return errors.New("unused argv capture")
		}
		for i := range command.Append {
			suffix := &command.Append[i]
			if err := suffix.When.validate(versionAvailable); err != nil {
				return err
			}
			if len(suffix.Argv) == 0 {
				return errors.New("append requires at least one argument")
			}
			for _, arg := range suffix.Argv {
				if strings.ContainsRune(arg, 0) || strings.Contains(arg, "${") {
					return errors.New("appended arguments must be literal")
				}
			}
		}
	}
	return nil
}

func (c *condition) validate(versionAvailable bool) error {
	forms := 0
	for _, children := range [][]condition{c.Every, c.Some} {
		if children == nil {
			continue
		}
		forms++
		if len(children) == 0 {
			return errors.New("empty condition list")
		}
		for i := range children {
			if err := children[i].validate(versionAvailable); err != nil {
				return err
			}
		}
	}
	if c.Not != nil {
		forms++
		if err := c.Not.validate(versionAvailable); err != nil {
			return err
		}
	}
	if c.File != "" {
		forms++
	}
	if c.Version != "" {
		forms++
		if !versionAvailable {
			return errors.New("version condition requires a version selector on the rule")
		}
		check, err := parseMajorCheck(c.Version)
		if err != nil {
			return err
		}
		c.rangeCheck = &check
	}
	if forms != 1 {
		return errors.New("condition must have exactly one of every, some, not, version or file")
	}
	if c.File != "" {
		return c.selector.validate()
	}
	if c.Directory || c.Field != nil || c.Format != "" || c.hasStringTest() {
		return errors.New("selector attributes require a file")
	}
	return nil
}

func (s *selector) validate() error {
	if !localPath(s.File) || s.File == "." || strings.ContainsAny(path.Dir(s.File), "*?[{") {
		return fmt.Errorf("invalid selector path %q", s.File)
	}
	s.patterns = expandBasename(path.Base(s.File))
	if len(s.patterns) == 0 {
		return fmt.Errorf("invalid selector glob %q", s.File)
	}
	if s.Directory && (len(s.Field) != 0 || s.Format != "" || s.hasStringTest()) {
		return errors.New("directory evidence only supports path matching")
	}
	switch s.Format {
	case "", "json", "jsonc", "yaml", "toml", "text":
	default:
		return fmt.Errorf("unknown format %q", s.Format)
	}
	if s.Matches != "" {
		expression, err := regexp.Compile(s.Matches)
		if err != nil {
			return err
		}
		s.regex = expression
	}
	return nil
}

func (c condition) claims() []selector {
	if c.File != "" {
		return []selector{c.selector}
	}
	var claims []selector
	for _, group := range [][]condition{c.Every, c.Some} {
		for _, child := range group {
			claims = append(claims, child.claims()...)
		}
	}
	return claims
}

// Context belongs in When. Positive selectors in Match own their evidence,
// even when another condition would currently prevent the rule from firing.
func (s selector) overlaps(other selector) bool {
	if s.Directory != other.Directory || len(s.Field) != len(other.Field) || path.Dir(s.File) != path.Dir(other.File) {
		return false
	}
	for i, field := range s.Field {
		if field != other.Field[i] && field != "*" && other.Field[i] != "*" {
			return false
		}
	}
	if !slices.ContainsFunc(s.patterns, func(left string) bool {
		return slices.ContainsFunc(other.patterns, func(right string) bool {
			return basenamesOverlap(left, right)
		})
	}) {
		return false
	}
	if s.Equals != nil {
		return s.accepts(*s.Equals) && other.accepts(*s.Equals)
	}
	if other.Equals != nil {
		return s.accepts(*other.Equals) && other.accepts(*other.Equals)
	}
	return strings.HasPrefix(s.Prefix, other.Prefix) || strings.HasPrefix(other.Prefix, s.Prefix)
}

// A basename allows literal alternatives and one wildcard per alternative.
// The restricted syntax makes load-time claims decidable without the checkout.
func expandBasename(pattern string) []string {
	prefix, alternatives, open := strings.Cut(pattern, "{")
	expanded := []string{pattern}
	if open {
		names, suffix, closed := strings.Cut(alternatives, "}")
		if !closed {
			return nil
		}
		expanded = nil
		for _, name := range strings.Split(names, ",") {
			if name == "" {
				return nil
			}
			expanded = append(expanded, prefix+name+suffix)
		}
	}
	for _, candidate := range expanded {
		if candidate == "" || strings.ContainsAny(candidate, "{}?[]") || strings.Count(candidate, "*") > 1 {
			return nil
		}
	}
	return expanded
}

func basenamesOverlap(left, right string) bool {
	leftPrefix, leftSuffix, leftGlob := strings.Cut(left, "*")
	rightPrefix, rightSuffix, rightGlob := strings.Cut(right, "*")
	if !leftGlob {
		matched, _ := path.Match(right, left)
		return matched
	}
	if !rightGlob {
		matched, _ := path.Match(left, right)
		return matched
	}
	return (strings.HasPrefix(leftPrefix, rightPrefix) || strings.HasPrefix(rightPrefix, leftPrefix)) &&
		(strings.HasSuffix(leftSuffix, rightSuffix) || strings.HasSuffix(rightSuffix, leftSuffix))
}

type majorCheck struct {
	operator string
	major    int
}

func parseMajorCheck(value string) (majorCheck, error) {
	for _, operator := range []string{">=", "<=", "=", ">", "<"} {
		if number, ok := strings.CutPrefix(value, operator); ok {
			major, err := strconv.Atoi(number)
			if err == nil && major >= 0 && strconv.Itoa(major) == number {
				return majorCheck{operator, major}, nil
			}
			break
		}
	}
	return majorCheck{}, fmt.Errorf("invalid major version condition %q", value)
}

func (c majorCheck) matches(version string) bool {
	majorText, _, _ := strings.Cut(version, ".")
	major, err := strconv.Atoi(majorText)
	if err != nil || major < 0 {
		return false
	}
	switch c.operator {
	case ">=":
		return major >= c.major
	case "<=":
		return major <= c.major
	case ">":
		return major > c.major
	case "<":
		return major < c.major
	default:
		return major == c.major
	}
}
