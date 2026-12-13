// Package normaliser is the contract between the MySQL proxy and what understands statements.
//
// A normaliser turns parsed reference statements and replies into units that candidate statements
// claim. The proxy owns connections, the database, pairing, saved memory and quarantine.
package normaliser

import (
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
	"github.com/pingcap/tidb/pkg/parser/terror"
	_ "github.com/pingcap/tidb/pkg/parser/test_driver" // Literal values for the parser, without the rest of TiDB.

	"github.com/block/spectre/internal/model"
)

// Normaliser starts a session for each connection a service opens to the proxy.
type Normaliser interface {
	NewSession() Session
}

// Session follows one connection's commands, in the order the service sends them.
type Session interface {
	// Reference returns the units a forwarded command and its reply offer to the candidate.
	Reference(ctx context.Context, command Command, reply Reply) ([]Unit, error)
	// Candidate answers a command from claimed units. An UnsupportedError quarantines the candidate.
	Candidate(ctx context.Context, command Command, claim Claim) (Reply, error)
}

// Unit is what one candidate claim pairs with. Its route names the traffic and must
// hold no values. Its key decides the pairing.
type Unit struct {
	Route model.Route
	Key   Key
	Reply Reply
}

// Key pairs a unit with units of the same statement in the same default database. A
// statement is named by its text, or by the pattern it matched and its values.
type Key struct {
	Database  string  `json:"database"`
	Statement string  `json:"statement,omitzero"`
	Pattern   string  `json:"pattern,omitzero"`
	Values    []Value `json:"values,omitzero"`
}

// Claim waits for the reply of the reference unit with the same route and key. It
// fails, and the candidate is quarantined, when there is none.
type Claim func(ctx context.Context, route model.Route, key Key) (Reply, error)

// UnsupportedError reports a candidate command that the normaliser cannot answer.
type UnsupportedError struct {
	Route  model.Route
	Reason string
}

func (e UnsupportedError) Error() string {
	return fmt.Sprintf("%s: %s", e.Route, e.Reason)
}

// Command is a statement or command that a service sent.
//
//sumtype:decl
type Command interface {
	command()
}

// Query is one statement, as text and as what it parsed to. Text that holds several
// statements is split into a Query for each. A normaliser must not change the statement.
type Query struct {
	SQL       string
	Statement ast.StmtNode
	// Hints are the optimiser hint comments of a statement that the parser read with some hint left out of
	// its tree, which MySQL may follow. They are empty for a statement whose tree holds all its hints.
	Hints []string
	// Ambiguous is set for a statement that reads differently under the SQL modes that an UnknownMode
	// connection may be in, so what it means is not known.
	Ambiguous bool
	digest    string
}

// newQuery returns a statement and its tree, digested from a tree of its own.
func newQuery(sql string, statement, digested ast.StmtNode) Query {
	return Query{SQL: sql, Statement: statement, digest: digestOf(digested, sql)}
}

func (Query) command() {}

// Text returns the text a statement pairs by: what its tree restores to, and its hints. A statement
// that cannot be restored pairs by the text it was sent as.
func (q Query) Text() string {
	var restored strings.Builder
	if err := q.Statement.Restore(format.NewRestoreCtx(format.DefaultRestoreFlags, &restored)); err != nil {
		return q.SQL
	}
	return q.PairedBy(restored.String())
}

// Digest returns the statement as its tree restores in lower case, with each value as ? and without
// comments or hints. Repeated items of IN lists and VALUES rows fold into one.
func (q Query) Digest() string {
	return q.digest
}

// PairedBy returns the text a statement pairs by, given what its tree restores to. The hints that the tree
// lacks are part of it, so statements that differ only in them do not pair.
func (q Query) PairedBy(restored string) string {
	if len(q.Hints) == 0 {
		return restored
	}
	return restored + " " + strings.Join(q.Hints, " ")
}

// UnparsedQuery is a text statement that the parser could not read.
type UnparsedQuery struct {
	SQL    string
	Reason string
}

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
	if mode == UnknownMode {
		return p.parseUnderUnknownMode(sql)
	}
	commands, err := p.read(sql, mode)
	switch {
	case err != nil:
		return p.parseApart(sql, mode)
	case len(commands) == 0:
		return []Command{UnparsedQuery{SQL: sql, Reason: "no statement"}}
	}
	return commands
}

