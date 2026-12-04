package cidetect

import (
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
)

// Finding describes a catalogue error or a rule worth reviewing.
type Finding struct {
	Level      string   `json:"level"`
	Kind       string   `json:"kind"`
	Certainty  string   `json:"certainty"`
	Rules      []string `json:"rules,omitempty"`
	Evidence   []string `json:"evidence,omitempty"`
	Slot       string   `json:"slot,omitempty"`
	Sample     string   `json:"sample,omitempty"`
	Directory  string   `json:"directory,omitempty"`
	Message    string   `json:"message"`
	Resolution string   `json:"resolution"`
}

// Lint checks a trusted rule file and optionally evaluates it over local sample
// trees. Invalid declarations and sample evidence issues appear as
// findings. A catalogue or sample scan that cannot proceed returns an error.
func Lint(reader io.Reader, samples []string, limits Limits) ([]Finding, error) {
	catalogue, err := parseCatalogue(reader)
	if err != nil {
		return []Finding{{Level: "error", Kind: "invalid", Certainty: "proven",
			Message: err.Error(), Resolution: "Correct the declaration named in the error."}}, err
	}
	findings := catalogue.lintRules()
	for _, sample := range samples {
		report, err := catalogue.detect(sample, limits, func(project Project) {
			findings = append(findings, catalogue.lintProject(project, sample)...)
		})
		if err != nil {
			return findings, fmt.Errorf("lint sample %s: %w", sample, err)
		}
		for _, issue := range report.Issues {
			findings = append(findings, Finding{
				Level: "error", Kind: "sample-evidence", Certainty: "proven",
				Sample: sample, Evidence: []string{issue.File}, Message: issue.Message,
				Resolution: "Correct the sample file or use the read limits required by the sample.",
			})
		}
	}
	return findings, nil
}

func (c *Catalogue) related(a, b rule) bool {
	return a.Exclusive != "" && a.Exclusive == b.Exclusive ||
		slices.Contains(c.superseded[a.ID], b.ID) || slices.Contains(c.superseded[b.ID], a.ID) ||
		c.ecosystemBefore(a.ID, b.ID) || c.ecosystemBefore(b.ID, a.ID)
}

func (c *Catalogue) claimFindings() []Finding {
	var findings []Finding
	for i, a := range c.rules {
		for _, b := range c.rules[:i] {
			if c.related(a, b) {
				continue
			}
			for _, left := range a.Match.claims() {
				for _, right := range b.Match.claims() {
					if !left.overlaps(right) {
						continue
					}
					confidence := "proven"
					if left.Matches != "" || right.Matches != "" || selectorName(left) != selectorName(right) {
						confidence = "possible"
					}
					findings = append(findings, Finding{Level: "error", Kind: "overlap", Certainty: confidence,
						Rules: []string{b.ID, a.ID}, Evidence: []string{selectorName(left), selectorName(right)},
						Message:    fmt.Sprintf("rules %s and %s both claim %s %v", b.ID, a.ID, left.File, left.Field),
						Resolution: "Declare an ecosystem order, supersession or a shared exclusive group, or use distinct evidence."})
				}
			}
		}
	}
	return findings
}

func selectorName(s selector) string {
	return strings.TrimSpace(s.File + " " + strings.Join(s.Field, "."))
}

func ruleEvidence(rules ...rule) []string {
	var result []string
	for _, entry := range rules {
		for _, claim := range entry.Match.claims() {
			name := selectorName(claim)
			if !slices.Contains(result, name) {
				result = append(result, name)
			}
		}
	}
	return result
}

func activation(entry rule) []predicate {
	return []predicate{require(&entry.Match), require(entry.When)}
}

func (c *Catalogue) lintRules() []Finding {
	findings := c.claimFindings()
	for i, entry := range c.rules {
		active := activation(entry)
		if satisfiable(active...) == impossible {
			findings = append(findings, Finding{Level: "warning", Kind: "dead", Certainty: "proven",
				Rules: []string{entry.ID}, Evidence: ruleEvidence(entry),
				Message: "The match and when conditions cannot both hold.", Resolution: "Correct the contradictory condition or remove the rule."})
			if !c.orderUses(entry.ID) && !c.supersessionUses(entry.ID) {
				findings = append(findings, removal("redundant", []string{entry.ID}, ruleEvidence(entry),
					"The rule never appears in a report and no declaration needs its ID."))
			}
		} else {
			for _, other := range c.rules {
				if !slices.Contains(c.superseded[other.ID], entry.ID) {
					continue
				}
				if satisfiable(append(active, forbid(&other.Match))...) == impossible &&
					satisfiable(append(active, forbid(other.When))...) == impossible {
					findings = append(findings, removal("shadowed", []string{entry.ID, other.ID}, ruleEvidence(entry, other),
						"The superseding rule always suppresses this rule."))
					break
				}
			}
		}
		findings = append(findings, lintVariants(entry, active)...)
		findings = append(findings, lintCommandConditions(entry, active)...)
		for _, other := range c.rules[:i] {
			if entry.Ecosystem != "" && entry.Ecosystem == other.Ecosystem && !c.related(entry, other) {
				findings = append(findings, c.lintCommands(other, entry)...)
			}
		}
	}
	return append(findings, c.lintOrder()...)
}

