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

	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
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

// NewParser returns a parser of MySQL statements in the default SQL mode.
func NewParser() *Parser {
	return &Parser{parsers: &sync.Pool{New: func() any { return parser.New() }}}
}

// Parse returns a Query for each statement that sql holds, in order, or one UnparsedQuery.
func (p *Parser) Parse(sql string) []Command {
	sqlParser, ok := p.parsers.Get().(*parser.Parser)
	if !ok {
		sqlParser = parser.New()
	}
	defer p.parsers.Put(sqlParser)
	statements, _, err := sqlParser.Parse(sql, "", "")
	switch {
	case err != nil:
		return []Command{UnparsedQuery{SQL: sql, Reason: err.Error()}}
	case len(statements) == 0:
		return []Command{UnparsedQuery{SQL: sql, Reason: "no statement"}}
	}
	commands := make([]Command, 0, len(statements))
	for _, statement := range statements {
		// A statement's text runs from the end of the one before, so it holds the spacing and separator between them.
		text := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(statement.Text()), ";"))
		commands = append(commands, Query{SQL: text, Statement: statement})
	}
	return commands
}
