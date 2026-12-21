// Package scripted pairs MySQL statements by the rules that scripts declare for them.
//
// A rule selects the statements that match a pattern and maps, matches, compares or ignores
// them, or replaces them: a script combines reference replies into one candidate reply, or
// splits one into several. Statements that no rule decides pair exactly. It also defines
// MySQL's script binding.
package scripted

import (
	"context"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Normaliser pairs statements by the scripts' rules, and those no rule decides by its fallback.
type Normaliser struct {
	scripts *comparison.Scripts
	handle  Handle
	parser  *normaliser.Parser
	rules   []rules.Rule[Selector]
	// replacements are the replacement rules, by the index of their using functions.
	replacements map[int]replacement
	// scripted reports whether resolving a statement may call a rule's function.
	scripted bool
	fallback normaliser.Normaliser
}

// New reads the rules that scripts declared through the handle's binding, and the patterns of their replacements.
func New(scripts *comparison.Scripts, handle Handle, fallback normaliser.Normaliser) (*Normaliser, error) {
	declared := handle.Declared(scripts.Program())
	parser := normaliser.NewParser()
	statements := &Normaliser{
		scripts: scripts, handle: handle, parser: parser, rules: declared.Rules, replacements: map[int]replacement{},
		scripted: rules.Scripted(declared.Rules), fallback: fallback,
	}
	for _, rule := range declared.Rules {
		switch action := rule.Action.(type) {
		case rules.ActionCombine:
			read, err := newCombination(parser, rule.Selector.Text, action.Sources)
			if err != nil {
				return nil, errors.Wrapf(err, "read egress.mysql(%q).replaces()", rule.Selector.Text)
			}
			statements.replacements[action.Callback] = read
		case rules.ActionSplit:
			read, err := newSplit(parser, rule.Selector.Text, action.Targets)
			if err != nil {
				return nil, errors.Wrapf(err, "read egress.mysql(%q).replacedBy()", rule.Selector.Text)
			}
			statements.replacements[action.Callback] = read.leavingOut(statements.optionalTargets(read.others()))
		case rules.ActionMap, rules.ActionMatch, rules.ActionCompare, rules.ActionIgnore:
		}
	}
	return statements, nil
}

// optionalTargets says for each target pattern whether the rule that decides its statements lets the candidate leave them out.
func (n *Normaliser) optionalTargets(targets []pattern) []bool {
	optional := make([]bool, 0, len(targets))
	for _, target := range targets {
		decided := false
		for _, rule := range n.rules {
			if _, maps := rule.Action.(rules.ActionMap); !maps && target.selectedBy(rule.Selector) {
				decided = rule.Optional
				break
			}
		}
		optional = append(optional, decided)
	}
	return optional
}

// NewSession starts a session with no default database.
func (n *Normaliser) NewSession() normaliser.Session { //nolint:ireturn // Sessions are the contract's interface.
	return newSession(n, n.fallback.NewSession())
}

// session tracks the default database of one connection, as its fallback session does.
type session struct {
	normaliser *Normaliser
	fallback   normaliser.Session
	database   string
}

func newSession(statements *Normaliser, fallback normaliser.Session) *session {
	return &session{normaliser: statements, fallback: fallback}
}

// ruled returns a command that rules may select, which is a statement when any rule is declared.
func (s *session) ruled(command normaliser.Command) Option[normaliser.Query] {
	if _, selects := normaliser.SelectedDatabase(command); selects || !s.normaliser.declares() {
		return None[normaliser.Query]()
	}
	if query, ok := command.(normaliser.Query); ok {
		return Some(query)
	}
	return None[normaliser.Query]()
}

// declares reports whether any rule is declared.
func (n *Normaliser) declares() bool {
	return len(n.rules) > 0
}

// Reference offers the reply of a statement as the rule that decides it says: split for a replacement, paired
// by pattern or exactly, or not at all if the rule ignores it.
func (s *session) Reference(ctx context.Context, command normaliser.Command, reply normaliser.Reply) (normaliser.Offer, error) {
	if database, selects := normaliser.SelectedDatabase(command); selects {
		if _, ok := reply.(normaliser.OK); ok {
			s.database = database
		}
	}
	query, ruled := s.ruled(command).Get()
	if !ruled {
		return errors.WithStack2(s.fallback.Reference(ctx, command, reply))
	}
	resolved, err := s.normaliser.resolve(ctx, model.Reference, s.database, query)
	if err != nil {
		return normaliser.Offer{}, failed(query, err)
	}
	if _, ignored := resolved.Action().(rules.ActionIgnore); ignored {
		return normaliser.Offer{Ignored: true}, nil
	}
	if split, splits := resolved.Action().(rules.ActionSplit); splits {
		return s.normaliser.split(ctx, resolved, split.Callback, reply)
	}
	return s.offerPaired(ctx, resolved, reply)
}

// offerPaired offers the reply of a statement that no rule ignores or splits, keyed by the rule's pairing or exactly.
func (s *session) offerPaired(ctx context.Context, resolved resolution, reply normaliser.Reply) (normaliser.Offer, error) {
	route, key, exact := resolved.pairing()
	if exact {
		offer, err := s.fallback.Reference(ctx, resolved.Payload.Query, reply)
		for index := range offer.Units {
			offer.Units[index].Key.Database, offer.Units[index].Optional = resolved.Payload.Database, resolved.Optional()
		}
		return offer, errors.WithStack(err)
	}
	unit := normaliser.Unit{Route: route, Key: key, Reply: reply, Optional: resolved.Optional()}
	if _, compares := resolved.Action().(rules.ActionCompare); compares {
		unit.Statement = Some(resolved.Payload)
	}
	return normaliser.Offer{Units: []normaliser.Unit{unit}}, nil
}

// Ignores reports whether the rule that decides a reference statement ignores it.
func (s *session) Ignores(ctx context.Context, command normaliser.Command) (bool, error) {
	query, ruled := s.ruled(command).Get()
	if !ruled {
		return false, nil
	}
	resolved, err := s.normaliser.resolve(ctx, model.Reference, s.database, query)
	if err != nil {
		return false, failed(query, err)
	}
	_, ignored := resolved.Action().(rules.ActionIgnore)
	return ignored, nil
}

// Candidate answers a statement as its rule says: combined from reference replies, or claimed by pattern or
// exactly and checked if the rule compares. An ignored statement has no reference reply to claim.
func (s *session) Candidate(ctx context.Context, command normaliser.Command, claim normaliser.Claim,
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	if database, selects := normaliser.SelectedDatabase(command); selects {
		s.database = database
	}
	query, ruled := s.ruled(command).Get()
	if !ruled {
		return errors.WithStack2(s.fallback.Candidate(ctx, command, claim))
	}
	resolved, err := s.normaliser.resolve(ctx, model.Candidate, s.database, query)
	if err != nil {
		return nil, failed(query, err)
	}
	statement := resolved.Payload
	if _, ignored := resolved.Action().(rules.ActionIgnore); ignored {
		return nil, normaliser.UnmatchedError{Route: normaliser.CommandRoute(statement.Query), Reason: "the reference's statement is ignored, so none answers it"}
	}
	if combine, combines := resolved.Action().(rules.ActionCombine); combines {
		return s.normaliser.combine(ctx, statement, combine.Callback, claim)
	}
	return s.claimPaired(ctx, resolved, claim)
}

// claimPaired answers a statement that no rule ignores or combines with the reference's reply to the statement it
// pairs with, which a compare rule checks.
func (s *session) claimPaired(ctx context.Context, resolved resolution, claim normaliser.Claim) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	statement := resolved.Payload
	route, key, exact := resolved.pairing()
	if exact {
		return errors.WithStack2(s.fallback.Candidate(ctx, statement.Query, inDatabase(claim, statement.Database)))
	}
	claimed, err := claim(ctx, route, key)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	if err := s.normaliser.check(ctx, resolved, route, claimed); err != nil {
		return nil, err
	}
	return claimed.Reply, nil
}

