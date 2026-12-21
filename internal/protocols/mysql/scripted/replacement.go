package scripted

import (
	"fmt"
	"strings"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// replacement is a replacement rule with its patterns read.
type replacement struct {
	// statement is the pattern of the rule's own statements: the candidate's of a combination, the reference's of a split.
	statement pattern
	// related are the patterns of the combination's sources, or of the split's targets.
	related []pattern
	// leftOut says for each target of a split whether its own rule lets the candidate leave it out.
	leftOut []bool
	// combines reports whether the rule answers the candidate's statement from the reference's statements.
	combines bool
}

// newCombination reads the patterns of a rule whose candidate statement replaces the reference's sources.
// The candidate's replies are built, so its pattern must name its columns.
func newCombination(parser *normaliser.Parser, own string, sources []string) (replacement, error) {
	statement, err := newBuiltPattern(parser, own)
	if err != nil {
		return replacement{}, err
	}
	others, err := readPatterns(parser, sources)
	if err != nil {
		return replacement{}, err
	}
	return replacement{statement: statement, related: others, combines: true}, nil
}

// newSplit reads the patterns of a rule whose reference statement is replaced by the candidate's targets.
func newSplit(parser *normaliser.Parser, own string, targets []string) (replacement, error) {
	source, err := newPattern(parser, own)
	if err != nil {
		return replacement{}, err
	}
	others := make([]pattern, 0, len(targets))
	for _, text := range targets {
		built, err := newBuiltPattern(parser, text)
		if err != nil {
			return replacement{}, err
		}
		others = append(others, built)
	}
	return replacement{statement: source, related: others}, nil
}

// newBuiltPattern reads a pattern whose replies are built, so it must name its columns.
func newBuiltPattern(parser *normaliser.Parser, text string) (pattern, error) {
	read, err := newPattern(parser, text)
	if err != nil {
		return pattern{}, err
	}
	return read, read.checkBuilt()
}

func readPatterns(parser *normaliser.Parser, texts []string) ([]pattern, error) {
	patterns := make([]pattern, 0, len(texts))
	for _, text := range texts {
		read, err := newPattern(parser, text)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, read)
	}
	return patterns, nil
}

// String names the replacement the way a script declares it.
func (r replacement) String() string {
	quote := func(patterns []pattern) string {
		quoted := make([]string, 0, len(patterns))
		for _, other := range patterns {
			quoted = append(quoted, fmt.Sprintf("%q", other))
		}
		return strings.Join(quoted, ", ")
	}
	method := "replacedBy"
	if r.combines {
		method = "replaces"
	}
	return fmt.Sprintf("egress.mysql(%q).%s(%s).using()", r.statement, method, quote(r.related))
}

// own is the pattern of the rule's own statements.
func (r replacement) own() pattern {
	return r.statement
}

// others are the patterns of the combination's sources, or of the split's targets.
func (r replacement) others() []pattern {
	return r.related
}

// leavingOut is the replacement with each target's optionality, as its own rule says.
func (r replacement) leavingOut(optional []bool) replacement {
	r.leftOut = optional
	return r
}

// optionalAt says whether the candidate may leave out the split's target at index.
func (r replacement) optionalAt(index int) bool {
	return r.leftOut[index]
}
