package event

import (
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/schema"
)

// pairing is what the rules make of an event's payload or a run's result from one side.
type pairing struct {
	// action is the deciding rule's action.
	Action rules.Action
	// optional lets the candidate leave out the reference's trigger.
	Optional bool
	// identity is what pairs the traffic: the payload, or what normalise returns for it.
	Identity schema.Value
	// payload is the payload as the deciding rule types it, which a compare rule checks.
	Payload schema.Value
}

// content is the pairing as a run result that ingress compares. Results that a rule ignores or
// checks itself are not compared by ingress.
func (p pairing) content() engine.Content {
	switch p.Action.(type) {
	case rules.ActionIgnore, rules.ActionCompare:
		return engine.Content{Ignored: Some(ignoredResult)}
	case rules.ActionMatch, rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
	}
	return engine.Content{Status: Some(resultStatus), Message: Some(p.Identity)}
}
