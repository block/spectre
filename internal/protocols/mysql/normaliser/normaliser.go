// Package normaliser is the contract between the MySQL proxy and what understands statements.
//
// A normaliser turns parsed reference statements and replies into units that candidate statements
// claim. The proxy owns connections, the database, pairing, saved memory and quarantine.
package normaliser

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
	"github.com/pingcap/tidb/pkg/parser/mysql"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver" // Literal values for the parser, without the rest of TiDB.

	"github.com/block/spectre/internal/model"
)

// Normaliser starts a session for each connection a service opens to the proxy.
type Normaliser interface {
	NewSession() Session
}

// Session follows one connection's commands, in the order the service sends them.
type Session interface {
	// Reference returns what a forwarded command and its reply offer to the candidate.
	Reference(ctx context.Context, command Command, reply Reply) (Offer, error)
	// Candidate answers a command from claimed units. An UnsupportedError, UnmatchedError or
	// DivergentError quarantines the candidate.
	Candidate(ctx context.Context, command Command, claim Claim) (Reply, error)
	// Ignores reports whether the reference's command is one that rules never pair.
	Ignores(ctx context.Context, command Command) (ignored bool, err error)
}

// Offer is what a forwarded command and its reply offer to the candidate.
type Offer struct {
	Units []Unit
	// Ignored reports that rules never pair the command, whether or not it names a request.
	Ignored bool
}

// Unit is what one candidate claim pairs with. Its route names the traffic and must
// hold no values. Its key decides the pairing.
type Unit struct {
	Route model.Route
	Key   Key
	Reply Reply
	// Optional lets the candidate leave the unit out.
	Optional bool
	// Statement is the reference's statement, once mapped, for compare rules to check the candidate's against.
	Statement Option[Statement]
}

// Statement is a statement as rules see it, once map rules have mapped it.
type Statement struct {
	// Database is the default database it runs in.
	Database string
	Query    Query
	// Values are the statement's literal values in the order they are written.
	Values []Value
}

// Key pairs a unit with units of the same statement in the same default database. A
// statement is named by its text, or by the pattern it matched and its values.
type Key struct {
	Database  string  `json:"database"`
	Statement string  `json:"statement,omitzero"`
	Pattern   string  `json:"pattern,omitzero"`
	Values    []Value `json:"values,omitzero"`
}

// Claim waits for the reference unit with the same route and key. It fails, and the candidate
// is quarantined, when there is none.
type Claim func(ctx context.Context, route model.Route, key Key) (Claimed, error)

// Claimed is the reference unit that a claim paired with.
type Claimed struct {
	Reply Reply
	// Statement is the reference's statement, if the unit has one.
	Statement Option[Statement]
}

// UnsupportedError reports a candidate command that the normaliser cannot answer.
type UnsupportedError struct {
	Route  model.Route
	Reason string
}

func (e UnsupportedError) Error() string {
	return fmt.Sprintf("%s: %s", e.Route, e.Reason)
}

// UnmatchedError reports a candidate command that no reference reply can answer, because rules ignore the reference's.
type UnmatchedError struct {
	Route  model.Route
	Reason string
}

func (e UnmatchedError) Error() string {
	return fmt.Sprintf("%s: %s", e.Route, e.Reason)
}

// DivergentError reports a candidate command that differs from the reference command it paired with.
type DivergentError struct {
	Route  model.Route
	Reason string
}

func (e DivergentError) Error() string {
	return fmt.Sprintf("%s: %s", e.Route, e.Reason)
}

// Command is a statement or command that a service sent.
//
//sumtype:decl
type Command interface {
	command()
}

// Query is one statement, as text and as what it parsed to, split from text that may hold several. A normaliser
// must not change the statement, as its restored texts are read once, when it is parsed.
type Query struct {
	SQL       string
	Statement ast.StmtNode
	// Ambiguous is set for a statement that reads differently under the SQL modes that an UnknownMode
	// connection may be in, so what it means is not known.
	Ambiguous bool
	end       int
	text      string
	digest    string
	pairedBy  string
}

// newQuery returns a statement whose text, with its separator, ends at end in the text it was parsed from.
// It fails for a tree that cannot be restored, which then has no digest.
func newQuery(sql string, statement ast.StmtNode, end int) (Query, error) {
	query := Query{SQL: sql, Statement: statement, end: end}
	for _, restore := range []struct {
		text  *string
		flags format.RestoreFlags
	}{
		{&query.text, format.DefaultRestoreFlags},
		{&query.digest, digestFlags},
		{&query.pairedBy, digestFlags &^ format.RestoreWithoutHints},
	} {
		text, err := restored(statement, restore.flags)
		if err != nil {
			return Query{}, err
		}
		*restore.text = text
	}
	return query, nil
}

func (Query) command() {}

// textEnd returns where the statement's text, with its separator, ends in the text it was parsed from.
func (q Query) textEnd() int {
	return q.end
}

