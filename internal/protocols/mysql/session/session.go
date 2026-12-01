// Package session follows one MySQL connection's settings and user variables the way the server does.
//
// It never talks to a server: the caller runs each statement and reports its result. Values other than
// literals, DEFAULT, variable reads and CONCAT make a setting unknown.
package session

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// settingState is what the session knows of a setting.
//
//sumtype:decl
type settingState interface{ settingState() }

// variableState is what the session knows of a user variable.
//
//sumtype:decl
type variableState interface{ variableState() }

type knownSetting struct{ Value SettingValue }

type knownVariable struct{ Value Value }

// unknown is a setting or user variable that the session cannot evaluate, and why.
type unknown struct{ Reason string }

func (knownSetting) settingState()   {}
func (knownVariable) variableState() {}
func (unknown) settingState()        {}
func (unknown) variableState()       {}

// Session is one connection's session, on either side of the proxy. It is the only thing that changes the
// connection's settings and user variables, and it is not safe for concurrent use.
type Session struct {
	defaults Defaults
	// collation is the handshake's, which a reset returns to.
	collation uint8
	settings  map[string]settingState
	variables map[string]variableState
}

// New returns the session of a connection whose handshake named a collation.
func New(defaults Defaults, collation uint8) *Session {
	session := &Session{defaults: defaults, collation: collation}
	session.Reset()
	return session
}

// Statement is what the session knows of a statement before it runs.
type Statement struct {
	Kind Kind
	// Unsupported is why the proxy cannot follow an Unsupported statement.
	Unsupported string
	// Context is the session a Data statement runs under.
	Context Option[Context]
	// Unknown is a setting or user variable of the context that the session cannot evaluate.
	Unknown Option[UnknownSetting]
}

// Context is the session that a statement runs under. Its JSON is a spectre.mysql.Context.
type Context struct {
	// Settings are the compared settings that the server has, by lower-case name.
	Settings map[string]SettingValue `json:"settings"`
	// Variables are the user variables that the connection set, by lower-case name without "@".
	Variables map[string]Value `json:"variables"`
}

// UnknownSetting is a setting, or a user variable named with "@", that the session cannot evaluate.
type UnknownSetting struct {
	Name   string
	Reason string
}

func (u UnknownSetting) String() string {
	return fmt.Sprintf("%s is unknown: %s", u.Name, u.Reason)
}

// Reset returns the session to a fresh connection's, as the reset connection command does.
func (s *Session) Reset() {
	s.settings = s.defaults.fresh()
	s.variables = map[string]variableState{}
	characterSet, collation, err := handshakeCollation(s.collation)
	for _, name := range s.defaults.rules().handshakeSettings() {
		switch {
		case err != nil:
			s.settings[name] = unknown{Reason: err.Error()}
		case name == collationConnection:
			s.settings[name] = knownSetting{Value: Text(collation)}
		default:
			s.settings[name] = knownSetting{Value: Text(characterSet)}
		}
	}
}

// Execute runs a statement with run, which is told what the session knows of it and returns its result.
// The statement changes the session only if it succeeds. Errors from run are returned unchanged.
func (s *Session) Execute(command normaliser.Command, run func(statement Statement) (normaliser.Reply, error)) (normaliser.Reply, error) {
	kind, unsupported := classify(command)
	statement := Statement{Kind: kind, Unsupported: unsupported}
	if kind == Data {
		context, unknown := s.context()
		statement.Context, statement.Unknown = Some(context), unknown
	}
	reply, err := run(statement)
	if _, failed := reply.(normaliser.Error); err != nil || failed {
		return reply, err //nolint:wrapcheck // The caller's errors, such as replies to the client, pass through.
	}
	if query, isQuery := command.(normaliser.Query); isQuery && kind == Setting {
		if set, isSet := query.Statement.(*ast.SetStmt); isSet {
			s.set(set)
		}
	}
	return reply, nil
}

// context returns the session as a statement sees it, and the first unknown setting or variable by name.
func (s *Session) context() (Context, Option[UnknownSetting]) {
	context := Context{Settings: make(map[string]SettingValue, len(s.settings)), Variables: map[string]Value{}}
	first := None[UnknownSetting]()
	note := func(name, reason string) {
		if earlier, ok := first.Get(); !ok || name < earlier.Name {
			first = Some(UnknownSetting{Name: name, Reason: reason})
		}
	}
	for name, state := range s.settings {
		switch state := state.(type) {
		case knownSetting:
			context.Settings[name] = state.Value
		case unknown:
			note(name, state.Reason)
		}
	}
	for name, state := range s.variables {
		switch state := state.(type) {
		case knownVariable:
			context.Variables[name] = state.Value
		case unknown:
			note("@"+name, state.Reason)
		}
	}
	return context, first
}