func lintCommandConditions(entry rule, active []predicate) []Finding {
	var findings []Finding
	for _, slot := range commandSlots {
		if command := *entry.Commands.at(slot); command != nil {
			findings = append(findings, lintInvocation(entry.ID, slot, command, active, ruleEvidence(entry))...)
		}
		for _, variant := range entry.Variants {
			command := *variant.Commands.at(slot)
			if command == nil || satisfiable(append(active, require(&variant.Match))...) == impossible {
				continue
			}
			context := append(slices.Clone(active), require(&variant.Match))
			findings = append(findings, lintInvocation(entry.ID+"/"+variant.ID, slot, command, context, ruleEvidence(entry))...)
		}
	}
	return findings
}

func lintInvocation(id string, slot commandSlot, command *invocation, active []predicate, evidence []string) []Finding {
	active = append(slices.Clone(active), require(command.When))
	if satisfiable(active...) == impossible {
		finding := removal("dead", []string{id}, evidence, "The invocation's when condition cannot hold within its rule.")
		finding.Slot = string(slot)
		return []Finding{finding}
	}
	var findings []Finding
	for _, tail := range command.Append {
		if satisfiable(append(active, require(&tail.When))...) == impossible {
			finding := removal("dead", []string{id}, evidence, fmt.Sprintf("The condition for appending %q cannot hold.", tail.Argv))
			finding.Slot = string(slot)
			findings = append(findings, finding)
		}
	}
	return findings
}

func removal(kind string, rules, evidence []string, message string) Finding {
	return Finding{Level: "warning", Kind: kind, Certainty: "proven", Rules: rules, Evidence: evidence,
		Message: message, Resolution: "Remove the unreachable declaration or correct its condition."}
}

func lintVariants(entry rule, active []predicate) []Finding {
	var findings []Finding
	for i, variant := range entry.Variants {
		label := entry.ID + "/" + variant.ID
		context := append(slices.Clone(active), require(&variant.Match))
		if satisfiable(context...) == impossible {
			findings = append(findings, removal("dead", []string{label}, ruleEvidence(entry),
				"The variant cannot match within its rule."), removal("redundant", []string{label}, ruleEvidence(entry),
				"Removing the unreachable variant preserves every report."))
			continue
		}
		for _, other := range entry.Variants[:i] {
			if entry.declaresVariantConflict(variant.ID, other.ID) {
				continue
			}
			if match := satisfiable(append(context, require(&other.Match))...); match != impossible {
				findings = append(findings, Finding{Level: "warning", Kind: "variant-overlap", Certainty: confidence(match),
					Rules: []string{entry.ID + "/" + other.ID, label}, Evidence: ruleEvidence(entry),
					Message: "Both variants can match one project.", Resolution: "Give the variants disjoint conditions, or retain the runtime conflict for competing evidence."})
			}
		}
		for j, other := range entry.Variants {
			if i != j && !entry.declaresVariantConflict(variant.ID, other.ID) &&
				satisfiable(append(context, forbid(&other.Match))...) == impossible {
				findings = append(findings, Finding{Level: "warning", Kind: "shadowed", Certainty: "proven",
					Rules: []string{label, entry.ID + "/" + other.ID}, Evidence: ruleEvidence(entry),
					Message:    "The variant always matches alongside the other variant and cannot supply a command.",
					Resolution: "Make the variant conditions disjoint."})
				break
			}
		}
	}
	return findings
}

func (entry rule) declaresVariantConflict(a, b string) bool {
	return slices.Contains(entry.VariantConflicts, [2]string{a, b}) ||
		slices.Contains(entry.VariantConflicts, [2]string{b, a})
}

func confidence(result certainty) string {
	if result == proven {
		return "proven"
	}
	return "possible"
}

type commandCase struct {
	invocation *invocation
	context    []predicate
}

func commandCases(entry rule, slot commandSlot) []commandCase {
	var cases []commandCase
	for selected := -1; selected < len(entry.Variants); selected++ {
		command := *entry.Commands.at(slot)
		context := activation(entry)
		for i, variant := range entry.Variants {
			if selected == i {
				context = append(context, require(&variant.Match))
				if override := *variant.Commands.at(slot); override != nil {
					command = override
				}
			} else {
				context = append(context, forbid(&variant.Match))
			}
		}
		if command != nil {
			context = append(context, require(command.When))
			for i := range context {
				context[i].versionOwner = entry.ID
			}
			cases = append(cases, commandCase{command, context})
		}
	}
	return cases
}

