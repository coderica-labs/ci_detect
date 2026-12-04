package cidetect

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

type commandSlot string

const (
	installSlot  commandSlot = "install"
	buildSlot    commandSlot = "build"
	testSlot     commandSlot = "test"
	lintSlot     commandSlot = "lint"
	fastTestSlot commandSlot = "fast_test"
	appStartSlot commandSlot = "app_start"
)

var commandSlots = []commandSlot{installSlot, buildSlot, testSlot, lintSlot, fastTestSlot, appStartSlot}

func (p *Project) candidates(slot commandSlot) *[]Candidate {
	switch slot {
	case installSlot:
		return &p.Install
	case buildSlot:
		return &p.Build
	case testSlot:
		return &p.Test
	case lintSlot:
		return &p.Lint
	case fastTestSlot:
		return &p.FastTest
	default:
		return &p.AppStart
	}
}

func (set *commands) at(slot commandSlot) **invocation {
	switch slot {
	case installSlot:
		return &set.Install
	case buildSlot:
		return &set.Build
	case testSlot:
		return &set.Test
	case lintSlot:
		return &set.Lint
	case fastTestSlot:
		return &set.FastTest
	default:
		return &set.AppStart
	}
}

type ordering struct {
	Slots  []commandSlot `yaml:"slots"`
	Prefer []string      `yaml:"prefer"`
	When   *condition    `yaml:"when"`
}

type precedence map[string][]string

func validateOrder(orders []ordering, rules map[string]*rule) error {
	for _, order := range orders {
		if len(order.Slots) == 0 || len(order.Prefer) < 2 {
			return fmt.Errorf("order requires command slots and at least two rules")
		}
		for _, slot := range order.Slots {
			if !slices.Contains(commandSlots, slot) {
				return fmt.Errorf("order names unknown command slot %q", slot)
			}
		}
		for _, id := range order.Prefer {
			if rules[id] == nil {
				return fmt.Errorf("order names unknown rule %q", id)
			}
		}
		if order.When != nil {
			if err := order.When.validate(false); err != nil {
				return fmt.Errorf("order for %v: %w", order.Prefer, err)
			}
		}
	}
	for _, slot := range commandSlots {
		graph := commandOrder(orders, slot, func(*condition) bool { return true })
		for id := range graph {
			if graph.before(id, id) {
				return fmt.Errorf("%s order cycle through %s", slot, id)
			}
		}
	}
	return nil
}

func commandOrder(orders []ordering, slot commandSlot, active func(*condition) bool) precedence {
	graph := make(precedence)
	for _, order := range orders {
		if !slices.Contains(order.Slots, slot) || !active(order.When) {
			continue
		}
		for i, id := range order.Prefer[:len(order.Prefer)-1] {
			graph[id] = append(graph[id], order.Prefer[i+1])
		}
	}
	return graph
}

func (p precedence) before(first, second string) bool {
	if len(p[first]) == 0 {
		return false
	}
	seen := make(map[string]bool)
	var visit func(string) bool
	visit = func(id string) bool {
		if seen[id] {
			return false
		}
		seen[id] = true
		for _, next := range p[id] {
			if next == second || visit(next) {
				return true
			}
		}
		return false
	}
	return visit(first)
}

func (s scan) order(c *Catalogue, dir *directory, slot commandSlot) precedence {
	return commandOrder(c.order, slot, func(when *condition) bool {
		if when == nil {
			return true
		}
		_, yes, valid := s.match(dir, *when, "")
		return yes && valid
	})
}

type ecosystem struct {
	Extensions []string `yaml:"extensions"`
	Prefer     []string `yaml:"prefer"`
	Auxiliary  bool     `yaml:"auxiliary"`
	position   map[string]int
}

func (c *Catalogue) indexEcosystems() error {
	c.extensions = make(map[string][]string)
	for _, rule := range c.rules {
		if _, ok := c.ecosystems[rule.Ecosystem]; rule.Ecosystem != "" && !ok {
			return fmt.Errorf("rule %s names unknown ecosystem %q", rule.ID, rule.Ecosystem)
		}
	}
	for name, group := range c.ecosystems {
		if name == "" {
			return fmt.Errorf("an ecosystem needs a name")
		}
		group.position = make(map[string]int, len(group.Prefer))
		for i, id := range group.Prefer {
			if c.index[id] == nil || c.index[id].Ecosystem != name || group.position[id] != 0 {
				return fmt.Errorf("ecosystem %s orders an unknown, foreign or repeated rule %q", name, id)
			}
			group.position[id] = i + 1
		}
		for _, ext := range group.Extensions {
			if !strings.HasPrefix(ext, ".") || len(ext) < 2 || path.Ext("x"+ext) != ext || strings.ToLower(ext) != ext ||
				slices.Contains(c.extensions[ext], name) {
				return fmt.Errorf("ecosystem %s has an invalid or repeated extension %q", name, ext)
			}
			c.extensions[ext] = append(c.extensions[ext], name)
		}
		c.ecosystems[name] = group
	}
	return nil
}