// set applies a SET statement's assignments in order. MySQL evaluates every value before it assigns any,
// so no value sees another assignment of the same statement.
func (s *Session) set(statement *ast.SetStmt) {
	assignments := make([]func(), 0, len(statement.Variables))
	for _, assignment := range statement.Variables {
		assignments = append(assignments, s.assignment(assignment))
	}
	for _, assign := range assignments {
		assign()
	}
}

// assignment evaluates an assignment's value, and returns what assigns it.
func (s *Session) assignment(assignment *ast.VariableAssignment) (assign func()) {
	name := strings.ToLower(assignment.Name)
	switch {
	case assignment.Name == ast.SetNames:
		characterSet := s.characterSetOf(assignment.Value)
		return func() { s.setNames(assignment, characterSet) }
	case assignment.Name == ast.SetCharset:
		characterSet := s.characterSetOf(assignment.Value)
		return func() { s.setCharacterSet(characterSet) }
	case assignment.IsSystem:
		value := s.assigned(name, assignment.Value)
		return func() { s.assign(name, value) }
	}
	value := s.evaluated(assignment.Value)
	return func() { s.variables[name] = value }
}

// characterSetOf returns the character set that SET NAMES or SET CHARACTER SET names.
func (s *Session) characterSetOf(expression ast.ExprNode) settingState {
	if _, ok := expression.(*ast.DefaultExpr); ok {
		return unknown{Reason: "the default character set is not evaluated"}
	}
	return s.assigned(characterSetClient, expression)
}

// assign sets a followed setting, and the setting that MySQL keeps in step with it.
func (s *Session) assign(name string, value settingState) {
	if !s.defaults.rules().followed(name) {
		return
	}
	if _, present := s.settings[name]; !present && s.defaults.rules().listed(name) {
		// The server lacks the setting, so the statement fails there.
		value = unknown{Reason: "the server has no such setting"}
	}
	s.settings[name] = value
	switch name {
	case characterSetConnection:
		s.settings[collationConnection] = s.charsetCollation(value)
	case characterSetServer:
		s.settings[collationServer] = s.charsetCollation(value)
	case collationConnection:
		s.settings[characterSetConnection] = collationCharset(value)
	case collationServer:
		s.settings[characterSetServer] = collationCharset(value)
	}
}

// assigned returns the value a setting takes from an expression.
func (s *Session) assigned(name string, expression ast.ExprNode) settingState {
	if _, isDefault := expression.(*ast.DefaultExpr); isDefault {
		if value, ok := s.defaults.value(name); ok {
			return value
		}
		return unknown{Reason: "the server has no default for it"}
	}
	value, err := s.evaluate(expression)
	if err != nil {
		return unknown{Reason: err.Error()}
	}
	setting, err := s.defaults.rules().setting(name, value)
	if err != nil {
		return unknown{Reason: err.Error()}
	}
	return knownSetting{Value: setting}
}

// setNames sets the character sets of the client, results and connection, and the connection's collation.
// A collation is always named, so it reads nothing that the statement assigns.
func (s *Session) setNames(assignment *ast.VariableAssignment, characterSet settingState) {
	collation := s.charsetCollation(characterSet)
	if assignment.ExtendValue != nil {
		collation = s.assigned(collationConnection, assignment.ExtendValue)
	}
	for _, name := range []string{characterSetClient, characterSetResults, characterSetConnection} {
		s.settings[name] = characterSet
	}
	s.settings[collationConnection] = collation
}

// setCharacterSet sets the character sets of the client and results. The connection's follow the default
// database's, which the session does not know.
func (s *Session) setCharacterSet(characterSet settingState) {
	s.settings[characterSetClient], s.settings[characterSetResults] = characterSet, characterSet
	database := unknown{Reason: "SET CHARACTER SET uses the default database's character set"}
	s.settings[characterSetConnection], s.settings[collationConnection] = database, database
}

// charsetCollation returns the collation that a character set takes when none is named.
func (s *Session) charsetCollation(characterSet settingState) settingState {
	named, ok := knownText(characterSet)
	if !ok {
		return unknown{Reason: "the character set's collation is unknown"}
	}
	utf8mb4, _ := knownText(s.settings["default_collation_for_utf8mb4"])
	collation, err := s.defaults.rules().defaultCollation(named, utf8mb4)
	if err != nil || collation == "" {
		return unknown{Reason: "the character set's collation is unknown"}
	}
	return knownSetting{Value: Text(collation)}
}

// collationCharset returns the character set of a collation.
func collationCharset(collation settingState) settingState {
	named, ok := knownText(collation)
	if !ok {
		return unknown{Reason: "the collation's character set is unknown"}
	}
	characterSet, err := collationCharacterSet(named)
	if err != nil {
		return unknown{Reason: err.Error()}
	}
	return knownSetting{Value: Text(characterSet)}
}

