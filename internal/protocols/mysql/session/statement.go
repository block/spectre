package session

import (
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Kind is what a statement does to its connection. It is the one place that decides
// which statements are paired, and so which need a request ID.
type Kind int

const (
	// Data reads or changes the database, and is always paired.
	Data Kind = iota
	// Setting changes the session's settings, variables or default database. It is paired only as the
	// commit of a transaction that turning autocommit on ends.
	Setting
	// SettingsRead only reads settings, which each client stack reads its own way, so it is never paired.
	SettingsRead
	// Begin starts a transaction, which client stacks start in different ways. It is paired only as the
	// commit of a transaction that it ends.
	Begin
	// End commits or rolls back, and is paired by its outcome when it ends a transaction.
	End
	// Savepoint sets, releases or rolls back to a savepoint, and is paired by the savepoint's depth.
	Savepoint
	// Unsupported changes the session in ways the proxy cannot follow, so it quarantines the candidate
	// whichever side sends it.
	Unsupported
	// Unanswerable changes nothing, but the proxy cannot answer it for the candidate. The candidate's is
	// refused and quarantines it. The reference's is only forwarded, as a settings read is, and is never paired.
	Unanswerable
)

// classified is what a statement does to its connection, before the session's state is known.
type classified struct {
	kind Kind
	// unsupported is why the proxy cannot follow an Unsupported statement, or answer an Unanswerable one.
	unsupported string
	control     Option[control]
	// changesDefaults is whether it may change the defaults that the server gives new sessions.
	changesDefaults bool
}

// classify returns what a command does to its connection.
func classify(command normaliser.Command) classified {
	switch command := command.(type) {
	case normaliser.UseDatabase:
		return classified{kind: Setting}
	case normaliser.UnparsedQuery:
		// Without a tree, the session cannot tell what the statement does, and it has no digest to pair by.
		return classified{kind: Unsupported, unsupported: "the statement is not read: " + command.Reason}
	case normaliser.Query:
		if command.Ambiguous {
			// What it does depends on the SQL mode, so the session cannot tell whether it is a setting or a read.
			return classified{kind: Unsupported, unsupported: "the statement reads differently under SQL modes, and sql_mode is unknown"}
		}
		if newVariableAssignments().foundIn(command.Statement) {
			return classified{kind: Unsupported, unsupported: variablesAssigned}
		}
		sorted := classifyStatement(command.Statement)
		if sorted.kind == SettingsRead && hinted(command.Statement) {
			// A hint such as SET_VAR changes settings for the statement alone, which the session does not follow.
			return classified{kind: Unanswerable, unsupported: "settings reads with optimiser hints are not supported"}
		}
		return sorted
	}
	return classified{kind: Data}
}

// outlivesSession reports whether an assignment changes the server's settings rather than the session's.
func outlivesSession(variable *ast.VariableAssignment) bool {
	return variable.IsGlobal || variable.IsInstance || variable.IsPersist || variable.IsPersistOnly
}

func classifyStatement(node ast.StmtNode) classified {
	switch statement := node.(type) {
	case *ast.UseStmt:
		return classified{kind: Setting}
	case *ast.SetStmt:
		for _, variable := range statement.Variables {
			// A service's own account rarely may change the server's settings, and the proxy cannot follow the
			// session assignments beside a global one, as a GLOBAL keyword covers later unscoped assignments.
			if outlivesSession(variable) {
				return classified{kind: Unsupported, unsupported: "SET GLOBAL is not supported", changesDefaults: true}
			}
		}
		return classified{kind: Setting}
	case *ast.CreateDatabaseStmt, *ast.AlterDatabaseStmt, *ast.DropDatabaseStmt:
		// A database's character set is a default of the sessions that select it.
		return classified{kind: Unsupported, unsupported: administrative, changesDefaults: true}
	case *ast.LockTablesStmt, *ast.UnlockTablesStmt:
		// The parser counts them as DDL, but they need no administrative privilege, and the server's status flags
		// report the transactions they end.
		return classified{kind: Data}
	case ast.DDLNode, *ast.GrantStmt, *ast.GrantRoleStmt, *ast.GrantProxyStmt, *ast.RevokeStmt, *ast.RevokeRoleStmt,
		*ast.CreateUserStmt, *ast.AlterUserStmt, *ast.DropUserStmt, *ast.RenameUserStmt, *ast.SetPwdStmt,
		*ast.SetDefaultRoleStmt, *ast.FlushStmt, *ast.ShutdownStmt, *ast.RestartStmt, *ast.AlterInstanceStmt, *ast.BinlogStmt:
		return classified{kind: Unsupported, unsupported: administrative}
	case *ast.SelectStmt:
		if readsSettings(statement) {
			return classified{kind: SettingsRead}
		}
	case *ast.ShowStmt:
		if statement.Tp == ast.ShowVariables {
			return classified{kind: Unanswerable, unsupported: "SHOW VARIABLES is not supported"}
		}
	case *ast.BeginStmt, *ast.CommitStmt, *ast.RollbackStmt, *ast.SavepointStmt, *ast.ReleaseSavepointStmt:
		if read, ok := controlOf(statement); ok {
			return controlled(read)
		}
		return classified{kind: Unsupported, unsupported: "the transaction statement is not supported"}
	case *ast.PrepareStmt, *ast.ExecuteStmt, *ast.DeallocateStmt:
		return classified{kind: Unsupported, unsupported: "prepared statements are not supported"}
	}
	return classified{kind: Data}
}

// controlled classifies a transaction statement.
func controlled(read control) classified {
	switch read := read.(type) {
	case begin:
		return classified{kind: Begin, control: Some[control](read)}
	case end:
		if read.Chained {
			return classified{kind: Unsupported, unsupported: "AND CHAIN and RELEASE are not supported"}
		}
		return classified{kind: End, control: Some[control](read)}
	case savepointControl:
		return classified{kind: Savepoint, control: Some[control](read)}
	}
	return classified{kind: Data}
}

// touchesTables reports whether a data statement may read or change a table, and so start a transaction
// when autocommit is off. The server's status flags catch statements it misjudges.
func touchesTables(command normaliser.Command) bool {
	query, ok := command.(normaliser.Query)
	if !ok {
		return true
	}
	switch statement := query.Statement.(type) {
	case *ast.SelectStmt:
		return statement.From != nil
	case *ast.SetStmt, *ast.ShowStmt, *ast.DoStmt:
		return false
	}
	return true
}

// administrative is why DDL and statements that need administrative privileges are unsupported. A service's own
// account rarely may run them, and they change what the session follows, such as by committing.
const administrative = "DDL and administrative statements are not supported"

// variablesAssigned is why a statement that assigns user variables other than as SET does is unsupported. The
// proxy cannot evaluate what it assigns, and would otherwise compare later statements under stale values.
const variablesAssigned = "assignments to user variables outside SET are not supported"

// variableAssignments finds whether a statement assigns a user variable with := or INTO, or passes one to a
// procedure, whose OUT parameters assign it.
type variableAssignments struct {
	found bool
}

func newVariableAssignments() *variableAssignments {
	return &variableAssignments{}
}

// foundIn reports whether a statement assigns a user variable.
func (v *variableAssignments) foundIn(statement ast.StmtNode) bool {
	statement.Accept(v)
	return v.found
}

func (v *variableAssignments) Enter(node ast.Node) (ast.Node, bool) {
	switch node := node.(type) {
	case *ast.VariableExpr:
		v.found = v.found || !node.IsSystem && node.Value != nil
	case *ast.SelectIntoOption:
		v.found = v.found || node.Tp == ast.SelectIntoVars
	case *ast.CallStmt:
		v.found = v.found || passesUserVariable(node)
	}
	return node, v.found
}

func passesUserVariable(call *ast.CallStmt) bool {
	for _, argument := range call.Procedure.Args {
		if variable, isVariable := argument.(*ast.VariableExpr); isVariable && !variable.IsSystem {
			return true
		}
	}
	return false
}

func (v *variableAssignments) Leave(node ast.Node) (ast.Node, bool) {
	return node, true
}

// hinted reports whether a SELECT carries optimiser hints, including those the parser could not read.
func hinted(statement ast.StmtNode) bool {
	selection, isSelect := statement.(*ast.SelectStmt)
	return isSelect && len(selection.TableHints) > 0
}

// readsSettings reports whether a SELECT reads only system variables and constants that the session can
// answer, from no table, such as a pool's SELECT 1.
func readsSettings(selection *ast.SelectStmt) (reads bool) {
	if selection.From != nil || selection.Where != nil || selection.GroupBy != nil || selection.Having != nil ||
		selection.OrderBy != nil || selection.Limit != nil || selection.LockInfo != nil || selection.SelectIntoOpt != nil ||
		selection.With != nil || selection.Kind != ast.SelectStmtKindSelect || selection.Fields == nil {
		return false
	}
	for _, field := range selection.Fields.Fields {
		switch expression := field.Expr.(type) {
		case *ast.VariableExpr:
			if !expression.IsSystem || expression.Value != nil {
				return false
			}
		case *test_driver.ValueExpr:
			if !answersConstant(expression) {
				return false
			}
		default:
			return false
		}
	}
	return true
}
