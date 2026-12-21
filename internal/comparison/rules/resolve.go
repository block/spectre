package rules

import . "github.com/alecthomas/types/optional"

// Resolved is the rule that decides traffic, and its payload once map rules mapped it. Traffic that
// no rule decides has no rule, and behaves as a match rule.
type Resolved[S, P any] struct {
	Rule    Option[Rule[S]]
	Payload P
	// Identity is the payload after the deciding match rule's normaliser, if it has one.
	Identity P
}

// Action is the deciding rule's action, or matching for traffic that no rule decides.
func (r Resolved[S, P]) Action() Action {
	if rule, ok := r.Rule.Get(); ok {
		return rule.Action
	}
	return ActionMatch{}
}

// Optional reports whether the deciding rule lets the candidate leave the traffic out.
func (r Resolved[S, P]) Optional() bool {
	rule, ok := r.Rule.Get()
	return ok && rule.Optional
}