// resolve applies the rules to a statement from side, and normalises it if the rule that decides it says so.
func (n *Normaliser) resolve(ctx context.Context, side model.Side, database string, query normaliser.Query) (resolution, error) {
	statement := normaliser.Statement{Database: database, Query: query, Values: valuesOf(query.Statement)}
	selects := func(selector Selector, payload normaliser.Statement) bool {
		return selector.Selects(payload.Query.Digest())
	}
	if !n.scripted {
		unmapped := func(rules.ActionMap, model.Side, normaliser.Statement) (normaliser.Statement, error) {
			return normaliser.Statement{}, errors.New("no map rule is declared")
		}
		resolved, err := rules.Resolver[Selector, normaliser.Statement]{Selects: selects, Mapping: unmapped}.Resolve(n.rules, side, statement)
		return newResolution(resolved), errors.WithStack(err)
	}
	var result resolution
	err := rules.Run(ctx, n.scripts, n.handle, func(callbacks rules.Callbacks) error {
		mapping := func(action rules.ActionMap, side model.Side, payload normaliser.Statement) (normaliser.Statement, error) {
			mapped, err := callbacks.Map(action.Callback, statementCodec(n.parser, payload), side, payload)
			if err != nil {
				return normaliser.Statement{}, errors.WithStack(err)
			}
			if mapped.Query.SQL != payload.Query.SQL {
				mapped.Values = valuesOf(mapped.Query.Statement)
			} else {
				mapped.Values = payload.Values
			}
			return mapped, nil
		}
		resolved, err := rules.Resolver[Selector, normaliser.Statement]{Selects: selects, Mapping: mapping}.Resolve(n.rules, side, statement)
		if err != nil {
			return errors.WithStack(err)
		}
		result = newResolution(resolved)
		if match, matches := resolved.Action().(rules.ActionMatch); matches {
			if index, normalises := match.Normalise.Get(); normalises {
				paired, err := callbacks.Normalise(index, statementCodec(n.parser, resolved.Payload), resolved.Payload)
				result = result.normalised(paired)
				return errors.WithStack(err)
			}
		}
		return nil
	})
	return result, errors.WithStack(err)
}