func (c *Catalogue) ecosystemBefore(first, second string) bool {
	a, b := c.index[first], c.index[second]
	if a.Ecosystem == "" || a.Ecosystem != b.Ecosystem {
		return false
	}
	position := c.ecosystems[a.Ecosystem].position
	return position[first] > 0 && position[second] > position[first]
}

func (c *Catalogue) auxiliary(id string) bool {
	return c.ecosystems[c.index[id].Ecosystem].Auxiliary
}

func (t *tree) countSources(extensions map[string][]string) map[string]map[string]int {
	counts := make(map[string]map[string]int)
	if len(extensions) == 0 {
		return counts
	}
	// The existing walk has indexed only regular files and in-root links.
	// Accumulate from child to parent once, stopping at each Git root.
	for i := len(t.order) - 1; i >= 0; i-- {
		dir := t.directories[t.order[i]]
		for _, file := range dir.files {
			for _, ecosystem := range extensions[strings.ToLower(path.Ext(file))] {
				if counts[dir.path] == nil {
					counts[dir.path] = make(map[string]int)
				}
				counts[dir.path][ecosystem]++
			}
		}
		parent := t.directories[path.Dir(dir.path)]
		if parent != nil && parent != dir && parent.git == dir.git && len(counts[dir.path]) != 0 {
			if counts[parent.path] == nil {
				counts[parent.path] = make(map[string]int)
			}
			for ecosystem, total := range counts[dir.path] {
				counts[parent.path][ecosystem] += total
			}
		}
	}
	return counts
}

func (s scan) orderCandidates(c *Catalogue, dir *directory, slot commandSlot, phase []Candidate) {
	if len(phase) < 2 {
		if len(phase) == 1 {
			phase[0].Rank = 1
		}
		return
	}
	explicit := s.order(c, dir, slot)
	ranked := make([]Candidate, 0, len(phase))
	rank := 0
	for _, tier := range []struct {
		origin    CandidateOrigin
		auxiliary bool
	}{
		{OriginDeclared, false},
		{OriginConventional, false},
		{OriginDeclared, true},
		{OriginConventional, true},
	} {
		var pending []int
		for i, candidate := range phase {
			if candidate.Origin == tier.origin && candidate.Auxiliary == tier.auxiliary {
				pending = append(pending, i)
			}
		}
		graph := c.candidateOrder(phase, pending, explicit)
		for len(pending) > 0 {
			var ready []int
			for _, i := range pending {
				if !slices.ContainsFunc(pending, func(j int) bool {
					return graph.before(phase[j].Rule, phase[i].Rule)
				}) {
					ready = append(ready, i)
				}
			}
			var best []int
			for _, i := range ready {
				if len(best) != 0 && s.sourcePreference(dir, phase[best[0]], phase[i]) {
					continue
				}
				if len(best) != 0 && s.sourcePreference(dir, phase[i], phase[best[0]]) {
					best = best[:0]
				}
				best = append(best, i)
			}
			rank++
			for _, i := range best {
				candidate := phase[i]
				candidate.Rank = rank
				ranked = append(ranked, candidate)
			}
			pending = slices.DeleteFunc(pending, func(i int) bool { return slices.Contains(best, i) })
		}
	}
	copy(phase, ranked)
}

// An explicit relation wins when it reverses a group choice or when several
// explicit edges and weaker group edges would otherwise form a cycle.
func (c *Catalogue) candidateOrder(phase []Candidate, candidates []int, explicit precedence) precedence {
	graph := make(precedence)
	var groupEdges [][2]string
	for _, i := range candidates {
		first := phase[i].Rule
		for _, j := range candidates {
			second := phase[j].Rule
			if explicit.before(first, second) {
				graph[first] = append(graph[first], second)
			} else if c.ecosystemBefore(first, second) && !explicit.before(second, first) {
				graph[first] = append(graph[first], second)
				groupEdges = append(groupEdges, [2]string{first, second})
			}
		}
	}
	var cyclic [][2]string
	for _, edge := range groupEdges {
		if graph.before(edge[1], edge[0]) {
			cyclic = append(cyclic, edge)
		}
	}
	for _, edge := range cyclic {
		graph[edge[0]] = slices.DeleteFunc(graph[edge[0]], func(next string) bool { return next == edge[1] })
	}
	return graph
}

func (s scan) sourcePreference(dir *directory, first, second Candidate) bool {
	return s.sources[dir.path][first.Ecosystem] > s.sources[dir.path][second.Ecosystem]
}
