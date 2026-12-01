// Package session follows one MySQL connection's settings and user variables the way the server does.
//
// It never talks to a server: the caller runs each statement and reports its result. Values other than
// literals, DEFAULT, variable reads and CONCAT make a setting unknown.
package session

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/engine"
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
// connection's settings, user variables and transactions, and it is not safe for concurrent use.
type Session struct {
	defaults Defaults
	// collation is the handshake's, which a reset returns to.
	collation uint8
	settings  map[string]settingState
	variables map[string]variableState
	// next holds the characteristics that SET TRANSACTION gives only the next transaction.
	next map[string]settingState
	open Option[*transaction]
	// started counts the connection's transactions. A reset keeps it, so no number is used twice.
	started Transaction
	// database is the default database, which a reset keeps.
	database Option[string]
	// unanswered are the settings that the session does not follow but has set, so reads cannot give them back.
	unanswered map[string]bool
}

// New returns the session of a connection whose handshake named a collation, and a database, if any.
func New(defaults Defaults, collation uint8, database Option[string]) *Session {
	session := &Session{defaults: defaults, collation: collation, database: database}
	session.Reset()
	return session
}

// Span is where a statement falls among its connection's transactions.
type Span struct { //nolint:singleusestruct // The proxy follows transactions from a statement's span alone.
	// Transaction is the transaction that the statement runs in, if any.
	Transaction Option[Transaction]
	// After is the transaction open once the statement has run, if it succeeds.
	After Option[Transaction]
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
	Span
	// Ends is how the statement ends the transaction it runs in, if it does.
	Ends Option[Outcome]
	// Savepoint is what a savepoint statement does in its transaction.
	Savepoint Option[SavepointChange]
	// Answer is the reply that a SettingsRead gets, as the server gives it, unless it fails or reads an unknown setting.
	Answer Option[normaliser.Rows]
	// Fails is the error that MySQL answers the statement with, which the proxy can send without running it.
	Fails Option[normaliser.Error]
}

// Paired reports whether a statement is paired, given the request it belongs to. Drivers end transactions
// themselves, so an end of a transaction in which no statement named a request is not paired.
func (s Statement) Paired(requestID Option[engine.RequestID]) bool {
	switch {
	case s.Kind == Unsupported || s.Fails.Ok():
		return false
	case s.Kind == Data:
		return true
	case s.Ends.Ok():
		return requestID.Ok()
	}
	return s.Savepoint.Ok()
}

// Context is the session that a statement runs under. Its JSON is a spectre.mysql.Context.
type Context struct {
	// Settings are the compared settings that the server has, by lower-case name.
	Settings map[string]SettingValue `json:"settings"`
	// Variables are the user variables that the connection set, by lower-case name without "@".
	Variables map[string]Value `json:"variables"`
	// Characteristics are what the statement's transaction runs with. An autocommitted statement is a transaction.
	Characteristics Characteristics `json:"characteristics"`
}

// UnknownSetting is a setting, or a user variable named with "@", that the session cannot evaluate.
type UnknownSetting struct {
	Name   string
	Reason string
}

func (u UnknownSetting) String() string {
	return fmt.Sprintf("%s is unknown: %s", u.Name, u.Reason)
}

