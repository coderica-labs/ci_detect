package cidetect

import (
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
)

type certainty int

const (
	impossible certainty = iota
	possible
	proven
)

type predicate struct {
	*condition
	absent       bool
	versionOwner string
}

func require(condition *condition) predicate { return predicate{condition: condition} }
func forbid(condition *condition) predicate  { return predicate{condition: condition, absent: true} }

// satisfiable searches one conjunction at a time. It uses exact file and
// scalar facts and leaves unknown regex or glob intersections possible.
func satisfiable(terms ...predicate) certainty {
	var search func([]predicate, []predicate) certainty
	search = func(todo, facts []predicate) certainty {
		if len(todo) == 0 {
			return evaluateFacts(facts)
		}
		term, rest := todo[0], todo[1:]
		switch {
		case term.condition == nil:
			if term.absent {
				return impossible
			}
			return search(rest, facts)
		case term.Not != nil:
			term.condition, term.absent = term.Not, !term.absent
			return search(prepend(term, rest), facts)
		case term.File != "" || term.rangeCheck != nil:
			if !term.absent && term.Equals != nil && !term.accepts(*term.Equals) {
				return impossible
			}
			for _, prior := range facts {
				if incompatible(term, prior) {
					return impossible
				}
			}
			return search(rest, append(facts, term))
		default:
			children := term.Every
			conjunction := !term.absent
			if children == nil {
				children = term.Some
				conjunction = term.absent
			}
			if conjunction {
				pending := make([]predicate, 0, len(children)+len(rest))
				for i := range children {
					pending = append(pending, predicate{&children[i], term.absent, term.versionOwner})
				}
				return search(append(pending, rest...), facts)
			}
			result := impossible
			for i := range children {
				result = max(result, search(prepend(predicate{&children[i], term.absent, term.versionOwner}, rest), facts))
				if result == proven {
					break
				}
			}
			return result
		}
	}
	return search(terms, nil)
}

func prepend(term predicate, rest []predicate) []predicate {
	return append([]predicate{term}, rest...)
}

func evaluateFacts(facts []predicate) certainty {
	result := proven
	versions := make(map[string][]predicate)
	for _, fact := range facts {
		if fact.rangeCheck != nil {
			versions[fact.versionOwner] = append(versions[fact.versionOwner], fact)
		} else if fact.Matches != "" || strings.ContainsAny(fact.File, "*{") || slices.Contains(fact.Field, "*") {
			result = possible
		}
	}
	for _, terms := range versions {
		if !versionPossible(terms) {
			return impossible
		}
	}
	return result
}

func versionPossible(versions []predicate) bool {
	if !slices.ContainsFunc(versions, func(p predicate) bool { return !p.absent }) {
		return true
	}
	// Numeric comparisons change truth only at or just after a boundary.
	majors := []int{0}
	for _, term := range versions {
		major := term.rangeCheck.major
		majors = append(majors, major)
		if major < math.MaxInt {
			majors = append(majors, major+1)
		}
	}
	for _, major := range majors {
		value := strconv.Itoa(major)
		if !slices.ContainsFunc(versions, func(term predicate) bool {
			return term.rangeCheck.matches(value) == term.absent
		}) {
			return true
		}
	}
	return false
}

func incompatible(first, second predicate) bool {
	if first.File == "" || second.File == "" {
		return false
	}
	a, b := first.selector, second.selector
	if first.absent {
		return !second.absent && impliesSelector(b, a)
	}
	if second.absent {
		return impliesSelector(a, b)
	}
	if !sameExactFile(a, b) || slices.Contains(a.Field, "*") || slices.Contains(b.Field, "*") {
		return false
	}
	switch {
	case slices.Equal(a.Field, b.Field):
		return !a.overlaps(b)
	case a.hasStringTest() && fieldPrefix(a.Field, b.Field):
		return true
	case b.hasStringTest() && fieldPrefix(b.Field, a.Field):
		return true
	default:
		return false
	}
}

func sameExactFile(a, b selector) bool {
	return a.File == b.File && !strings.ContainsAny(a.File, "*{") &&
		selectorFormat(a.File, a.Format) == selectorFormat(b.File, b.Format)
}

func fieldPrefix(prefix, field []string) bool {
	return len(prefix) <= len(field) && slices.Equal(prefix, field[:len(prefix)])
}

func (s selector) hasStringTest() bool {
	return s.Equals != nil || s.Prefix != "" || s.Matches != ""
}

func impliesSelector(a, b selector) bool {
	if a.Directory != b.Directory || path.Dir(a.File) != path.Dir(b.File) {
		return false
	}
	if a.File != b.File {
		if strings.ContainsAny(a.File, "*{") || !slices.ContainsFunc(b.patterns, func(pattern string) bool {
			ok, _ := path.Match(pattern, path.Base(a.File))
			return ok
		}) {
			return false
		}
	}
	if len(b.Field) == 0 && !b.hasStringTest() && b.Format == "" {
		return true
	}
	if selectorFormat(a.File, a.Format) != selectorFormat(b.File, b.Format) || len(b.Field) > len(a.Field) {
		return false
	}
	for i, field := range b.Field {
		if field != "*" && field != a.Field[i] {
			return false
		}
	}
	if !b.hasStringTest() {
		return true
	}
	if len(a.Field) != len(b.Field) {
		return false
	}
	if a.Equals != nil {
		return b.accepts(*a.Equals)
	}
	return b.Equals == nil && strings.HasPrefix(a.Prefix, b.Prefix) && (b.Matches == "" || a.Matches == b.Matches)
}

func (s selector) accepts(value string) bool {
	return (s.Equals == nil || *s.Equals == value) &&
		strings.HasPrefix(value, s.Prefix) && (s.regex == nil || s.regex.MatchString(value))
}
