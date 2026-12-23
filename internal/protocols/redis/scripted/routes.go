package scripted

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Routes resolves commands by the rules that scripts declared.
type Routes struct {
	scripts  *comparison.Scripts
	handle   Handle
	declared Declarations
	plan     rules.Plan[Selector]
	patterns map[string]pattern
}

// Resolved is what the rules make of a command.
type Resolved struct {
	// Route is the pattern of the rule that decides, else the command's name, so keys never reach logs.
	Route model.Route
	// Conversion explicitly permits changing the negotiated RESP version when replaying.
	Conversion Option[Conversion]
	// Optional lets the candidate leave out the reference's command.
	Optional bool
	// Command is the command once map rules have mapped it.
	Command command.Command
	// Pairing is what the command pairs by.
	Pairing command.Command
	// Action is the deciding rule's action, which is matching for a command no rule selects.
	Action rules.Action
}

// NewRoutes reads the rules that scripts declared through the handle's binding.
func NewRoutes(scripts *comparison.Scripts, handle Handle) (*Routes, error) {
	declared := handle.Declared(scripts.Program())
	routes := &Routes{scripts: scripts, handle: handle, declared: declared, plan: rules.NewPlan(declared.Rules), patterns: map[string]pattern{}}
	for _, rule := range declared.Rules {
		read, err := compile(rule.Selector.Pattern)
		if err != nil {
			return nil, err
		}
		routes.patterns[rule.Selector.Pattern] = read
	}
	return routes, nil
}

// Resolve applies the map rules that select a command from side, then returns what the first other rule
// that selects the result makes of it.
func (r *Routes) Resolve(ctx context.Context, side model.Side, read command.Command) (Resolved, error) {
	if !r.plan.Scripted() {
		var unscripted rules.Callbacks
		return r.resolve(unscripted, side, read)
	}
	var resolved Resolved
	err := rules.Run(ctx, r.scripts, r.handle, func(callbacks rules.Callbacks) error {
		var err error
		resolved, err = r.resolve(callbacks, side, read)
		return err
	})
	return resolved, errors.WithStack(err)
}

func (r *Routes) resolve(callbacks rules.Callbacks, side model.Side, read command.Command) (Resolved, error) {
	execution := rules.Execution[Selector, command.Command]{
		Selects: func(selector Selector, read command.Command) (bool, error) {
			return r.patterns[selector.Pattern].matches(read), nil
		},
		Map: func(action rules.ActionMap, side model.Side, read command.Command) (command.Command, error) {
			return errors.WithStack2(callbacks.Map(action.Callback, commandCodec(), side, read))
		},
		Normalise: Some(func(action rules.ActionMatch, read command.Command) (command.Command, error) {
			index, _ := action.Normalise.Get()
			return errors.WithStack2(callbacks.Normalise(index, commandCodec(), read))
		}),
	}
	decided, err := r.plan.Execute(execution, side, read)
	if err != nil {
		return Resolved{}, errors.WithStack(err)
	}
	resolved := Resolved{Optional: decided.Optional(), Command: decided.Payload, Pairing: decided.Identity, Action: decided.Action()}
	rule, decides := decided.Rule.Get()
	if !decides {
		//nolint:typeboundary // A command no rule names is routed by its name.
		resolved.Route = model.Route(decided.Payload.CommandName())
		return resolved, nil
	}
	resolved.Route = model.Route(rule.Selector.Pattern)
	resolved.Conversion = rule.Selector.Conversion
	if _, compares := rule.Action.(rules.ActionCompare); compares {
		resolved.Pairing = command.ComparedOf(decided.Payload)
	}
	return resolved, nil
}

// Compare reports whether a compare rule accepts the candidate's command as the reference's.
func (r *Routes) Compare(ctx context.Context, action rules.ActionCompare, reference, candidate command.Command) (equivalent bool, err error) {
	if index, ok := action.Callback.Get(); ok {
		err = rules.Run(ctx, r.scripts, r.handle, func(callbacks rules.Callbacks) error {
			var compareErr error
			equivalent, compareErr = callbacks.Compare(index, commandCodec(), reference, candidate)
			return errors.WithStack(compareErr)
		})
		return equivalent, errors.WithStack(err)
	}
	slack := int64(0)
	if index, ok := action.Tolerance.Get(); ok {
		slack = r.declared.Tolerances[index]
	}
	return withinExpiry(reference, candidate, slack)
}

// Combine answers a candidate command, with the using function at callback, from claims of the reference's commands, one per source.
func (r *Routes) Combine(ctx context.Context, callback int, read command.Command, claims []Claim) (resp.Value, error) {
	var reply resp.Value
	err := rules.Run(ctx, r.scripts, r.handle, func(callbacks rules.Callbacks) error {
		var combineErr error
		reply, combineErr = callbacks.Combine(callback, commandCodec(), replyCodec(), read, scriptClaims(claims))
		return errors.WithStack(combineErr)
	})
	return reply, errors.WithStack(err)
}

// Split offers the parts of a reference command's reply, with the using function at callback, to the
// candidate's commands of each target.
func (r *Routes) Split(ctx context.Context, callback int, targets []string, replied Replied, offer Offer) error {
	return errors.WithStack(rules.Run(ctx, r.scripts, r.handle, func(callbacks rules.Callbacks) error {
		return errors.WithStack(callbacks.Split(callback, commandCodec(), replyCodec(), replied.Command, replied.Reply, scriptOffers(len(targets), offer)))
	}))
}

// Arguments are a command of a pattern with arguments after its name, which the command must match.
func Arguments(text string, arguments []string) ([][]byte, error) {
	read, err := compile(text)
	if err != nil {
		return nil, err
	}
	built, err := read.arguments(arguments)
	if err != nil {
		return nil, err
	}
	if parsed, _ := command.Read(built); !read.matches(parsed) {
		return nil, errors.Errorf("a %s command with these arguments does not match %q", read.name(), text)
	}
	return built, nil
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