// Text returns the text a statement pairs by: what its tree restores to, with its optimiser hints.
func (q Query) Text() string {
	return q.text
}

// Digest returns the statement's text without its values, comments, optimiser hints or spacing, in lower
// case. Lists of values fold into one (...), so the length of an IN list or of VALUES rows does not matter.
func (q Query) Digest() string {
	return q.digest
}

// PairedBy returns the statement's digest with its optimiser hints, so statements that differ in them do not pair.
func (q Query) PairedBy() string {
	return q.pairedBy
}

// UnparsedQuery is a text statement that the parser could not read, or whose tree cannot be restored. Neither
// has a digest, so the proxy does not follow it.
type UnparsedQuery struct {
	SQL string
	// Reason is one of the fixed reasons below. Quarantines report it, so it never quotes the statement.
	Reason string
}

// The reasons a statement is unparsed. Parser errors quote the statement's text, which may hold values.
const (
	noStatement = "no statement"
	unreadable  = "it does not parse"
	unprintable = "its tree does not print"
)

func (UnparsedQuery) command() {}

// UseDatabase selects the default database.
type UseDatabase struct {
	Name string
}

func (UseDatabase) command() {}

// SelectedDatabase returns the default database that a command selects, if all it
// does is select one.
func SelectedDatabase(command Command) (database string, selects bool) {
	switch command := command.(type) {
	case UseDatabase:
		return command.Name, true
	case Query:
		if use, ok := command.Statement.(*ast.UseStmt); ok {
			return use.DBName, true
		}
	case UnparsedQuery:
	}
	return "", false
}

// Reply is what the database answered a command with.
//
//sumtype:decl
type Reply interface {
	reply()
}

// Rows is a result set in the text protocol.
type Rows struct {
	Columns []Column
	Rows    [][]Value
}

func (Rows) reply() {}

// Value is one value of a row as text. An absent value is NULL.
type Value = Option[string]

// Column is the definition of a result column.
type Column struct {
	Schema, Table, OrgTable, Name, OrgName string
	Charset                                uint16
	Length                                 uint32
	Type                                   uint8
	Flags                                  uint16
	Decimals                               uint8
}

// OK is the reply to a command that returned no rows.
type OK struct {
	AffectedRows, InsertID uint64
	Status, Warnings       uint16
}

func (OK) reply() {}

// Error is an error that the database answered with.
type Error struct {
	Code    uint16
	State   string
	Message string
}

func (Error) reply() {}

// Parser reads text statements into commands. It is safe for concurrent use.
type Parser struct {
	// parsers are reused, because each holds buffers and none can parse concurrently.
	parsers *sync.Pool
}

// NewParser returns a parser of MySQL statements.
func NewParser() *Parser {
	return &Parser{parsers: &sync.Pool{New: func() any { return parser.New() }}}
}

// Parse returns a Query for each statement that sql holds, in order, or one UnparsedQuery. It reads them
// as MySQL's default SQL mode does.
func (p *Parser) Parse(sql string) []Command {
	return p.ParseInMode(sql, mysql.ModeNone)
}

// UnknownMode stands for the SQL mode of a connection whose sql_mode is not known. It is not a mode that the
// server has: ParseInMode reads under it as under several, and marks the statements that read differently.
const UnknownMode mysql.SQLMode = 1 << 62

// strictestMode changes how quotes, backslashes, || and NOT read, which are the readings that modes change.
const strictestMode = mysql.ModeANSIQuotes | mysql.ModePipesAsConcat | mysql.ModeNoBackslashEscapes | mysql.ModeHighNotPrecedence

// ParseInMode returns the commands that sql holds, read under an SQL mode. Under UnknownMode, it marks as
// Ambiguous each statement that reads differently under the default mode and under the strictest.
func (p *Parser) ParseInMode(sql string, mode mysql.SQLMode) []Command {
	return p.parseAt(sql, 0, mode)
}

// parseAt returns the commands that sql holds, which starts at offset in the text being parsed, so each
// query's textEnd stays a position in that text however often what follows a statement is read again.
func (p *Parser) parseAt(sql string, offset int, mode mysql.SQLMode) []Command {
	if mode == UnknownMode {
		return p.parseUnderUnknownMode(sql, offset)
	}
	commands, err := p.read(sql, offset, mode)
	switch {
	case err != nil:
		return p.parseApart(sql, offset, mode)
	case len(commands) == 0:
		return []Command{UnparsedQuery{SQL: sql, Reason: noStatement}}
	}
	return commands
}

// parseUnderUnknownMode reads sql under the default mode and the strictest. A statement that restores
// differently is ambiguous, and so is every one if the readings hold different numbers of statements.
func (p *Parser) parseUnderUnknownMode(sql string, offset int) []Command {
	usual, strict := p.parseAt(sql, offset, mysql.ModeNone), p.parseAt(sql, offset, strictestMode)
	for index, command := range usual {
		query, isQuery := command.(Query)
		if !isQuery {
			continue
		}
		if len(strict) != len(usual) || !sameReading(query.Text(), strict[index]) {
			query.Ambiguous = true
			usual[index] = query
		}
	}
	return usual
}

