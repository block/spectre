package session

import (
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Kind is what a statement does to its connection. It is the one place that decides
// which statements are paired, and so which need a request ID.
type Kind int

const (
	// Data reads or changes the database, and is always paired.
	Data Kind = iota
	// Setting changes the session's settings, variables or default database, and is never paired.
	Setting
	// SettingsRead only reads settings, which each client stack reads its own way, so it is never paired.
	SettingsRead
	// Begin starts a transaction, which client stacks start in different ways, so it is never paired.
	Begin
	// End commits or rolls back, and is paired when it ends a transaction of a request. Drivers end
	// transactions themselves, so one that ends a transaction in which no statement named a request needs none.
	End
	// Savepoint sets, releases or rolls back to a savepoint, and is paired inside a transaction.
	Savepoint
	// Unsupported quarantines the candidate.
	Unsupported
)

// classify returns what a command does to its connection, and why it is unsupported if it is.
func classify(command normaliser.Command) (kind Kind, unsupported string) {
	switch command := command.(type) {
	case normaliser.UseDatabase:
		return Setting, ""
	case normaliser.UnparsedQuery:
		return Data, ""
	case normaliser.Query:
		return classifyStatement(command.Statement)
	}
	return Data, ""
}

func classifyStatement(statement ast.StmtNode) (kind Kind, unsupported string) {
	switch statement := statement.(type) {
	case *ast.UseStmt:
		return Setting, ""
	case *ast.SetStmt:
		for _, variable := range statement.Variables {
			// A global setting changes the server, not the session, so it is paired as any other change.
			if variable.IsGlobal || variable.IsInstance {
				return Data, ""
			}
		}
		return Setting, ""
	case *ast.SelectStmt:
		if readsSettings(statement) {
			return SettingsRead, ""
		}
	case *ast.ShowStmt:
		if statement.Tp == ast.ShowVariables {
			return Unsupported, "SHOW VARIABLES is not supported"
		}
	case *ast.BeginStmt:
		return Begin, ""
	case *ast.CommitStmt:
		if statement.CompletionType != ast.CompletionTypeDefault {
			return Unsupported, "COMMIT AND CHAIN and COMMIT RELEASE are not supported"
		}
		return End, ""
	case *ast.RollbackStmt:
		switch {
		case statement.CompletionType != ast.CompletionTypeDefault:
			return Unsupported, "ROLLBACK AND CHAIN and ROLLBACK RELEASE are not supported"
		case statement.SavepointName != "":
			return Savepoint, ""
		}
		return End, ""
	case *ast.SavepointStmt, *ast.ReleaseSavepointStmt:
		return Savepoint, ""
	case *ast.PrepareStmt, *ast.ExecuteStmt, *ast.DeallocateStmt:
		return Unsupported, "prepared statements are not supported"
	}
	return Data, ""
}

// readsSettings reports whether a SELECT reads only system variables and constants, from no table,
// such as a pool's SELECT 1.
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
		default:
			return false
		}
	}
	return true
}

// Paired reports whether a statement of the kind is paired, given whether it runs inside a transaction
// and the request it belongs to.
func (k Kind) Paired(inside bool, requestID Option[engine.RequestID]) bool {
	switch k {
	case Data:
		return true
	case End:
		return inside && requestID.Ok()
	case Savepoint:
		return inside
	case Setting, SettingsRead, Begin, Unsupported:
	}
	return false
}