// check fails with a DivergentError unless a compare rule's function accepts the candidate's statement as the reference's.
// A statement that no compare rule decides always passes.
func (n *Normaliser) check(ctx context.Context, resolved resolution, route model.Route, claimed normaliser.Claimed) error {
	action, compares := resolved.Action().(rules.ActionCompare)
	if !compares {
		return nil
	}
	candidate := resolved.Payload
	reference, ok := claimed.Statement.Get()
	index, scripted := action.Callback.Get()
	if !ok || !scripted {
		return normaliser.UnsupportedError{Route: route, Reason: "the reference's statement cannot be compared"}
	}
	var equivalent bool
	err := rules.Run(ctx, n.scripts, n.handle, func(callbacks rules.Callbacks) error {
		var compareErr error
		equivalent, compareErr = callbacks.Compare(index, statementCodec(n.parser, candidate), reference, candidate)
		return errors.WithStack(compareErr)
	})
	switch {
	case err != nil:
		return normaliser.UnsupportedError{Route: route, Reason: "a rule's function failed: " + err.Error()}
	case !equivalent:
		return normaliser.DivergentError{Route: route, Reason: "the candidate's statement differs from the reference's it pairs with"}
	}
	return nil
}

// split offers the replies that a script splits a reference statement's reply into.
func (n *Normaliser) split(ctx context.Context, resolved resolution, callback int, reply normaliser.Reply) (normaliser.Offer, error) {
	replaced := n.replacements[callback]
	statement := resolved.Payload
	rows, ok := reply.(normaliser.Rows)
	if !ok {
		return normaliser.Offer{}, errors.Errorf("%s needs rows, not %T", replaced, reply)
	}
	source, err := replaced.own().expand(rows.Columns)
	if err != nil {
		return normaliser.Offer{}, err
	}
	labelled, err := source.rows(rows)
	if err != nil {
		return normaliser.Offer{}, err
	}
	columns := source.definitions(rows.Columns)
	units := []normaliser.Unit{}
	offers := make([]rules.Offer, 0, len(replaced.others()))
	for index, target := range replaced.others() {
		optional := resolved.Optional() || replaced.optionalAt(index)
		offers = append(offers, func(_ *javascript.Scope, arguments []sobek.Value) error {
			unit, err := offeredUnit(target, arguments, columns, statement.Database)
			unit.Optional = optional
			if err == nil {
				units = append(units, unit)
			}
			return err
		})
	}
	err = rules.Run(ctx, n.scripts, n.handle, func(callbacks rules.Callbacks) error {
		return errors.WithStack(callbacks.Split(callback, statementCodec(n.parser, statement), rowsCodec(), statement, labelled, offers))
	})
	if err != nil {
		return normaliser.Offer{}, failed(statement.Query, err)
	}
	return normaliser.Offer{Units: units}, nil
}

// offeredUnit is the unit that a script's offer of a reply to a target statement makes.
func offeredUnit(target pattern, arguments []sobek.Value, columns []normaliser.Column, database string) (normaliser.Unit, error) {
	values, offered, err := readOffer(arguments)
	if err != nil {
		return normaliser.Unit{}, err
	}
	split, err := target.reply(offered, columns)
	if err != nil {
		return normaliser.Unit{}, err
	}
	return normaliser.Unit{Route: target.route(), Key: target.key(database, values), Reply: split}, nil
}

// readOffer reads the values, then the rows, that a script offers a reply with.
func readOffer(arguments []sobek.Value) ([]normaliser.Value, []Row, error) {
	last := len(arguments) - 1
	if last < 0 {
		return nil, nil, errors.New("offer requires rows after its values")
	}
	values, err := statementValues(arguments[:last])
	if err != nil {
		return nil, nil, err
	}
	rows, err := readRows(arguments[last])
	return values, rows, err
}

