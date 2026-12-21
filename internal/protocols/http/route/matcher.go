package route

import (
	"net/http"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/http/script"
)

// Matcher holds the HTTP rules that scripts declare. It is built once from the loaded
// scripts, so matching is safe for concurrent use.
type Matcher struct {
	requests []egressRule
	rules    []declaredRule
}

// Selected is an egress rule that selects a request, and the request's path wildcards for its pattern.
type Selected struct {
	Rule      script.EgressRule
	Wildcards map[string]string
}

// egressRule is an egress rule with its compiled pattern.
type egressRule struct {
	rule    script.EgressRule
	pattern *Pattern
}

// declaredRule is an ingress rule, with its pattern if it selects requests by one.
type declaredRule struct {
	rule    script.Rule
	pattern Option[*Pattern]
}

// NewMatcher declares the egress and ingress rules. Egress rule patterns name a host; ingress rule
// patterns do not. An invalid pattern is an error.
func NewMatcher(egress []script.EgressRule, ingress []script.Rule) (*Matcher, error) {
	m := &Matcher{}
	for _, rule := range egress {
		pattern, err := NewPattern(rule.Selector.Pattern)
		if err != nil {
			return nil, errors.Wrapf(err, "declare egress rule %s", rule.Selector)
		}
		m.requests = append(m.requests, egressRule{rule: rule, pattern: pattern})
	}
	for _, rule := range ingress {
		declared := declaredRule{rule: rule}
		if selector, ok := rule.Selector.Request.(script.RequestPattern); ok {
			pattern, err := NewPattern(selector.Pattern)
			if err != nil {
				return nil, errors.Wrapf(err, "declare ingress rule %s", rule.Selector)
			}
			declared.pattern = Some(pattern)
		}
		m.rules = append(m.rules, declared)
	}
	return m, nil
}

// Requests returns, in declaration order, the egress rules that select a dependency request, with
// the path wildcards of each. requestPath must be escaped.
func (m *Matcher) Requests(requestMethod, requestHost, requestPath string) []Selected {
	var selected []Selected
	for _, declared := range m.requests {
		if wildcards, matched := declared.pattern.Capture(requestMethod, requestHost, requestPath); matched {
			selected = append(selected, Selected{Rule: declared.rule, Wildcards: wildcards})
		}
	}
	return selected
}

// Responses returns, in order, the rules that may select an inbound request's
// responses, or why every response is ignored. requestPath must be escaped.
func (m *Matcher) Responses(requestMethod, requestPath string, header http.Header) (selected []script.Rule, ignored Option[string]) {
	for _, declared := range m.rules {
		pattern, patterned := declared.pattern.Get()
		// Ingress rules never name a host.
		if patterned && !pattern.Match(requestMethod, "", requestPath) || !declared.rule.Selector.SelectsRequestHeaders(header) {
			continue
		}
		selected = append(selected, declared.rule)
		if !patterned || !declared.rule.Selector.SelectsEveryResponse() {
			continue
		}
		// A map rule passes its result on, so only another rule that selects every response ends the search.
		switch declared.rule.Action.(type) {
		case rules.ActionMap:
			continue
		case rules.ActionIgnore:
			if len(selected) == 1 {
				return nil, Some("rule " + declared.rule.Selector.String() + " ignores the request")
			}
		case rules.ActionMatch, rules.ActionCompare, rules.ActionCombine, rules.ActionSplit:
		}
		return selected, None[string]()
	}
	return selected, None[string]()
}
