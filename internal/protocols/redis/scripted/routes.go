package scripted

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Routes resolves commands by the rules that scripts declared.
type Routes struct {
	scripts *comparison.Scripts
	handle  Handle
	rules   []compiled
	// scripted reports whether resolving a command may call a rule's function.
	scripted bool
}

// compiled is a rule with its pattern read.
type compiled struct {
	rule    Rule
	pattern pattern
}

func newCompiled(rule Rule) (compiled, error) {
	read, err := compile(rule.Pattern)
	return compiled{rule: rule, pattern: read}, err
}

// matches reports whether the rule selects a command.
func (c compiled) matches(read command.Command) bool {
	return c.pattern.matches(read)
}

// mapping is the rule's map action, if it is a map rule.
func (c compiled) mapping() (ActionMap, bool) {
	mapping, maps := c.rule.Action.(ActionMap)
	return mapping, maps
}

// Resolved is what the rules make of a command.
type Resolved struct {
	// Route is the pattern of the rule that decides, else the command's name, so keys never reach logs.
	Route model.Route
	// Optional lets the candidate leave out the reference's command.
	Optional bool
	// Command is the command once map rules have mapped it.
	Command command.Command
	// Pairing is what the command pairs by.
	Pairing command.Command
	// Action is the deciding rule's action, which is matching for a command no rule selects.
	Action Action
}

// NewRoutes reads the rules that scripts declared through the handle's binding. The other side's
// patterns of replacements route as match rules, after the declared rules.
func NewRoutes(scripts *comparison.Scripts, handle Handle) (*Routes, error) {
	declared := handle.Declared(scripts.Program()).Rules
	routes := &Routes{scripts: scripts, handle: handle, scripted: slices.ContainsFunc(declared, resolvesWithFunction)}
	implied := []Rule{}
	for _, rule := range declared {
		implied = append(implied, impliedRules(rule.Action)...)
	}
	for _, rule := range append(declared, implied...) {
		read, err := newCompiled(rule)
		if err != nil {
			return nil, err
		}
		routes.rules = append(routes.rules, read)
	}
	return routes, nil
}

// resolvesWithFunction reports whether resolving a command that the rule selects calls a function.
func resolvesWithFunction(rule Rule) bool {
	switch action := rule.Action.(type) {
	case ActionMatch:
		return action.Normalise.Ok()
	case ActionMap:
		return true
	case ActionCompare, ActionIgnore, ActionCombine, ActionSplit:
	}
	return false
}

// impliedRules are the match rules of the patterns on the other side of a replacement.
func impliedRules(action Action) []Rule {
	switch action := action.(type) {
	case ActionCombine:
		return matchRules(action.Sources)
	case ActionSplit:
		return matchRules(action.Commands)
	case ActionMatch, ActionMap, ActionCompare, ActionIgnore:
	}
	return nil
}

func matchRules(patterns []string) []Rule {
	rules := make([]Rule, 0, len(patterns))
	for _, pattern := range patterns {
		rules = append(rules, Rule{Pattern: pattern, Action: ActionMatch{}})
	}
	return rules
}

// Resolve applies the map rules that select a command from side, then returns what the first other rule
// that selects the result makes of it.
func (r *Routes) Resolve(ctx context.Context, side model.Side, read command.Command) (Resolved, error) {
	if !r.scripted {
		var unscripted Callbacks
		return r.resolve(unscripted, side, read)
	}
	var resolved Resolved
	err := r.run(ctx, func(callbacks Callbacks) error {
		var err error
		resolved, err = r.resolve(callbacks, side, read)
		return err
	})
	return resolved, err
}

func (r *Routes) resolve(callbacks Callbacks, side model.Side, read command.Command) (Resolved, error) {
	for _, rule := range r.rules {
		if !rule.matches(read) {
			continue
		}
		mapping, maps := rule.mapping()
		if !maps {
			return rule.resolve(callbacks, read)
		}
		mapped, err := callbacks.Map(mapping.Callback, side, read)
		if err != nil {
			return Resolved{}, err
		}
		read = mapped
	}
	//nolint:typeboundary // A command no rule names is routed by its name.
	return Resolved{Route: model.Route(read.CommandName()), Command: read, Pairing: read, Action: ActionMatch{}}, nil
}