// knownText returns the name that a known character set or collation setting holds.
func knownText(state settingState) (name string, ok bool) {
	known, isKnown := state.(knownSetting)
	if !isKnown {
		return "", false
	}
	text, isText := known.Value.(Text)
	return string(text), isText
}

// evaluated returns the value of an expression, or unknown when the session cannot evaluate it.
func (s *Session) evaluated(expression ast.ExprNode) variableState {
	value, err := s.evaluate(expression)
	if err != nil {
		return unknown{Reason: err.Error()}
	}
	return knownVariable{Value: value}
}

// evaluate returns the value of an expression. Errors never quote values, because they become
// quarantine reasons.
func (s *Session) evaluate(expression ast.ExprNode) (Value, error) {
	switch expression := expression.(type) {
	case *test_driver.ValueExpr:
		return literal(expression)
	case *ast.ColumnNameExpr:
		// A bare word is a string, as in SET time_zone = SYSTEM.
		if expression.Name.Schema.L == "" && expression.Name.Table.L == "" {
			return StringValue(expression.Name.Name.O), nil
		}
	case *ast.VariableExpr:
		return s.read(expression)
	case *ast.ParenthesesExpr:
		return s.evaluate(expression.Expr)
	case *ast.UnaryOperationExpr:
		if expression.Op == opcode.Minus {
			value, err := s.evaluate(expression.V)
			if err != nil {
				return nil, err
			}
			return negated(value)
		}
	case *ast.FuncCallExpr:
		if expression.FnName.L == ast.Concat {
			return s.concatenated(expression.Args)
		}
		return nil, errors.Errorf("%s is not evaluated", strings.ToUpper(expression.FnName.L))
	}
	return nil, errors.New("the expression is not evaluated")
}

// read returns the session's value of a setting or user variable. An unset user variable is NULL.
func (s *Session) read(variable *ast.VariableExpr) (Value, error) {
	name := strings.ToLower(variable.Name)
	switch {
	case variable.Value != nil:
		return nil, errors.New("assignments in expressions are not evaluated")
	case variable.IsSystem && variable.IsGlobal:
		return nil, errors.New("global values are not evaluated")
	case variable.IsSystem:
		return s.readSetting(name)
	}
	switch state := s.variables[name].(type) {
	case knownVariable:
		return state.Value, nil
	case unknown:
		return nil, errors.Errorf("@%s is unknown: %s", name, state.Reason)
	case nil:
	}
	return NullValue{}, nil
}

func (s *Session) readSetting(name string) (Value, error) {
	switch state := s.settings[name].(type) {
	case knownSetting:
		return state.Value.Read(), nil
	case unknown:
		return nil, errors.Errorf("@@%s is unknown: %s", name, state.Reason)
	case nil:
	}
	return nil, errors.Errorf("@@%s is not followed", name)
}

// concatenated joins its arguments' text, and is NULL if any argument is.
func (s *Session) concatenated(arguments []ast.ExprNode) (Value, error) {
	var joined strings.Builder
	for _, argument := range arguments {
		value, err := s.evaluate(argument)
		if err != nil {
			return nil, err
		}
		part, ok := value.Text().Get()
		if !ok {
			return NullValue{}, nil
		}
		joined.WriteString(part)
	}
	return StringValue(joined.String()), nil
}

// literal returns a literal's value, typed as MySQL types it.
func literal(expression *test_driver.ValueExpr) (Value, error) {
	switch value := expression.GetValue().(type) {
	case nil:
		return NullValue{}, nil
	case int64:
		return SignedValue(value), nil
	case uint64:
		return UnsignedValue(value), nil
	case string:
		return StringValue(value), nil
	case *test_driver.MyDecimal:
		return DecimalValue(value.String()), nil
	case float64:
		return DoubleValue(value), nil
	}
	return nil, errors.New("the literal is not evaluated")
}

// negated returns a negated number. MySQL negates an integer beyond the signed range as a decimal.
func negated(value Value) (Value, error) {
	switch value := value.(type) {
	case NullValue:
		return value, nil
	case SignedValue:
		if value == math.MinInt64 {
			return DecimalValue("9223372036854775808"), nil
		}
		return -value, nil
	case UnsignedValue:
		if value <= 1<<63 {
			return SignedValue(-int64(value-1) - 1), nil
		}
		return DecimalValue("-" + strconv.FormatUint(uint64(value), 10)), nil
	case DecimalValue:
		if positive, wasNegative := strings.CutPrefix(string(value), "-"); wasNegative {
			return DecimalValue(positive), nil
		}
		return "-" + value, nil
	case DoubleValue:
		return -value, nil
	case StringValue:
	}
	return nil, errors.New("only numbers are negated")
}