func (c *Catalogue) lintCommands(a, b rule) []Finding {
	var findings []Finding
	for _, slot := range commandSlots {
		match := impossible
		for _, left := range commandCases(a, slot) {
			for _, right := range commandCases(b, slot) {
				if left.invocation.Origin != right.invocation.Origin ||
					left.invocation.TypeCheck != right.invocation.TypeCheck || reflect.DeepEqual(left.invocation, right.invocation) {
					continue
				}
				terms := append(slices.Clone(left.context), right.context...)
				coexist := satisfiable(terms...)
				if coexist == impossible {
					continue
				}
				graph := commandOrder(c.order, slot, func(when *condition) bool {
					return when == nil || satisfiable(append(terms, forbid(when))...) == impossible
				})
				if !graph.before(a.ID, b.ID) && !graph.before(b.ID, a.ID) {
					match = max(match, coexist)
				}
			}
		}
		if match != impossible {
			findings = append(findings, Finding{Level: "warning", Kind: "contradiction", Certainty: confidence(match),
				Rules: []string{a.ID, b.ID}, Evidence: ruleEvidence(a, b), Slot: string(slot),
				Message:    "Both rules can propose different commands in this slot.",
				Resolution: "Declare an order, an exclusive group or supersedes, or make the command conditions disjoint."})
		}
	}
	return findings
}

func (c *Catalogue) orderUses(id string) bool {
	return c.ecosystems[c.index[id].Ecosystem].position[id] != 0 ||
		slices.ContainsFunc(c.order, func(order ordering) bool { return slices.Contains(order.Prefer, id) })
}

func (c *Catalogue) supersessionUses(id string) bool {
	for owner, targets := range c.superseded {
		if owner == id && len(targets) != 0 || slices.Contains(targets, id) {
			return true
		}
	}
	return false
}

func (c *Catalogue) lintOrder() []Finding {
	var findings []Finding
	for index, order := range c.order {
		other := slices.Delete(slices.Clone(c.order), index, index+1)
		useful := false
		for _, slot := range order.Slots {
			without := commandOrder(other, slot, func(when *condition) bool {
				return when == nil || satisfiable(require(order.When), forbid(when)) == impossible
			})
			with := commandOrder(c.order, slot, func(when *condition) bool {
				return satisfiable(require(order.When), require(when)) != impossible
			})
			for _, first := range c.rules {
				for _, second := range c.rules {
					if first.ID == second.ID || c.auxiliary(first.ID) != c.auxiliary(second.ID) ||
						c.ecosystemBefore(first.ID, second.ID) ||
						!with.before(first.ID, second.ID) || without.before(first.ID, second.ID) {
						continue
					}
					for _, left := range commandCases(first, slot) {
						for _, right := range commandCases(second, slot) {
							if left.invocation.Origin == right.invocation.Origin &&
								left.invocation.TypeCheck == right.invocation.TypeCheck &&
								satisfiable(append(append(slices.Clone(left.context), right.context...), require(order.When))...) != impossible {
								useful = true
							}
						}
					}
				}
			}
		}
		if !useful {
			findings = append(findings, Finding{Level: "warning", Kind: "redundant", Certainty: "proven",
				Rules: order.Prefer, Message: "This order cannot change the precedence of any candidate pair.",
				Resolution: "Remove the order entry."})
		}
	}
	return findings
}

func (c *Catalogue) lintProject(project Project, sample string) []Finding {
	var findings []Finding
	for _, slot := range commandSlots {
		phase := *project.candidates(slot)
		if len(phase) < 2 {
			continue
		}
		for i, a := range phase {
			for _, b := range phase[:i] {
				if a.Rule == b.Rule || a.Rank != b.Rank {
					continue
				}
				aRule, bRule := c.index[a.Rule], c.index[b.Rule]
				if aRule.Ecosystem == "" || aRule.Ecosystem != bRule.Ecosystem || c.related(*aRule, *bRule) {
					continue
				}
				var evidence []string
				for _, item := range uniqueEvidence(append(slices.Clone(a.Evidence), b.Evidence...)) {
					evidence = append(evidence, strings.TrimSpace(item.File+" "+strings.Join(item.Field, ".")))
				}
				findings = append(findings, Finding{Level: "error", Kind: "unordered-sample", Certainty: "proven",
					Rules: []string{b.Rule, a.Rule}, Evidence: evidence, Slot: string(slot), Sample: sample, Directory: project.Dir,
					Message:    fmt.Sprintf("Both %q and %q are proposed without a declared relation.", b.Argv, a.Argv),
					Resolution: "Declare an order, an exclusive group or supersedes, or change the rule evidence."})
			}
		}
	}
	return findings
}