// resolve is what the rule, which is not a map rule, makes of a command it selects.
func (c compiled) resolve(callbacks Callbacks, read command.Command) (Resolved, error) {
	resolved := Resolved{Route: model.Route(c.rule.Pattern), Optional: c.rule.Optional, Command: read, Pairing: read, Action: c.rule.Action}
	switch action := c.rule.Action.(type) {
	case ActionMatch:
		if index, ok := action.Normalise.Get(); ok {
			normalised, err := callbacks.Normalise(index, read)
			if err != nil {
				return Resolved{}, err
			}
			resolved.Pairing = normalised
		}
	case ActionCompare:
		resolved.Pairing = command.ComparedOf(read)
	case ActionMap, ActionIgnore, ActionCombine, ActionSplit:
	}
	return resolved, nil
}

// Compare reports whether a compare rule accepts the candidate's command as the reference's.
func (r *Routes) Compare(ctx context.Context, action ActionCompare, reference, candidate command.Command) (equivalent bool, err error) {
	if index, ok := action.Callback.Get(); ok {
		err = r.run(ctx, func(callbacks Callbacks) error {
			var compareErr error
			equivalent, compareErr = callbacks.Compare(index, reference, candidate)
			return compareErr
		})
		return equivalent, err
	}
	return withinExpiry(reference, candidate, action.ExpireMs.Default(0))
}

// Combine answers a candidate command from claims of the reference's commands, one per source.
func (r *Routes) Combine(ctx context.Context, action ActionCombine, read command.Command, claims []Claim) (resp.Value, error) {
	var reply resp.Value
	err := r.run(ctx, func(callbacks Callbacks) error {
		var combineErr error
		reply, combineErr = callbacks.Combine(action.Replacement, read, claims)
		return combineErr
	})
	return reply, err
}

// Split offers the parts of a reference command's reply to the candidate's commands.
func (r *Routes) Split(ctx context.Context, action ActionSplit, replied Replied, offer Offer) error {
	return r.run(ctx, func(callbacks Callbacks) error {
		return callbacks.Split(action, replied, offer)
	})
}

// Arguments are a command of a pattern with arguments after its name, which the command must match.
func Arguments(text string, arguments []string) ([][]byte, error) {
	read, err := compile(text)
	if err != nil {
		return nil, err
	}
	built := read.arguments(arguments)
	if parsed, _ := command.Read(built); !read.matches(parsed) {
		return nil, errors.Errorf("a %s command with these arguments does not match %q", read.name(), text)
	}
	return built, nil
}

// run calls function with the callbacks of a fresh evaluator.
func (r *Routes) run(ctx context.Context, function func(callbacks Callbacks) error) error {
	return errors.WithStack(r.scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
		return function(r.handle.Instance(evaluator))
	}))
}

// withinExpiry reports whether two commands are equal but for expiries at most slack milliseconds apart.
func withinExpiry(reference, candidate command.Command, slack int64) (equivalent bool, err error) {
	referenceRest, referenceExpiry := withoutExpiry(reference)
	candidateRest, candidateExpiry := withoutExpiry(candidate)
	referenceData, err := json.Marshal(referenceRest)
	if err != nil {
		return false, errors.WithStack(err)
	}
	candidateData, err := json.Marshal(candidateRest)
	if err != nil {
		return false, errors.WithStack(err)
	}
	return bytes.Equal(referenceData, candidateData) && expiriesWithin(referenceExpiry, candidateExpiry, slack), nil
}

// withoutExpiry returns a command without its expiry, and the expiry.
func withoutExpiry(read command.Command) (command.Command, Option[command.Expiry]) {
	switch read := read.(type) {
	case command.Set:
		expiry := read.Expiry
		read.Expiry = None[command.Expiry]()
		return read, expiry
	case command.Expire:
		expiry := read.Expiry
		read.Expiry = command.Expiry{}
		return read, Some(expiry)
	case command.HSet, command.Del, command.Generic, command.Compared:
	}
	return read, None[command.Expiry]()
}

// expiriesWithin reports whether both commands have no expiry, or expiries of one kind at most slack apart.
func expiriesWithin(reference, candidate Option[command.Expiry], slack int64) bool {
	referenceExpiry, referenceExpires := reference.Get()
	candidateExpiry, candidateExpires := candidate.Get()
	if !referenceExpires || !candidateExpires {
		return referenceExpires == candidateExpires
	}
	within := func(reference, candidate Option[int64]) bool {
		referenceAt, referenceOk := reference.Get()
		candidateAt, candidateOk := candidate.Get()
		if !referenceOk || !candidateOk {
			return referenceOk == candidateOk
		}
		return max(referenceAt-candidateAt, candidateAt-referenceAt) <= slack
	}
	return within(referenceExpiry.AfterMs, candidateExpiry.AfterMs) && within(referenceExpiry.AtMs, candidateExpiry.AtMs)
}