// sameReading reports whether a command is a statement that restores to text.
func sameReading(text string, command Command) bool {
	query, isQuery := command.(Query)
	return isQuery && query.Text() == text
}

// read returns a Query for each statement that sql holds, which starts at offset in the text being parsed.
func (p *Parser) read(sql string, offset int, mode mysql.SQLMode) ([]Command, error) {
	statements, err := p.statements(sql, mode)
	if err != nil {
		return nil, err
	}
	tokens, err := parser.Tokenize(sql, mode)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	commands := make([]Command, 0, len(statements))
	for _, statement := range statements {
		start, end := statement.OriginTextPosition(), statement.OriginTextPosition()+len(statement.Text())
		text := statementSQL(sql, tokens, start, end)
		query, err := newQuery(text, statement, offset+end)
		if err != nil {
			commands = append(commands, UnparsedQuery{SQL: text, Reason: unprintable})
			continue
		}
		commands = append(commands, query)
	}
	return commands, nil
}

// statementSQL returns a statement's text, which runs from start to end in sql, from its first token to its
// last, without the separator that ends it.
func statementSQL(sql string, tokens []parser.Token, start, end int) string {
	within := tokensWithin(tokens, start, end)
	if len(within) > 0 && isSeparator(within[len(within)-1]) {
		within = within[:len(within)-1]
	}
	if len(within) == 0 {
		return ""
	}
	return sql[within[0].Offset:within[len(within)-1].End]
}

// tokensWithin returns the tokens that run from start to end. Tokens are in text order, so the search for the
// first is binary: a text of many statements calls it once for each.
func tokensWithin(tokens []parser.Token, start, end int) []parser.Token {
	first, _ := slices.BinarySearchFunc(tokens, start, func(token parser.Token, start int) int {
		return cmp.Compare(token.Offset, start)
	})
	last := first
	for last < len(tokens) && tokens[last].End <= end {
		last++
	}
	return tokens[first:last]
}

func isSeparator(token parser.Token) bool {
	return token.Kind == parser.TokenSymbol && token.Text == ";"
}

// parseApart reads each statement before the first that does not parse on its own, as MySQL runs them.
// That one and those after it are one UnparsedQuery, as an earlier statement may change how they read.
func (p *Parser) parseApart(sql string, offset int, mode mysql.SQLMode) []Command {
	commands := []Command{}
	start := 0
	// The last piece ends with the text, where no separator follows.
	for _, end := range append(separatorEnds(sql, mode), len(sql)) {
		if end <= start {
			continue
		}
		piece, err := p.read(sql[start:end], offset+start, mode)
		if err != nil {
			return append(commands, UnparsedQuery{SQL: strings.TrimSpace(sql[start:]), Reason: unreadable})
		}
		// A piece with no statement, such as a lone separator, joins the one after it.
		if len(piece) > 0 {
			commands, start = append(commands, piece...), end
		}
	}
	if len(commands) == 0 {
		return []Command{UnparsedQuery{SQL: strings.TrimSpace(sql), Reason: noStatement}}
	}
	return commands
}

// separatorEnds returns where each statement separator in sql ends, up to the first token that cannot be read.
func separatorEnds(sql string, mode mysql.SQLMode) []int {
	tokens, _ := parser.Tokenize(sql, mode) //nolint:errcheck // The text after an unreadable token is one piece.
	ends := []int{}
	for _, token := range tokens {
		if isSeparator(token) {
			ends = append(ends, token.End)
		}
	}
	return ends
}

// statements parses sql under an SQL mode.
func (p *Parser) statements(sql string, mode mysql.SQLMode) ([]ast.StmtNode, error) {
	sqlParser, ok := p.parsers.Get().(*parser.Parser)
	if !ok {
		sqlParser = parser.New()
	}
	defer p.parsers.Put(sqlParser)
	sqlParser.SetSQLMode(mode)
	statements, _, err := sqlParser.Parse(sql, "", "")
	return statements, errors.WithStack(err)
}

// Remaining returns the statements of sql after the first ran of commands, which parsing sql returned, read
// again under mode. MySQL reads each statement only once those before it ran, which may change the mode.
func (p *Parser) Remaining(sql string, commands []Command, ran int, mode mysql.SQLMode) []Command {
	end := 0
	for _, command := range commands[:ran] {
		query, isQuery := command.(Query)
		if !isQuery {
			return commands[ran:]
		}
		end = query.textEnd()
	}
	if tokens, err := parser.Tokenize(sql[end:], mode); err == nil && len(tokens) == 0 {
		return nil
	}
	return p.parseAt(sql[end:], end, mode)
}