// combine answers a candidate statement with the rows a script builds from the reference
// replies it claims. A claimed reply without rows answers the statement as it is.
func (n *Normaliser) combine(ctx context.Context, statement normaliser.Statement, callback int, claim normaliser.Claim,
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	replaced := n.replacements[callback]
	columns := []normaliser.Column{}
	claims := make([]rules.Claim, 0, len(replaced.others()))
	for _, source := range replaced.others() {
		claims = append(claims, func(scope *javascript.Scope, arguments []sobek.Value) (sobek.Value, error) {
			values, err := statementValues(arguments)
			if err != nil {
				return nil, err
			}
			claimed, err := claimRows(ctx, claim, source.route(), source.key(statement.Database, values))
			if err != nil {
				return nil, err
			}
			columns = append(columns, claimed.Columns...)
			labelled, err := source.rows(claimed)
			return rowsValue(scope.Runtime(), labelled), err
		})
	}
	var rows []Row
	err := rules.Run(ctx, n.scripts, n.handle, func(callbacks rules.Callbacks) error {
		var combineErr error
		rows, combineErr = callbacks.Combine(callback, statementCodec(n.parser, statement), rowsCodec(), statement, claims)
		return errors.WithStack(combineErr)
	})
	if rowless, ok := errors.AsType[rowlessError](err); ok {
		return rowless.claimed(), nil
	}
	if failed, ok := errors.AsType[claimError](err); ok {
		return nil, failed
	}
	var built normaliser.Rows
	if err == nil {
		built, err = replaced.own().reply(rows, columns)
	}
	if err != nil {
		// The script failed, so the candidate statement cannot be answered.
		return nil, normaliser.UnsupportedError{Route: replaced.own().route(), Reason: err.Error()}
	}
	return built, nil
}

// claimRows claims the rows of the reference's reply to the statement that key names.
func claimRows(ctx context.Context, claim normaliser.Claim, route model.Route, key normaliser.Key) (normaliser.Rows, error) {
	claimed, err := claim(ctx, route, key)
	if err != nil {
		return normaliser.Rows{}, newClaimError(err)
	}
	rows, ok := claimed.Reply.(normaliser.Rows)
	if !ok {
		return normaliser.Rows{}, newRowlessError(claimed.Reply)
	}
	return rows, nil
}

// resolution is how rules resolve one statement.
type resolution struct {
	rules.Resolved[Selector, normaliser.Statement]
	// paired is the statement as it pairs, which a match rule's normalise function may have changed.
	paired normaliser.Statement
}

func newResolution(resolved rules.Resolved[Selector, normaliser.Statement]) resolution {
	return resolution{Resolved: resolved, paired: resolved.Payload}
}

// normalised is the resolution with the statement as a match rule's normalise function returned it.
func (r resolution) normalised(paired normaliser.Statement) resolution {
	r.paired = paired
	return r
}

// pairing is the route and key a statement's units pair by. A statement that no rule names by pattern pairs
// exactly, which is the fallback's to key.
func (r resolution) pairing() (route model.Route, key normaliser.Key, exact bool) {
	statement := r.paired
	route = normaliser.CommandRoute(statement.Query)
	rule, decided := r.Rule.Get()
	if !decided {
		return route, normaliser.Key{}, true
	}
	switch action := rule.Action.(type) {
	case rules.ActionCompare:
		return route, normaliser.Key{Database: statement.Database, Pattern: statement.Query.PairedBy()}, false
	case rules.ActionMatch:
		if !action.Normalise.Ok() && !rule.Selector.Replacement {
			return route, normaliser.Key{}, true
		}
	case rules.ActionMap, rules.ActionIgnore, rules.ActionCombine, rules.ActionSplit:
	}
	return route, normaliser.Key{Database: statement.Database, Pattern: statement.Query.PairedBy(), Values: statement.Values}, false
}

// rowlessError carries a claimed reply that has no rows for the script to combine.
type rowlessError struct {
	reply normaliser.Reply
}

func newRowlessError(reply normaliser.Reply) rowlessError {
	return rowlessError{reply: reply}
}

func (r rowlessError) Error() string {
	return "claimed reply has no rows"
}

// claimed is the reply that was claimed.
func (r rowlessError) claimed() normaliser.Reply { //nolint:ireturn // Replies are the contract's sum type.
	return r.reply
}

// claimError is a claim's failure, which the engine has already reported.
type claimError struct {
	err error
}

func newClaimError(err error) claimError {
	return claimError{err: err}
}

func (c claimError) Error() string {
	return c.err.Error()
}

func (c claimError) Unwrap() error {
	return c.err
}

// inDatabase is a claim whose units are of a database that rules may have mapped a statement to.
func inDatabase(claim normaliser.Claim, database string) normaliser.Claim {
	return func(ctx context.Context, route model.Route, key normaliser.Key) (normaliser.Claimed, error) {
		key.Database = database
		return claim(ctx, route, key)
	}
}

// failed is a rule's function failing, which quarantines the candidate as unable to answer.
func failed(query normaliser.Query, err error) error {
	return normaliser.UnsupportedError{Route: normaliser.CommandRoute(query), Reason: "a rule's function failed: " + err.Error()}
}
