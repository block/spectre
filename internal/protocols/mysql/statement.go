package mysql

import (
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// statementKind is what a statement does to its connection. It is the one place that decides
// which statements are paired, and so which need a request ID.
type statementKind int

const (
	// dataStatement reads or changes the database, and is always paired.
	dataStatement statementKind = iota
	// sessionSetting changes the session's settings, variables or default database, and is never paired.
	sessionSetting
	// settingsRead only reads settings, which each client stack reads its own way, so it is never paired.
	settingsRead
	// transactionBegin starts a transaction, which client stacks start in different ways, so it is never paired.
	transactionBegin
	// transactionEnd commits or rolls back, and is paired when it ends a transaction of a request. Drivers end
	// transactions themselves, so one that ends a transaction in which no statement named a request needs none.
	transactionEnd
	// savepointStatement sets, releases or rolls back to a savepoint, and is paired inside a transaction.
	savepointStatement
	// unsupportedStatement quarantines the candidate.
	unsupportedStatement
)

// classify returns what a command does to its connection, and why it is unsupported if it is.
func classify(command normaliser.Command) (kind statementKind, unsupported string) {
	switch command := command.(type) {
	case normaliser.UseDatabase:
		return sessionSetting, ""
	case normaliser.UnparsedQuery:
		return dataStatement, ""
	case normaliser.Query:
		return classifyStatement(command.Statement)
	}
	return dataStatement, ""
}

func classifyStatement(statement ast.StmtNode) (kind statementKind, unsupported string) {
	switch statement := statement.(type) {
	case *ast.UseStmt:
		return sessionSetting, ""
	case *ast.SetStmt:
		for _, variable := range statement.Variables {
			// A global setting changes the server, not the session, so it is paired as any other change.
			if variable.IsGlobal || variable.IsInstance {
				return dataStatement, ""
			}
		}
		return sessionSetting, ""
	case *ast.SelectStmt:
		if readsSettings(statement) {
			return settingsRead, ""
		}
	case *ast.ShowStmt:
		if statement.Tp == ast.ShowVariables {
			return unsupportedStatement, "SHOW VARIABLES is not supported"
		}
	case *ast.BeginStmt:
		return transactionBegin, ""
	case *ast.CommitStmt:
		if statement.CompletionType != ast.CompletionTypeDefault {
			return unsupportedStatement, "COMMIT AND CHAIN and COMMIT RELEASE are not supported"
		}
		return transactionEnd, ""
	case *ast.RollbackStmt:
		switch {
		case statement.CompletionType != ast.CompletionTypeDefault:
			return unsupportedStatement, "ROLLBACK AND CHAIN and ROLLBACK RELEASE are not supported"
		case statement.SavepointName != "":
			return savepointStatement, ""
		}
		return transactionEnd, ""
	case *ast.SavepointStmt, *ast.ReleaseSavepointStmt:
		return savepointStatement, ""
	case *ast.PrepareStmt, *ast.ExecuteStmt, *ast.DeallocateStmt:
		return unsupportedStatement, "prepared statements are not supported"
	}
	return dataStatement, ""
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

// paired reports whether a statement of a kind is paired, given whether it runs inside a transaction
// and the request it belongs to.
func paired(kind statementKind, inside bool, requestID Option[engine.RequestID]) bool {
	switch kind {
	case dataStatement:
		return true
	case transactionEnd:
		return inside && requestID.Ok()
	case savepointStatement:
		return inside
	case sessionSetting, settingsRead, transactionBegin, unsupportedStatement:
	}
	return false
}