// Reset returns the session to a fresh connection's, as the reset connection command does. It rolls back
// any open transaction.
func (s *Session) Reset() {
	s.settings = s.defaults.fresh()
	s.variables = map[string]variableState{}
	s.next = map[string]settingState{}
	s.unanswered = map[string]bool{}
	s.open = None[*transaction]()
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

// Execute runs a statement with run, returning run's result and errors unchanged. The statement changes the session
// only if it succeeds, but one that starts a transaction because autocommit is off starts it even if it fails.
func (s *Session) Execute(command normaliser.Command, run func(statement Statement) (normaliser.Reply, error)) (normaliser.Reply, error) {
	prepared := s.prepare(command)
	reply, err := run(prepared.statement)
	if _, failed := reply.(normaliser.Error); err != nil || failed {
		return reply, err //nolint:wrapcheck // The caller's errors, such as replies to the client, pass through.
	}
	prepared.apply()
	return reply, nil
}

// ParserMode returns the SQL mode that the connection's next statement is read under. While sql_mode is
// unknown, it is the default's, which reads statements as most modes do.
func (s *Session) ParserMode() parsermysql.SQLMode {
	mode := parsermysql.SQLMode(parsermysql.ModeNone)
	setting, known := s.settings[sqlMode].(knownSetting)
	if !known {
		return mode
	}
	modes, _ := setting.Value.(Modes)
	for _, name := range modes {
		mode |= parsermysql.Str2SQLMode[string(name)]
	}
	return mode
}

// Agrees compares the session's transaction state with the status flags of the server's reply to a reference
// command, and takes the server's state where they differ. A state that the session does not know is learnt.
func (s *Session) Agrees(status uint16) (agrees bool) {
	flags := flagsOf(status)
	agrees = true
	if on, known := knownFlag(s.setting(autocommit)); !known || on != flags.autocommit {
		agrees = !known
		s.settings[autocommit] = knownSetting{Value: Flag(flags.autocommit)}
	}
	open, isOpen := s.open.Get()
	switch {
	case isOpen && !flags.inTransaction:
		agrees = false
		s.open = None[*transaction]()
	case !isOpen && flags.inTransaction:
		agrees = false
		s.begin(begin{ReadOnly: Some(flags.readOnly)})
	case isOpen:
		if readOnly, known := knownFlag(open.Characteristics[transactionReadOnly]); !known || readOnly != flags.readOnly {
			agrees = agrees && !known
			open.Characteristics[transactionReadOnly] = knownSetting{Value: Flag(flags.readOnly)}
		}
	}
	return agrees
}

// prepared is a statement as it runs, and what it changes once it succeeds.
type prepared struct {
	statement Statement
	apply     func()
}

// prepare returns what the session knows of a statement, and what the statement changes.
func (s *Session) prepare(command normaliser.Command) prepared {
	sorted := classify(command)
	statement := Statement{Kind: sorted.kind, Unsupported: sorted.unsupported}
	if open, isOpen := s.open.Get(); isOpen {
		statement.Transaction, statement.After = Some(open.Number), Some(open.Number)
	}
	switch sorted.kind {
	case Data:
		return s.prepareData(command, statement)
	case Setting:
		return s.prepareSetting(command, statement)
	case Begin, End, Savepoint:
		if read, ok := sorted.control.Get(); ok {
			return s.prepareControl(read, statement)
		}
	case SettingsRead:
		return s.prepareRead(command, statement)
	case Unsupported:
	}
	return prepared{statement: statement, apply: func() {}}
}

// prepareData starts a transaction for a statement on a table when autocommit is off.
func (s *Session) prepareData(command normaliser.Command, statement Statement) prepared {
	touches := touchesTables(command)
	if _, isOpen := s.open.Get(); !isOpen && touches && s.autocommitOff() {
		opened := s.begin(begin{})
		statement.Transaction, statement.After = Some(opened.Number), Some(opened.Number)
	}
	context, unknown := s.context()
	statement.Context, statement.Unknown = Some(context), unknown
	return prepared{statement: statement, apply: func() {
		if _, isOpen := s.open.Get(); !isOpen && touches {
			// An autocommitted statement is a transaction, so it uses up the next transaction's characteristics.
			clear(s.next)
		}
	}}
}

// prepareSetting evaluates a SET statement. Turning autocommit on commits an open transaction that autocommit
// being off started.
func (s *Session) prepareSetting(command normaliser.Command, statement Statement) prepared {
	nothing := prepared{statement: statement, apply: func() {}}
	if use, isUse := command.(normaliser.UseDatabase); isUse {
		return prepared{statement: statement, apply: func() { s.database = Some(use.Name) }}
	}
	query, isQuery := command.(normaliser.Query)
	if !isQuery {
		return nothing
	}
	if use, isUse := query.Statement.(*ast.UseStmt); isUse {
		return prepared{statement: statement, apply: func() { s.database = Some(use.DBName) }}
	}
	set, isSet := query.Statement.(*ast.SetStmt)
	if !isSet {
		return nothing
	}
	assignments := s.assignments(query.SQL, set)
	_, isOpen := s.open.Get()
	turnsOn := false
	for _, assignment := range assignments {
		if assignment.oneShot && isOpen {
			statement.Fails = Some(normaliser.Error{
				Code: errorCharacteristicsInUse, State: "25001",
				Message: "Transaction characteristics can't be changed while a transaction is in progress",
			})
			nothing.statement = statement
			return nothing
		}
		if value, sets := assignment.autocommit.Get(); sets {
			turnsOn, _ = knownFlag(value)
		}
	}
	if isOpen && turnsOn && s.autocommitOff() {
		statement.Ends, statement.After = Some(Commit), None[Transaction]()
	}
	return prepared{statement: statement, apply: func() {
		for _, assignment := range assignments {
			assignment.apply()
		}
		if statement.Ends.Ok() {
			s.open = None[*transaction]()
		}
	}}
}

// prepareControl follows a statement that starts or ends a transaction, or changes a savepoint.
func (s *Session) prepareControl(read control, statement Statement) prepared {
	nothing := prepared{statement: statement, apply: func() {}}
	_, isOpen := s.open.Get()
	switch read := read.(type) {
	case begin:
		if isOpen {
			statement.Ends = Some(Commit)
		}
		statement.After = Some(s.started + 1)
		return prepared{statement: statement, apply: func() { s.begin(read) }}
	case end:
		if reason, chains := s.chains(); chains {
			statement.Kind, statement.Unsupported = Unsupported, reason
			nothing.statement = statement
			return nothing
		}
		if !isOpen {
			return nothing
		}
		statement.Ends, statement.After = Some(read.Outcome), None[Transaction]()
		return prepared{statement: statement, apply: func() { s.open = None[*transaction]() }}
	case savepointControl:
		return s.prepareSavepoint(read, statement)
	}
	return nothing
}

// prepareSavepoint finds the savepoint that a savepoint statement names.
func (s *Session) prepareSavepoint(read savepointControl, statement Statement) prepared {
	nothing := func(statement Statement) prepared { return prepared{statement: statement, apply: func() {}} }
	open, isOpen := s.open.Get()
	switch {
	case !isOpen && s.autocommitOff():
		// The server keeps the savepoint for the transaction that the next statement starts.
		statement.Kind, statement.Unsupported = Unsupported, "savepoints before a transaction's first statement are not supported"
		return nothing(statement)
	case !isOpen && read.Action == SetSavepoint:
		// Outside a transaction, the server accepts a savepoint and forgets it.
		return nothing(statement)
	case read.Action == SetSavepoint:
		kept := slices.DeleteFunc(slices.Clone(open.Savepoints), func(name string) bool { return name == read.Name })
		statement.Savepoint = Some(SavepointChange{Action: SetSavepoint, Depth: len(kept) + 1})
		return prepared{statement: statement, apply: func() { open.Savepoints = append(kept, read.Name) }}
	}
	depth, found := 0, false
	if isOpen {
		depth, found = open.savepoint(read.Name)
	}
	if !found {
		statement.Fails = Some(normaliser.Error{
			Code: errorNoSavepoint, State: "42000", Message: fmt.Sprintf("SAVEPOINT %s does not exist", read.Name),
		})
		return nothing(statement)
	}
	statement.Savepoint = Some(SavepointChange{Action: read.Action, Depth: depth})
	kept := depth
	if read.Action == ReleaseSavepoint {
		kept = depth - 1
	}
	return prepared{statement: statement, apply: func() { open.Savepoints = open.Savepoints[:kept] }}
}

// begin opens a transaction with the next transaction's characteristics, and uses them up.
func (s *Session) begin(started begin) *transaction {
	s.started++
	characteristics := map[string]settingState{}
	for _, name := range []string{transactionIsolation, transactionReadOnly} {
		characteristics[name] = s.characteristic(name)
	}
	if readOnly, ok := started.ReadOnly.Get(); ok {
		characteristics[transactionReadOnly] = knownSetting{Value: Flag(readOnly)}
	}
	opened := &transaction{Number: s.started, Characteristics: characteristics, ConsistentSnapshot: started.ConsistentSnapshot}
	s.open = Some(opened)
	clear(s.next)
	return opened
}

// characteristic returns the value of a characteristic that the next transaction runs with.
func (s *Session) characteristic(name string) settingState {
	if value, ok := s.next[name]; ok {
		return value
	}
	return s.setting(name)
}

// setting returns what the session knows of a setting that it keeps the value of.
func (s *Session) setting(name string) settingState {
	if value, ok := s.settings[name]; ok {
		return value
	}
	return unknown{Reason: "the server has no such setting"}
}

// autocommitOff reports whether autocommit is known to be off.
func (s *Session) autocommitOff() bool {
	on, known := knownFlag(s.setting(autocommit))
	return known && !on
}

// chains reports why COMMIT and ROLLBACK cannot be followed, if completion_type makes them chain or release.
func (s *Session) chains() (reason string, chains bool) {
	switch state := s.setting(completionType).(type) {
	case knownSetting:
		if state.Value == Text("NO_CHAIN") {
			return "", false
		}
		return "completion_type other than NO_CHAIN is not supported", true
	case unknown:
		return UnknownSetting{Name: completionType, Reason: state.Reason}.String(), true
	}
	return "", false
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
		if s.defaults.rules().isTransactional(name) {
			continue
		}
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
	if state, isUnknown := s.setting(autocommit).(unknown); isUnknown {
		note(autocommit, state.Reason)
	}
	characteristic := s.characteristic
	if open, isOpen := s.open.Get(); isOpen {
		characteristic = func(name string) settingState { return open.Characteristics[name] }
		context.Characteristics.ConsistentSnapshot = open.ConsistentSnapshot
	}
	isolation, readOnly := characteristic(transactionIsolation), characteristic(transactionReadOnly)
	if text, known := knownText(isolation); known {
		context.Characteristics.Isolation = Isolation(text)
	} else {
		note(transactionIsolation, reasonOf(isolation))
	}
	if flag, known := knownFlag(readOnly); known {
		context.Characteristics.ReadOnly = flag
	} else {
		note(transactionReadOnly, reasonOf(readOnly))
	}
	return context, first
}

// prepareRead answers a settings read from the session, as the server would. A read of a setting that the
// server lacks fails, and one of a setting that the session cannot give back is unknown.
func (s *Session) prepareRead(command normaliser.Command, statement Statement) prepared {
	nothing := prepared{statement: statement, apply: func() {}}
	query, isQuery := command.(normaliser.Query)
	if !isQuery {
		return nothing
	}
	selection, isSelect := query.Statement.(*ast.SelectStmt)
	if !isSelect {
		return nothing
	}
	columns, unknown := s.textColumns()
	answer := normaliser.Rows{Rows: [][]normaliser.Value{{}}}
	for _, field := range selection.Fields.Fields {
		column, value := normaliser.Column{}, None[string]()
		switch expression := field.Expr.(type) {
		case *ast.VariableExpr:
			variable, fails, unknownSetting := s.answerSetting(expression, columns)
			if fails.Ok() {
				// The server resolves every setting before it reads any, so a missing one fails the read.
				statement.Fails = fails
				nothing.statement = statement
				return nothing
			}
			if !unknown.Ok() {
				unknown = unknownSetting
			}
			column, value = variable.Column, variable.Value
			column.Name = fieldText(field)
		case *test_driver.ValueExpr:
			column, value = constantColumn(expression, fieldText(field), columns)
		}
		if field.AsName.O != "" {
			column.Name = field.AsName.O
		}
		answer.Columns, answer.Rows[0] = append(answer.Columns, column), append(answer.Rows[0], value)
	}
	if unknown.Ok() {
		statement.Unknown = unknown
	} else {
		statement.Answer = Some(answer)
	}
	nothing.statement = statement
	return nothing
}

// answerSetting returns the column and value that a read of a setting gives, or the error that the server gives
// it, or why the session cannot give it back.
func (s *Session) answerSetting(expression *ast.VariableExpr, columns textColumns,
) (Variable, Option[normaliser.Error], Option[UnknownSetting]) {
	name := strings.ToLower(expression.Name)
	unknownAs := func(reason string) (Variable, Option[normaliser.Error], Option[UnknownSetting]) {
		return Variable{}, None[normaliser.Error](), Some(UnknownSetting{Name: name, Reason: reason})
	}
	if reason, unread := s.defaults.unknownReads().Get(); unread {
		return unknownAs(reason)
	}
	variable, has := s.defaults.variable(name)
	switch {
	case !has:
		return Variable{}, Some(unknownSettingError(name)), None[UnknownSetting]()
	case expression.IsGlobal:
		return unknownAs("global values are not read")
	}
	value, err := s.settingText(name, variable.Value)
	if err != nil {
		return unknownAs(err.Error())
	}
	variable.Value = value
	if variable.Column.Charset != binaryCollation {
		width, err := collationWidth(variable.Column.Charset)
		if err != nil {
			return unknownAs(err.Error())
		}
		variable.Column.Charset, variable.Column.Length, err = columns.setting(variable.Column.Length / width)
		if err != nil {
			return unknownAs(err.Error())
		}
	}
	return variable, None[normaliser.Error](), None[UnknownSetting]()
}

// settingText returns the session's value of a setting as a read gives it, given the server's default.
// Errors never quote the value.
func (s *Session) settingText(name string, server Option[string]) (Option[string], error) {
	switch {
	case name == databaseCharacterSet || name == databaseCollation:
		return s.databaseText(name)
	case s.defaults.rules().isVolatile(name):
		return None[string](), errors.New("it changes with every statement")
	case s.unanswered[name]:
		return None[string](), errors.New("the value it was set to is not evaluated")
	}
	state, followed := s.settings[name]
	if !followed {
		return server, nil
	}
	switch state := state.(type) {
	case knownSetting:
		return state.Value.Read().Text(), nil
	case unknown:
		return None[string](), errors.New(state.Reason)
	}
	return server, nil
}

// databaseText returns the default database's character set or collation, or the server's without one.
func (s *Session) databaseText(name string) (Option[string], error) {
	database, selected := s.database.Get()
	if !selected {
		server := characterSetServer
		if name == databaseCollation {
			server = collationServer
		}
		return s.settingText(server, None[string]())
	}
	schema, known := s.defaults.schema(database)
	switch {
	case !known:
		return None[string](), errors.New("the default database's character set is not known")
	case name == databaseCollation:
		return Some(schema.Collation), nil
	}
	return Some(schema.CharacterSet), nil
}

// textColumns returns how the connection's results describe text. Text is sent in the results' character
// set, in the connection's collation if it is of that set, and otherwise in the set's own default.
func (s *Session) textColumns() (textColumns, Option[UnknownSetting]) {
	unknownAs := func(name, reason string) (textColumns, Option[UnknownSetting]) {
		return newTextColumns(textCollation{}, None[textCollation]()), Some(UnknownSetting{Name: name, Reason: reason})
	}
	connectionName, known := knownText(s.settings[collationConnection])
	if !known {
		return unknownAs(collationConnection, reasonOf(s.settings[collationConnection]))
	}
	connection, err := collationOf(connectionName)
	if err != nil {
		return unknownAs(collationConnection, err.Error())
	}
	results, isKnown := s.settings[characterSetResults].(knownSetting)
	if !isKnown {
		return unknownAs(characterSetResults, reasonOf(s.settings[characterSetResults]))
	}
	if _, null := results.Value.(NullSetting); null {
		return newTextColumns(connection, None[textCollation]()), None[UnknownSetting]()
	}
	resultsName, _ := knownText(results)
	if connectionSet, err := collationCharacterSet(connectionName); err == nil && connectionSet == resultsName {
		return newTextColumns(connection, Some(connection)), None[UnknownSetting]()
	}
	collation, ok := s.defaults.rules().compiledCollation(resultsName)
	if !ok {
		return unknownAs(characterSetResults, "the character set's collation is unknown")
	}
	encoded, err := collationOf(collation)
	if err != nil {
		return unknownAs(characterSetResults, err.Error())
	}
	return newTextColumns(connection, Some(encoded)), None[UnknownSetting]()
}

// assignment is an evaluated assignment of a SET statement, which assigns nothing until applied.
type assignment struct {
	apply func()
	// autocommit is the value it gives autocommit, if it sets it.
	autocommit Option[settingState]
	// oneShot is whether it sets a characteristic of the next transaction only.
	oneShot bool
}

// assignments evaluates a SET statement's assignments. MySQL evaluates every value before it assigns any,
// so no value sees another assignment of the same statement.
func (s *Session) assignments(sql string, statement *ast.SetStmt) []assignment {
	oneShot, scoped := oneShots(sql, len(statement.Variables))
	assignments := make([]assignment, 0, len(statement.Variables))
	for index, variable := range statement.Variables {
		assignments = append(assignments, s.assignment(variable, scoped && oneShot[index], scoped))
	}
	return assignments
}

// assignment evaluates one assignment. Whether a transaction characteristic is the session's or the next
// transaction's depends on how it is written, so one whose scope is not known becomes unknown in both.
func (s *Session) assignment(variable *ast.VariableAssignment, oneShot, scoped bool) assignment {
	switch {
	case variable.Name == ast.SetNames:
		characterSet := s.characterSetOf(variable.Value)
		return assignment{apply: func() { s.setNames(variable, characterSet) }}
	case variable.Name == ast.SetCharset:
		characterSet := s.characterSetOf(variable.Value)
		return assignment{apply: func() { s.setCharacterSet(characterSet) }}
	case !variable.IsSystem:
		name := strings.ToLower(variable.Name)
		value := s.evaluated(variable.Value)
		return assignment{apply: func() { s.variables[name] = value }}
	}
	name := s.defaults.rules().canonical(strings.ToLower(variable.Name))
	value := s.assigned(name, variable.Value)
	switch {
	case name != transactionIsolation && name != transactionReadOnly:
		evaluated := assignment{apply: func() { s.assign(name, value) }}
		if name == autocommit {
			evaluated.autocommit = Some(value)
		}
		return evaluated
	case !scoped:
		unscoped := unknown{Reason: "the scope of the assignment is not evaluated"}
		return assignment{apply: func() { s.settings[name], s.next[name] = unscoped, unscoped }}
	case oneShot:
		return assignment{oneShot: true, apply: func() { s.next[name] = value }}
	}
	// A session characteristic replaces one that the next transaction would have run with.
	return assignment{apply: func() {
		s.assign(name, value)
		delete(s.next, name)
	}}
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
		s.unanswered[name] = true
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

// knownFlag returns the value that a known boolean setting holds.
func knownFlag(state settingState) (value, ok bool) {
	known, isKnown := state.(knownSetting)
	if !isKnown {
		return false, false
	}
	flag, isFlag := known.Value.(Flag)
	return bool(flag), isFlag
}

// reasonOf returns why a setting is not known.
func reasonOf(state settingState) string {
	if state, isUnknown := state.(unknown); isUnknown {
		return state.Reason
	}
	return "the value is not evaluated"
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