// parseUnderUnknownMode reads sql under the default mode and the strictest. A statement that restores
// differently is ambiguous, and so is every one if the readings hold different numbers of statements.
func (p *Parser) parseUnderUnknownMode(sql string) []Command {
	usual, strict := p.ParseInMode(sql, mysql.ModeNone), p.ParseInMode(sql, strictestMode)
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

// read returns a Query for each statement that sql holds.
func (p *Parser) read(sql string, mode mysql.SQLMode) ([]Command, error) {
	statements, droppedHint, err := p.statements(sql, mode)
	if err != nil {
		return nil, err
	}
	// Digests change the trees they restore, so they read their own.
	digested, _, err := p.statements(sql, mode)
	if err != nil {
		return nil, err
	}
	commands := make([]Command, 0, len(statements))
	for index, statement := range statements {
		// A statement's text runs from the end of the one before, so it holds the spacing and separator between them.
		text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(statement.Text()), ";"))
		query := newQuery(text, statement, digested[index])
		if droppedHint {
			// The warning does not say which statement lost a hint, so each one's hints count.
			query.Hints = hintsOf(text, mode)
		}
		commands = append(commands, query)
	}
	return commands, nil
}

// hintsOf returns the optimiser hint comments of a statement's text, each as /*+ ... */ with its whitespace
// collapsed outside strings and quoted names, so that spacing does not tell hints apart.
func hintsOf(sql string, mode mysql.SQLMode) []string {
	hints := []string{}
	for _, fragment := range Fragments(sql, mode) {
		if fragment.Kind != HintComment {
			continue
		}
		body := strings.TrimSuffix(strings.TrimPrefix(fragment.Text, "/*+"), "*/")
		hints = append(hints, "/*+ "+collapseSpace(body, mode)+" */")
	}
	return hints
}

// collapseSpace replaces each run of whitespace outside strings and quoted names with one space,
// and drops it at either end.
func collapseSpace(text string, mode mysql.SQLMode) string {
	var collapsed strings.Builder
	space := false
	for at := 0; at < len(text); {
		char := text[at]
		switch {
		case char == ' ' || char == '\t' || char == '\n' || char == '\r' || char == '\f' || char == '\v':
			space = collapsed.Len() > 0
			at++
			continue
		case char == '\'' || char == '"' || char == '`':
			length := quotedLength(text[at:], mode)
			collapsed.WriteString(spaceBefore(space) + text[at:at+length])
			at += length
		default:
			collapsed.WriteString(spaceBefore(space) + text[at:at+1])
			at++
		}
		space = false
	}
	return collapsed.String()
}

// spaceBefore returns the space that a collapsed run of whitespace leaves, if there was one.
func spaceBefore(space bool) string {
	if space {
		return " "
	}
	return ""
}

// parseApart reads each statement before the first that does not parse on its own, as MySQL runs them.
// That one and those after it are one UnparsedQuery, as an earlier statement may change how they read.
func (p *Parser) parseApart(sql string, mode mysql.SQLMode) []Command {
	commands := []Command{}
	start := 0
	// The last piece ends with the text, where no separator follows.
	for _, end := range append(separatorEnds(sql, mode), len(sql)) {
		if end <= start {
			continue
		}
		piece, err := p.read(sql[start:end], mode)
		if err != nil {
			return append(commands, UnparsedQuery{SQL: strings.TrimSpace(sql[start:]), Reason: err.Error()})
		}
		// A piece with no statement, such as a lone separator, joins the one after it.
		if len(piece) > 0 {
			commands, start = append(commands, piece...), end
		}
	}
	if len(commands) == 0 {
		return []Command{UnparsedQuery{SQL: strings.TrimSpace(sql), Reason: "no statement"}}
	}
	return commands
}

// statements parses sql under an SQL mode, and reports whether the parser left an optimiser hint out of a tree.
func (p *Parser) statements(sql string, mode mysql.SQLMode) (statements []ast.StmtNode, droppedHint bool, err error) {
	sqlParser, ok := p.parsers.Get().(*parser.Parser)
	if !ok {
		sqlParser = parser.New()
	}
	defer p.parsers.Put(sqlParser)
	sqlParser.SetSQLMode(mode)
	statements, warnings, err := sqlParser.Parse(sql, "", "")
	if err != nil {
		return nil, false, errors.WithStack(err)
	}
	// The parser reuses its result slice for the next text it parses.
	return slices.Clone(statements), slices.ContainsFunc(warnings, dropsHint), nil
}

// dropsHint reports whether a parser warning means it left a hint out of a statement's tree, which MySQL
// may follow. A hint with a syntax error is reported as a parse error, as no other warning is.
func dropsHint(warning error) bool {
	for _, dropped := range []*terror.Error{
		parser.ErrParse, parser.ErrWarnOptimizerHintUnsupportedHint, parser.ErrWarnOptimizerHintInvalidToken, parser.ErrWarnOptimizerHintParseError,
		parser.ErrWarnOptimizerHintInvalidInteger, parser.ErrWarnOptimizerHintWrongPos,
	} {
		if dropped.Equal(warning) {
			return true
		}
	}
	return false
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
		// Statements' texts follow each other, but for a line break that may fall between them.
		text := query.Statement.Text()
		start := strings.Index(sql[end:], text)
		if start < 0 {
			return commands[ran:]
		}
		end += start + len(text)
	}
	if strings.TrimSpace(sql[end:]) == "" {
		return nil
	}
	return p.ParseInMode(sql[end:], mode)
}
