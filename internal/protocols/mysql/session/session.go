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
	session.useHandshake()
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
	// Unsupported is why the proxy cannot follow an Unsupported statement, or answer an Unanswerable one.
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
	// ChangesDefaults is whether it may change the defaults that the server gives new sessions.
	ChangesDefaults bool
}

// Paired reports whether a statement is paired, given the request it belongs to. Drivers end transactions
// themselves, so an end of a transaction in which no statement named a request is not paired.
func (s Statement) Paired(requestID Option[engine.RequestID]) bool {
	switch {
	case s.Kind == Unsupported || s.Kind == Unanswerable || s.Fails.Ok():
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

// Reset returns the session to the server's defaults, as the reset connection command does: it rolls back any
// open transaction, keeps the default database, and takes the server's global character sets, not the handshake's.
func (s *Session) Reset() {
	s.settings = s.defaults.fresh()
	s.variables = map[string]variableState{}
	s.next = map[string]settingState{}
	s.unanswered = map[string]bool{}
	s.open = None[*transaction]()
}

// useHandshake gives the session the character set and collation that the connection's handshake named.
func (s *Session) useHandshake() {
	name, collation, known := s.defaults.characterSets().collationNamed(uint16(s.collation))
	for _, setting := range s.defaults.rules().handshakeSettings() {
		switch {
		case !known:
			s.settings[setting] = unknown{Reason: "the handshake's collation is unknown"}
		case setting == collationConnection:
			s.settings[setting] = knownSetting{Value: Text(name)}
		default:
			s.settings[setting] = knownSetting{Value: Text(collation.CharacterSet)}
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
// unknown, it is normaliser.UnknownMode.
func (s *Session) ParserMode() parsermysql.SQLMode {
	mode := parsermysql.SQLMode(parsermysql.ModeNone)
	setting, known := s.settings[sqlMode].(knownSetting)
	if !known {
		return normaliser.UnknownMode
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
	statement := Statement{Kind: sorted.kind, Unsupported: sorted.unsupported, ChangesDefaults: sorted.changesDefaults}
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
	case Unsupported, Unanswerable:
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

// useDatabase selects the default database, whose character set and collation replace any that the connection set.
func (s *Session) useDatabase(database string) {
	s.database = Some(database)
	delete(s.unanswered, databaseCharacterSet)
	delete(s.unanswered, databaseCollation)
}

// prepareSetting evaluates a SET statement. Turning autocommit on commits an open transaction that autocommit
// being off started.
func (s *Session) prepareSetting(command normaliser.Command, statement Statement) prepared {
	nothing := prepared{statement: statement, apply: func() {}}
	if use, isUse := command.(normaliser.UseDatabase); isUse {
		return prepared{statement: statement, apply: func() { s.useDatabase(use.Name) }}
	}
	query, isQuery := command.(normaliser.Query)
	if !isQuery {
		return nothing
	}
	if use, isUse := query.Statement.(*ast.UseStmt); isUse {
		return prepared{statement: statement, apply: func() { s.useDatabase(use.DBName) }}
	}
	set, isSet := query.Statement.(*ast.SetStmt)
	if !isSet {
		return nothing
	}
	words := statementWords(query.SQL)
	setsTransaction := setsTransaction(words)
	if missing, ok := s.missingSetting(set, setsTransaction).Get(); ok {
		statement.Fails = Some(unknownSettingError(missing))
		nothing.statement = statement
		return nothing
	}
	assignments := s.assignments(words, set, setsTransaction)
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
		// The server takes a consistent snapshot only under REPEATABLE READ, and ignores the request otherwise.
		context.Characteristics.ConsistentSnapshot = context.Characteristics.ConsistentSnapshot && context.Characteristics.Isolation == RepeatableRead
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
			variable, fails, unknownSetting := s.answerSetting(expression, writtenName(field, expression.Name), columns)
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
		if reason, answers := answersText(column.Name, value); !answers && !unknown.Ok() {
			unknown = Some(UnknownSetting{Name: column.Name, Reason: reason})
		}
		answer.Columns, answer.Rows[0] = append(answer.Columns, column), append(answer.Rows[0], value)
	}
	if !unknown.Ok() {
		answer, unknown = s.limited(answer)
	}
	if unknown.Ok() {
		statement.Unknown = unknown
	} else {
		statement.Answer = Some(answer)
	}
	nothing.statement = statement
	return nothing
}

// limited applies sql_select_limit to a settings read's row, which the server limits as it does any SELECT's.
func (s *Session) limited(answer normaliser.Rows) (normaliser.Rows, Option[UnknownSetting]) {
	state := s.setting(sqlSelectLimit)
	limit, known := knownInteger(state)
	if !known {
		return answer, Some(UnknownSetting{Name: sqlSelectLimit, Reason: reasonOf(state)})
	}
	if limit == 0 {
		answer.Rows = nil
	}
	return answer, None[UnknownSetting]()
}

// answerSetting returns the column and value that a read of a setting gives, or the error that the server gives
// it, which names it as written, or why the session cannot give it back.
func (s *Session) answerSetting(expression *ast.VariableExpr, written string, columns textColumns,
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
	case !has && !isSettingName(name):
		return unknownAs("a component's settings are not read")
	case !has:
		return Variable{}, Some(unknownSettingError(written)), None[UnknownSetting]()
	case expression.IsGlobal:
		return unknownAs("global values are not read")
	}
	value, err := s.settingText(name, variable.Value)
	if err != nil {
		return unknownAs(err.Error())
	}
	variable.Value = value
	if variable.Column.Charset != binaryCollation {
		_, read, known := s.defaults.characterSets().collationNamed(variable.Column.Charset)
		if !known || read.Width == 0 {
			return unknownAs("the collation it is read in is unknown")
		}
		variable.Column.Charset, variable.Column.Length = columns.setting(variable.Column.Length / read.Width)
	}
	return variable, None[normaliser.Error](), None[UnknownSetting]()
}

// settingText returns the session's value of a setting as a read gives it, given the server's default.
// Errors never quote the value.
func (s *Session) settingText(name string, server Option[string]) (Option[string], error) {
	switch {
	case s.defaults.rules().isVolatile(name):
		return None[string](), errors.New("its value depends on the statements run or the time")
	case s.unanswered[name]:
		return None[string](), errors.New("the value it was set to is not evaluated")
	case name == databaseCharacterSet || name == databaseCollation:
		text, err := s.databaseText(name)
		return Some(text), err
	}
	state, followed := s.settings[name]
	if !followed {
		return server, nil
	}
	switch state := state.(type) {
	case knownSetting:
		value, err := s.readable(name, state.Value)
		if err != nil {
			return None[string](), err
		}
		return value.Text(), nil
	case unknown:
		return None[string](), errors.New(state.Reason)
	}
	return server, nil
}

// readable returns what a read of a setting gives. The server gives a named time zone as it was spelt when the
// server first loaded it, which is known only for the default zone, as SHOW VARIABLES spells it.
func (s *Session) readable(name string, value SettingValue) (Value, error) {
	zone, named := value.(NamedTimeZone)
	if !named {
		return value.Read(), nil
	}
	if fresh, ok := s.defaults.value(name); ok {
		if known, isKnown := fresh.(knownSetting); isKnown {
			if spelt, isNamed := known.Value.(NamedTimeZone); isNamed && strings.EqualFold(string(spelt), string(zone)) {
				return spelt.Read(), nil
			}
		}
	}
	return nil, errors.New("the server spells a named time zone as it first loaded it")
}

// databaseText returns the default database's character set or collation, or the server's without one.
func (s *Session) databaseText(name string) (string, error) {
	database, selected := s.database.Get()
	if !selected {
		// The server's as the connection started, which a later SET character_set_server does not change.
		server := characterSetServer
		if name == databaseCollation {
			server = collationServer
		}
		value, _ := s.defaults.value(server)
		text, known := knownText(value)
		if !known {
			return "", errors.New("the server's character set is not known")
		}
		return text, nil
	}
	schema, known := s.defaults.schema(database)
	switch {
	case !known:
		return "", errors.New("the default database's character set is not known")
	case name == databaseCollation:
		return schema.Collation, nil
	}
	return schema.CharacterSet, nil
}

// textColumns returns how the connection's results describe text. Text is sent in the results' character
// set, in the connection's collation if it is of that set, and otherwise in the set's own default.
func (s *Session) textColumns() (textColumns, Option[UnknownSetting]) {
	unknownAs := func(name, reason string) (textColumns, Option[UnknownSetting]) {
		return newTextColumns(textCollation{}, textCollation{}, None[textCollation]()), Some(UnknownSetting{Name: name, Reason: reason})
	}
	characterSets := s.defaults.characterSets()
	settings, err := characterSets.text(settingsCollation)
	if err != nil {
		return unknownAs(characterSetResults, "the collation of settings is unknown")
	}
	connectionName, known := knownText(s.settings[collationConnection])
	if !known {
		return unknownAs(collationConnection, reasonOf(s.settings[collationConnection]))
	}
	connection, err := characterSets.text(connectionName)
	if err != nil {
		return unknownAs(collationConnection, err.Error())
	}
	results, isKnown := s.settings[characterSetResults].(knownSetting)
	if !isKnown {
		return unknownAs(characterSetResults, reasonOf(s.settings[characterSetResults]))
	}
	named, _ := characterSets.collation(connectionName)
	if _, null := results.Value.(NullSetting); null {
		if isWide(named.CharacterSet) {
			return unknownAs(collationConnection, "answers are not given in the connection's character set")
		}
		return newTextColumns(connection, settings, None[textCollation]()), None[UnknownSetting]()
	}
	resultsName, _ := knownText(results)
	if isWide(resultsName) {
		return unknownAs(characterSetResults, "answers are not given in the results' character set")
	}
	if named.CharacterSet == resultsName {
		return newTextColumns(connection, settings, Some(connection)), None[UnknownSetting]()
	}
	collation, ok := characterSets.characterSetCollation(resultsName)
	if !ok {
		return unknownAs(characterSetResults, "the character set's collation is unknown")
	}
	encoded, err := characterSets.text(collation)
	if err != nil {
		return unknownAs(characterSetResults, err.Error())
	}
	return newTextColumns(connection, settings, Some(encoded)), None[UnknownSetting]()
}

// assignment is an evaluated assignment of a SET statement, which assigns nothing until applied.
type assignment struct {
	apply func()
	// autocommit is the value it gives autocommit, if it sets it.
	autocommit Option[settingState]
	// oneShot is whether it sets a characteristic of the next transaction only.
	oneShot bool
}

// missingSetting returns the first setting, as written, that a SET assigns and the server lacks, which fails
// the whole statement. SET TRANSACTION's names are the parser's, so they are never missing.
func (s *Session) missingSetting(statement *ast.SetStmt, transaction bool) Option[string] {
	if _, unread := s.defaults.unknownReads().Get(); unread || transaction {
		return None[string]()
	}
	for _, variable := range statement.Variables {
		if !variable.IsSystem || variable.Name == ast.SetNames || variable.Name == ast.SetCharset {
			continue
		}
		// Defaults leave out components' settings, whose names have a dot.
		name := strings.ToLower(variable.Name)
		if _, has := s.defaults.variable(name); !has && isSettingName(name) {
			return Some(variable.Name)
		}
	}
	return None[string]()
}

// assignments evaluates a SET statement's assignments. MySQL evaluates every value before it assigns any,
// so no value sees another assignment of the same statement.
func (s *Session) assignments(words []string, statement *ast.SetStmt, transaction bool) []assignment {
	oneShot, scoped := oneShots(words, len(statement.Variables))
	assignments := make([]assignment, 0, len(statement.Variables))
	for index, variable := range statement.Variables {
		assignments = append(assignments, s.assignment(variable, scoped && oneShot[index], scoped, transaction))
	}
	return assignments
}

// assignment evaluates one assignment. Whether a transaction characteristic is the session's or the next
// transaction's depends on how it is written, so one whose scope is not known becomes unknown in both.
func (s *Session) assignment(variable *ast.VariableAssignment, oneShot, scoped, transaction bool) assignment {
	switch {
	case variable.Name == ast.SetNames:
		characterSet := s.characterSetOf(variable.Value)
		return assignment{apply: func() { s.setNames(variable, characterSet) }}
	case variable.Name == ast.SetCharset:
		characterSet := s.characterSetOf(variable.Value)
		connection, collation := s.databaseSetting(databaseCharacterSet), s.databaseSetting(databaseCollation)
		return assignment{apply: func() { s.setCharacterSet(characterSet, connection, collation) }}
	case !variable.IsSystem:
		name := strings.ToLower(variable.Name)
		value := s.evaluated(variable.Value)
		return assignment{apply: func() { s.variables[name] = value }}
	}
	name := strings.ToLower(variable.Name)
	if transaction {
		name = s.defaults.rules().canonical(name)
	}
	if s.defaults.rules().isVolatile(name) {
		_, resets := variable.Value.(*ast.DefaultExpr)
		return assignment{apply: func() { s.pin(name, resets) }}
	}
	value := s.assigned(name, variable.Value)
	if transaction && name == transactionReadOnly {
		value = s.parsedReadOnly(variable.Value)
	}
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

// parsedReadOnly returns the value that SET TRANSACTION READ ONLY or READ WRITE gives transaction_read_only.
// The parser writes them as the strings 1 and 0, which a client's SET of the setting could not use.
func (s *Session) parsedReadOnly(expression ast.ExprNode) settingState {
	value, err := s.evaluate(expression)
	if written, isString := value.(StringValue); err == nil && isString && (written.Value == "0" || written.Value == "1") {
		return knownSetting{Value: Flag(written.Value == "1")}
	}
	return unknown{Reason: "the transaction's access mode is not evaluated"}
}

// pin follows a SET of a setting such as timestamp or insert_id, whose value later statements use until it is
// set back to DEFAULT. The session does not follow the value, so statements under it are unknown.
func (s *Session) pin(name string, resets bool) {
	if resets {
		delete(s.settings, name)
		return
	}
	s.settings[name] = unknown{Reason: "statements use the value it was set to, which is not followed"}
}

// characterSetOf returns the character set that SET NAMES or SET CHARACTER SET names.
// DEFAULT names the global character_set_client, which the defaults hold.
func (s *Session) characterSetOf(expression ast.ExprNode) settingState {
	return s.assigned(characterSetClient, expression)
}

// assign sets a followed setting, and the setting that MySQL keeps in step with it.
func (s *Session) assign(name string, value settingState) {
	if !s.defaults.rules().followed(name) {
		s.unanswered[name] = true
		if name == databaseCharacterSet || name == databaseCollation {
			// The server sets the other of the two to match.
			s.unanswered[databaseCharacterSet], s.unanswered[databaseCollation] = true, true
		}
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
		s.settings[characterSetConnection] = s.collationCharset(value)
	case collationServer:
		s.settings[characterSetServer] = s.collationCharset(value)
	case maxJoinSize:
		s.settings[sqlBigSelects] = bigSelects(value)
	}
}

// bigSelects returns the value that a SET of max_join_size gives sql_big_selects: on only for the highest size.
func bigSelects(joinSize settingState) settingState {
	setting, known := joinSize.(knownSetting)
	size, isInteger := setting.Value.(Integer)
	if !known || !isInteger {
		return unknown{Reason: "max_join_size is unknown"}
	}
	return knownSetting{Value: Flag(size == math.MaxUint64)}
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
	if reason, has := s.hasCharacterSet(name, setting); !has {
		return unknown{Reason: reason}
	}
	return knownSetting{Value: setting}
}

// hasCharacterSet reports whether the server has the character set or collation that a setting of either
// names. The server rejects others.
func (s *Session) hasCharacterSet(name string, value SettingValue) (reason string, has bool) {
	how, _ := s.defaults.rules().rule(name)
	named, isText := value.(Text)
	switch {
	case !isText:
		return "", true
	case how.kind == characterSet:
		if _, found := s.defaults.characterSets().characterSetCollation(string(named)); !found {
			return "the server has no such character set", false
		}
		if name == characterSetClient && isWide(string(named)) {
			return "the server rejects the character set for clients", false
		}
	case how.kind == collation:
		if _, found := s.defaults.characterSets().collation(string(named)); !found {
			return "the server has no such collation", false
		}
	}
	return "", true
}

// setNames sets the character sets of the client, results and connection, and the connection's collation.
// A collation is always named, so it reads nothing that the statement assigns.
func (s *Session) setNames(assignment *ast.VariableAssignment, characterSet settingState) {
	collation := s.charsetCollation(characterSet)
	if assignment.ExtendValue != nil {
		collation = s.assigned(collationConnection, assignment.ExtendValue)
		named, _ := knownText(characterSet)
		if of, known := knownText(s.collationCharset(collation)); known && of != named {
			// The server rejects a collation of another character set.
			collation = unknown{Reason: "the collation is not of the character set"}
		}
	}
	for _, name := range []string{characterSetClient, characterSetResults, characterSetConnection} {
		s.settings[name] = characterSet
	}
	s.settings[collationConnection] = collation
}

// setCharacterSet sets the character sets of the client and results, and the connection's character set and
// collation to the default database's, as SET CHARACTER SET does.
func (s *Session) setCharacterSet(characterSet, connection, collation settingState) {
	s.settings[characterSetClient], s.settings[characterSetResults] = characterSet, characterSet
	s.settings[characterSetConnection], s.settings[collationConnection] = connection, collation
}

// databaseSetting returns the default database's character set or collation, or the server's without one.
func (s *Session) databaseSetting(name string) settingState {
	text, err := s.databaseText(name)
	if err != nil {
		return unknown{Reason: err.Error()}
	}
	return knownSetting{Value: Text(text)}
}

// charsetCollation returns the collation that a character set takes when none is named.
func (s *Session) charsetCollation(characterSet settingState) settingState {
	named, ok := knownText(characterSet)
	if !ok {
		return unknown{Reason: "the character set's collation is unknown"}
	}
	if named == "utf8mb4" {
		if utf8mb4, known := knownText(s.settings["default_collation_for_utf8mb4"]); known {
			return knownSetting{Value: Text(utf8mb4)}
		}
	}
	collation, ok := s.defaults.characterSets().characterSetCollation(named)
	if !ok {
		return unknown{Reason: "the character set's collation is unknown"}
	}
	return knownSetting{Value: Text(collation)}
}

// collationCharset returns the character set of a collation.
func (s *Session) collationCharset(collation settingState) settingState {
	named, ok := knownText(collation)
	if !ok {
		return unknown{Reason: "the collation's character set is unknown"}
	}
	read, ok := s.defaults.characterSets().collation(named)
	if !ok {
		return unknown{Reason: "the collation is unknown"}
	}
	return knownSetting{Value: Text(read.CharacterSet)}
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

// knownInteger returns the value that a known integer setting holds.
func knownInteger(state settingState) (value uint64, ok bool) {
	known, isKnown := state.(knownSetting)
	if !isKnown {
		return 0, false
	}
	integer, isInteger := known.Value.(Integer)
	return uint64(integer), isInteger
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
		return s.literal(expression)
	case *ast.ColumnNameExpr:
		// A bare word is a string, as in SET time_zone = SYSTEM.
		if expression.Name.Schema.L == "" && expression.Name.Table.L == "" {
			return s.connectionString(expression.Name.Name.O)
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
			value, _, err := s.concatenated(expression.Args)
			return value, err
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
	return nil, errors.Errorf("@%s is unset: %s", name, stringNull)
}

// stringNull is why a NULL that MySQL types as a string is not evaluated. Unlike the NULL literal, it has a
// collation, which decides how functions such as COALESCE compare it, and which the session does not follow.
const stringNull = "a NULL string's collation is not followed"

func (s *Session) readSetting(name string) (Value, error) {
	switch state := s.settings[name].(type) {
	case knownSetting:
		if _, null := state.Value.(NullSetting); null {
			return nil, errors.Errorf("@@%s is NULL: %s", name, stringNull)
		}
		value, err := s.readable(name, state.Value)
		if err != nil {
			return nil, errors.Errorf("@@%s is unknown: %s", name, err)
		}
		return value, nil
	case unknown:
		return nil, errors.Errorf("@@%s is unknown: %s", name, state.Reason)
	case nil:
	}
	return nil, errors.Errorf("@@%s is not followed", name)
}

// derivation is how strongly a string's collation holds where strings of different collations meet, as MySQL
// ranks it. The lowest wins.
type derivation int

const (
	implicitDerivation derivation = iota
	systemDerivation
	coercibleDerivation
)

// concatenated joins its arguments' text. It takes the collation of its strings
// that hold theirs most strongly; MySQL also settles ties between collations, which the session does not follow.
func (s *Session) concatenated(arguments []ast.ExprNode) (Value, derivation, error) {
	var joined strings.Builder
	collation, strongest := None[string](), coercibleDerivation
	for _, argument := range arguments {
		value, derived, err := s.derived(argument)
		if err != nil {
			return nil, 0, err
		}
		part, ok := value.Text().Get()
		if !ok {
			return nil, 0, errors.Errorf("CONCAT is NULL: %s", stringNull)
		}
		joined.WriteString(part)
		text, isString := value.(StringValue)
		if !isString {
			continue
		}
		earlier, given := collation.Get()
		switch {
		case !given || derived < strongest:
			collation, strongest = Some(text.Collation), derived
		case derived == strongest && earlier != text.Collation:
			return nil, 0, errors.New("CONCAT of strings in different collations is not evaluated")
		}
	}
	if given, ok := collation.Get(); ok {
		return StringValue{Value: joined.String(), Collation: given}, strongest, nil
	}
	value, err := s.connectionString(joined.String())
	return value, coercibleDerivation, err
}

// derived evaluates an argument of CONCAT, with how strongly a string's collation holds. A user variable holds
// its string's most strongly, then a setting, then a literal or another CONCAT of those.
func (s *Session) derived(expression ast.ExprNode) (Value, derivation, error) {
	switch expression := expression.(type) {
	case *ast.ParenthesesExpr:
		return s.derived(expression.Expr)
	case *ast.FuncCallExpr:
		if expression.FnName.L == ast.Concat {
			return s.concatenated(expression.Args)
		}
	case *ast.VariableExpr:
		value, err := s.read(expression)
		if expression.IsSystem {
			return value, systemDerivation, err
		}
		return value, implicitDerivation, err
	}
	value, err := s.evaluate(expression)
	return value, coercibleDerivation, err
}

// connectionString returns text in the connection's collation, as MySQL gives a literal or a number's text.
func (s *Session) connectionString(text string) (Value, error) {
	collation, known := knownText(s.settings[collationConnection])
	if !known {
		return nil, errors.Errorf("collation_connection is unknown: %s", reasonOf(s.settings[collationConnection]))
	}
	return StringValue{Value: text, Collation: collation}, nil
}

// literal returns a literal's value, typed as MySQL types it. A string with a character set introducer, such
// as _latin1'x', is in that set's default collation.
func (s *Session) literal(expression *test_driver.ValueExpr) (Value, error) {
	switch value := expression.GetValue().(type) {
	case nil:
		return NullValue{}, nil
	case int64:
		return SignedValue(value), nil
	case uint64:
		return UnsignedValue(value), nil
	case string:
		if expression.Type.GetFlag()&parsermysql.UnderScoreCharsetFlag == 0 {
			return s.connectionString(value)
		}
		collation, known := s.defaults.characterSets().characterSetCollation(writtenCharacterSet(expression.Type.GetCharset()))
		if !known {
			return nil, errors.New("the literal's character set is unknown")
		}
		return StringValue{Value: value, Collation: collation}, nil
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
