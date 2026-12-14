package session

import (
	"slices"
	"strings"

	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/pingcap/tidb/pkg/parser/ast"
)

// Transaction counts a connection's transactions, so a statement's is told apart from the others'.
type Transaction uint64

// Isolation is a transaction isolation level, as @@transaction_isolation reads it.
type Isolation string

// The isolation levels.
const (
	ReadUncommitted Isolation = "READ-UNCOMMITTED"
	ReadCommitted   Isolation = "READ-COMMITTED"
	RepeatableRead  Isolation = "REPEATABLE-READ"
	Serializable    Isolation = "SERIALIZABLE"
)

// Characteristics are what a transaction runs with. Its JSON is a spectre.mysql.Characteristics.
type Characteristics struct { //nolint:singleusestruct // Scripts normalise it as its own type, spectre.mysql.Characteristics.
	Isolation          Isolation `json:"isolation"`
	ReadOnly           bool      `json:"readOnly"`
	ConsistentSnapshot bool      `json:"consistentSnapshot"`
}

// Outcome is how a statement ends the transaction it runs in.
type Outcome string

const (
	// Commit is a COMMIT, or a statement that commits implicitly, such as BEGIN.
	Commit Outcome = "commit"
	// Rollback is a ROLLBACK.
	Rollback Outcome = "rollback"
)

// SavepointAction is what a savepoint statement does to the savepoint it names.
type SavepointAction int

const (
	// SetSavepoint is SAVEPOINT.
	SetSavepoint SavepointAction = iota
	// ReleaseSavepoint is RELEASE SAVEPOINT.
	ReleaseSavepoint
	// RollbackToSavepoint is ROLLBACK TO SAVEPOINT.
	RollbackToSavepoint
)

// SavepointChange is what a savepoint statement does, and the depth of the savepoint it names in its
// transaction, counted from 1. Client stacks name savepoints their own way, so the depth stands for the name.
type SavepointChange struct {
	Action SavepointAction
	Depth  int
}

// Settings that make up transaction characteristics, and how MySQL ends transactions.
const (
	autocommit           = "autocommit"
	completionType       = "completion_type"
	transactionIsolation = "transaction_isolation"
	transactionReadOnly  = "transaction_read_only"
)

// MySQL's errors for transaction statements that it refuses.
const (
	errorNoSavepoint          = 1305
	errorCharacteristicsInUse = 1568
)

// transaction is a connection's open transaction.
type transaction struct {
	Number Transaction
	// Characteristics are the values of the transaction_isolation and transaction_read_only settings it runs with.
	Characteristics    map[string]settingState
	ConsistentSnapshot bool
	// Savepoints are the names of its savepoints, oldest first.
	Savepoints []string
}

// savepoint returns the depth of a savepoint, counted from 1.
func (t *transaction) savepoint(name string) (depth int, ok bool) {
	index := slices.Index(t.Savepoints, name)
	return index + 1, index >= 0
}

// control is a statement that starts or ends a transaction, or changes a savepoint.
//
//sumtype:decl
type control interface{ control() }

// begin is BEGIN or START TRANSACTION.
type begin struct {
	ReadOnly           Option[bool]
	ConsistentSnapshot bool
}

// end is COMMIT or ROLLBACK. Chained ends start another transaction or close the connection.
type end struct {
	Outcome Outcome
	Chained bool
}

// savepointControl is SAVEPOINT, RELEASE SAVEPOINT or ROLLBACK TO SAVEPOINT.
type savepointControl struct {
	Action SavepointAction
	Name   string
}

func (begin) control()            {}
func (end) control()              {}
func (savepointControl) control() {}

// controlOf reads a transaction statement. It is false for TiDB's own forms, such as BEGIN PESSIMISTIC.
func controlOf(node ast.StmtNode) (control, bool) {
	switch statement := node.(type) {
	case *ast.BeginStmt:
		return beginOf(statement)
	case *ast.CommitStmt:
		return end{Outcome: Commit, Chained: chains(statement.CompletionType)}, true
	case *ast.RollbackStmt:
		if statement.SavepointName != "" {
			return savepointControl{Action: RollbackToSavepoint, Name: savepointName(statement.SavepointName)}, true
		}
		return end{Outcome: Rollback, Chained: chains(statement.CompletionType)}, true
	case *ast.SavepointStmt:
		return savepointControl{Action: SetSavepoint, Name: savepointName(statement.Name)}, true
	case *ast.ReleaseSavepointStmt:
		return savepointControl{Action: ReleaseSavepoint, Name: savepointName(statement.Name)}, true
	}
	return nil, false
}

func beginOf(statement *ast.BeginStmt) (control, bool) {
	tidbOnly := statement.Mode != "" || statement.CausalConsistencyOnly || statement.AsOf != nil
	if tidbOnly {
		return nil, false
	}
	started := begin{ConsistentSnapshot: statement.ConsistentSnapshot}
	switch {
	case statement.ReadOnly:
		started.ReadOnly = Some(true)
	case statement.ReadWrite:
		started.ReadOnly = Some(false)
	}
	return started, true
}

// chains reports whether an end starts another transaction or closes the connection, as AND CHAIN and RELEASE do.
func chains(completion ast.CompletionType) bool {
	return completion != ast.CompletionTypeDefault
}

// savepointName returns the name that MySQL compares savepoints by, which ignores case.
func savepointName(name string) string {
	return strings.ToLower(name)
}

// statusFlags are the transaction state that the server's OK and EOF packets report.
type statusFlags struct {
	inTransaction, autocommit, readOnly bool
}

func flagsOf(status uint16) statusFlags {
	return statusFlags{
		inTransaction: status&mysql.SERVER_STATUS_IN_TRANS != 0,
		autocommit:    status&mysql.SERVER_STATUS_AUTOCOMMIT != 0,
		readOnly:      status&mysql.SERVER_STATUS_IN_TRANS_READONLY != 0,
	}
}
