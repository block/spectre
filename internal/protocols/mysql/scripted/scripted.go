// Package scripted pairs MySQL statements that scripts declare replace each other.
//
// A script combines reference replies into one candidate reply, or splits one into several. Other
// statements pair by pattern and values, or by the fallback. It also defines MySQL's script binding.
package scripted

import (
	"context"
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Normaliser pairs statements by the scripts' replacements, and others by its fallback.
type Normaliser struct {
	runner   runner
	rules    []rule
	ignored  Ignored
	optional Optional
	fallback normaliser.Normaliser
}

// rule is a statement replacement with its patterns read.
type rule struct {
	replacement Replacement
	statements  []pattern
	sources     []pattern
}

// New reads the patterns of the statement replacements that scripts declared through the handle's binding.
func New(scripts *comparison.Scripts, handle Handle, fallback normaliser.Normaliser) (*Normaliser, error) {
	parser := normaliser.NewParser()
	run := newRunner(scripts, handle)
	declared := run.declared()
	rules := []rule{}
	for _, replacement := range declared.Replacements {
		read, err := newRule(parser, replacement)
		if err != nil {
			return nil, errors.Wrapf(err, "read %s", replacement)
		}
		rules = append(rules, read)
	}
	ignored, err := newIgnored(declared.Ignored...)
	if err != nil {
		return nil, err
	}
	optional, err := newOptional(declared.Optional...)
	if err != nil {
		return nil, err
	}
	return &Normaliser{runner: run, rules: rules, ignored: ignored, optional: optional, fallback: fallback}, nil
}

// newRule reads a replacement's patterns. The candidate's replies are built, so its patterns must name their columns.
func newRule(parser *normaliser.Parser, replacement Replacement) (rule, error) {
	statements, err := readPatterns(parser, replacement.Statements())
	if err != nil {
		return rule{}, err
	}
	for _, built := range statements {
		if err := built.checkBuilt(); err != nil {
			return rule{}, err
		}
	}
	sources, err := readPatterns(parser, replacement.Sources())
	if err != nil {
		return rule{}, err
	}
	return rule{replacement: replacement, statements: statements, sources: sources}, nil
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

// Ignored returns the statements that the reference may run outside any request.
func (n *Normaliser) Ignored() Ignored {
	return n.ignored
}

// Optional returns the statements that the candidate may leave out.
func (n *Normaliser) Optional() Optional {
	return n.optional
}

// NewSession starts a session with no default database.
func (n *Normaliser) NewSession() normaliser.Session { //nolint:ireturn // Sessions are the contract's interface.
	return newSession(n.runner, n.rules, n.fallback.NewSession())
}

// session tracks the default database of one connection, as its fallback session does.
type session struct {
	runner   runner
	rules    []rule
	fallback normaliser.Session
	database string
}

func newSession(runner runner, rules []rule, fallback normaliser.Session) *session {
	return &session{runner: runner, rules: rules, fallback: fallback}
}

// Reference splits the reply of a statement that several candidate statements replace,
// and offers that of any other statement that matches a pattern under its pattern.
func (s *session) Reference(ctx context.Context, command normaliser.Command, reply normaliser.Reply) ([]normaliser.Unit, error) {
	if database, selects := normaliser.SelectedDatabase(command); selects {
		if _, ok := reply.(normaliser.OK); ok {
			s.database = database
		}
	}
	if matched, ok := s.match(command); ok {
		for _, rule := range s.rules {
			if !rule.replacement.Combines() && rule.sources[0].matches(matched.digest) {
				return s.split(ctx, rule, matched.values, reply)
			}
			if namesPattern(rule, matched.digest) {
				return []normaliser.Unit{{Route: matched.route, Key: keyOf(s.database, matched), Reply: reply}}, nil
			}
		}
	}
	return errors.WithStack2(s.fallback.Reference(ctx, command, reply))
}

// split offers the replies that a script splits a reference statement's reply into.
func (s *session) split(ctx context.Context, rule rule, values []normaliser.Value, reply normaliser.Reply) ([]normaliser.Unit, error) {
	rows, ok := reply.(normaliser.Rows)
	if !ok {
		return nil, errors.Errorf("%s needs rows, not %T", rule.replacement, reply)
	}
	source, err := rule.sources[0].expand(rows.Columns)
	if err != nil {
		return nil, err
	}
	labelled, err := source.rows(rows)
	if err != nil {
		return nil, err
	}
	columns := source.definitions(rows.Columns)
	units := []normaliser.Unit{}
	err = s.runner.run(ctx, func(callbacks Callbacks) error {
		return callbacks.Split(rule.replacement, values, labelled, func(index int, values []Option[string], offered []Row) error {
			statement := rule.statements[index]
			split, err := statement.reply(offered, columns)
			if err != nil {
				return err
			}
			units = append(units, normaliser.Unit{Route: statement.route(), Key: statement.key(s.database, values), Reply: split})
			return nil
		})
	})
	return units, errors.WithStack(err)
}

// Candidate answers a statement that replaces several reference statements from their
// replies, and claims the reply of any other statement that matches a pattern by its pattern.
func (s *session) Candidate(ctx context.Context, command normaliser.Command, claim normaliser.Claim,
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	if database, selects := normaliser.SelectedDatabase(command); selects {
		s.database = database
	}
	if matched, ok := s.match(command); ok {
		for _, rule := range s.rules {
			if rule.replacement.Combines() && rule.statements[0].matches(matched.digest) {
				return s.combine(ctx, rule, matched.values, claim)
			}
			if namesPattern(rule, matched.digest) {
				return errors.WithStack2(claim(ctx, matched.route, keyOf(s.database, matched)))
			}
		}
	}
	return errors.WithStack2(s.fallback.Candidate(ctx, command, claim))
}

// combine answers a candidate statement with the rows a script builds from the reference
// replies it claims. A claimed reply without rows answers the statement as it is.
func (s *session) combine(ctx context.Context, rule rule, values []normaliser.Value, claim normaliser.Claim,
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	columns := []normaliser.Column{}
	claims := make([]Claim, 0, len(rule.sources))
	for _, source := range rule.sources {
		claims = append(claims, func(values []Option[string]) ([]Row, error) {
			reply, err := claim(ctx, source.route(), source.key(s.database, values))
			if err != nil {
				return nil, newClaimError(err)
			}
			rows, ok := reply.(normaliser.Rows)
			if !ok {
				return nil, newRowlessError(reply)
			}
			columns = append(columns, rows.Columns...)
			return source.rows(rows)
		})
	}
	var rows []Row
	err := s.runner.run(ctx, func(callbacks Callbacks) error {
		var combineErr error
		rows, combineErr = callbacks.Combine(rule.replacement, values, claims)
		return errors.WithStack(combineErr)
	})
	if rowless, ok := errors.AsType[rowlessError](err); ok {
		return rowless.claimed(), nil
	}
	if failed, ok := errors.AsType[claimError](err); ok {
		return nil, failed
	}
	if err == nil {
		var built normaliser.Rows
		if built, err = rule.statements[0].reply(rows, columns); err == nil {
			return built, nil
		}
	}
	// The script failed, so the candidate statement cannot be answered.
	return nil, normaliser.UnsupportedError{Route: rule.statements[0].route(), Reason: err.Error()}
}

// namesPattern reports whether a pattern of a rule, on either side, matches a statement with the digest.
func namesPattern(rule rule, digest string) bool {
	return slices.ContainsFunc(slices.Concat(rule.statements, rule.sources), func(named pattern) bool {
		return named.matches(digest)
	})
}

// matched is a single statement's pattern digest and its values. The digest ignores optimiser hints, so
// pairedBy adds those that the parser left out of the statement's tree.
type matched struct {
	digest   string
	pairedBy string
	values   []normaliser.Value
	// route is that of the statement's tree, which is its pattern's, because they normalise alike.
	route model.Route
}

// keyOf pairs a statement with the same statements of its pattern, in the same default database.
func keyOf(database string, statement matched) normaliser.Key {
	return normaliser.Key{Database: database, Pattern: statement.pairedBy, Values: statement.values}
}

// match reads a command that is a SELECT statement, which may match a pattern.
func (s *session) match(command normaliser.Command) (matched, bool) {
	query, ok := command.(normaliser.Query)
	if !ok || len(s.rules) == 0 {
		return matched{}, false
	}
	if _, selects := query.Statement.(*ast.SelectStmt); !selects {
		return matched{}, false
	}
	text := normaliser.Digest(query.SQL)
	return matched{digest: text, pairedBy: query.PairedBy(text), values: valuesOf(query.Statement), route: normaliser.CommandRoute(query)}, true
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
