// Package normaliser is the contract between the MySQL proxy and what understands statements.
//
// A normaliser turns parsed reference statements and replies into units that candidate statements
// claim. The proxy owns connections, the database, pairing, saved memory and quarantine.
package normaliser

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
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
}

func (Query) command() {}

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

// ParseInMode returns the commands that sql holds, read under an SQL mode, which changes how quotes,
// backslashes, || and NOT read.
func (p *Parser) ParseInMode(sql string, mode mysql.SQLMode) []Command {
	commands, err := p.read(sql, mode)
	switch {
	case err != nil:
		return p.parseApart(sql, mode)
	case len(commands) == 0:
		return []Command{UnparsedQuery{SQL: sql, Reason: "no statement"}}
	}
	return commands
}

// read returns a Query for each statement that sql holds.
func (p *Parser) read(sql string, mode mysql.SQLMode) ([]Command, error) {
	statements, err := p.statements(sql, mode)
	if err != nil {
		return nil, err
	}
	commands := make([]Command, 0, len(statements))
	for _, statement := range statements {
		// A statement's text runs from the end of the one before, so it holds the spacing and separator between them.
		text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(statement.Text()), ";"))
		commands = append(commands, Query{SQL: text, Statement: statement})
	}
	return commands, nil
}

// parseApart reads each statement before the first that does not parse on its own, as MySQL runs them before
// it fails. That statement and those after it are one UnparsedQuery, because where they end is not known.
// A statement before it may change the SQL mode, so that the rest parse once read again.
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

// statements parses sql under an SQL mode.
func (p *Parser) statements(sql string, mode mysql.SQLMode) ([]ast.StmtNode, error) {
	sqlParser, ok := p.parsers.Get().(*parser.Parser)
	if !ok {
		sqlParser = parser.New()
	}
	defer p.parsers.Put(sqlParser)
	sqlParser.SetSQLMode(mode)
	statements, warnings, err := sqlParser.Parse(sql, "", "")
	if err != nil {
		return nil, errors.WithStack(err)
	}
	for _, warning := range warnings {
		if dropsHint(warning) {
			// MySQL may follow a hint that the parser leaves out, so the statement's tree is not what runs.
			return nil, errors.New("the parser leaves out an optimiser hint")
		}
	}
	return statements, nil
}

// dropsHint reports whether a parser warning means that it left an optimiser hint out of a statement's tree.
func dropsHint(warning error) bool {
	for _, dropped := range []*terror.Error{
		parser.ErrWarnOptimizerHintUnsupportedHint, parser.ErrWarnOptimizerHintInvalidToken, parser.ErrWarnOptimizerHintParseError,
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
