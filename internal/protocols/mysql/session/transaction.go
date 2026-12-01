package session

import (
	"slices"
	"strings"

	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/pingcap/tidb/pkg/parser"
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

// readControl reads a transaction statement from its words. The parser drops a transaction's characteristics
// and rejects forms such as BEGIN WORK, so the words are the only record of them.
func readControl(sql string) (control, bool) {
	words := statementWords(sql)
	if len(words) == 0 {
		return nil, false
	}
	rest := words[1:]
	switch words[0] {
	case "begin":
		if len(rest) == 0 || slices.Equal(rest, []string{"work"}) {
			return begin{}, true
		}
	case "start":
		if len(rest) > 0 && rest[0] == transactionWord {
			return readBegin(rest[1:])
		}
	case "commit":
		return readEnd(Commit, rest)
	case "rollback":
		rest = trimWord(rest, "work")
		if len(rest) > 0 && rest[0] == "to" {
			name, ok := savepointName(trimWord(rest[1:], "savepoint"))
			return savepointControl{Action: RollbackToSavepoint, Name: name}, ok
		}
		return readEnd(Rollback, rest)
	case "savepoint":
		name, ok := savepointName(rest)
		return savepointControl{Action: SetSavepoint, Name: name}, ok
	case "release":
		if len(rest) > 0 && rest[0] == "savepoint" {
			name, ok := savepointName(rest[1:])
			return savepointControl{Action: ReleaseSavepoint, Name: name}, ok
		}
	}
	return nil, false
}

// readBegin reads START TRANSACTION's characteristics, which commas separate.
func readBegin(words []string) (control, bool) {
	started := begin{}
	for index := 0; index < len(words); {
		switch {
		case index > 0 && words[index] == ",":
			index++
			continue
		case hasWords(words[index:], "read", "only"):
			started.ReadOnly = Some(true)
		case hasWords(words[index:], "read", "write"):
			started.ReadOnly = Some(false)
		case hasWords(words[index:], "with", "consistent", "snapshot"):
			started.ConsistentSnapshot = true
			index++
		default:
			return nil, false
		}
		index += 2
	}
	return started, true
}

// readEnd reads COMMIT or ROLLBACK, with its optional WORK, AND [NO] CHAIN and [NO] RELEASE.
func readEnd(outcome Outcome, words []string) (control, bool) {
	ended := end{Outcome: outcome}
	words = trimWord(words, "work")
	switch {
	case hasWords(words, "and", "no", "chain"):
		words = words[3:]
	case hasWords(words, "and", "chain"):
		ended.Chained, words = true, words[2:]
	}
	switch {
	case hasWords(words, "no", "release"):
		words = words[2:]
	case hasWords(words, "release"):
		ended.Chained, words = true, words[1:]
	}
	return ended, len(words) == 0
}

// savepointName reads the one name that words hold. MySQL compares savepoint names without case.
func savepointName(words []string) (string, bool) {
	if len(words) != 1 || words[0] == "?" {
		return "", false
	}
	return words[0], true
}

func trimWord(words []string, word string) []string {
	if len(words) > 0 && words[0] == word {
		return words[1:]
	}
	return words
}

func hasWords(words []string, prefix ...string) bool {
	return len(words) >= len(prefix) && slices.Equal(words[:len(prefix)], prefix)
}

// Words of statements that statementWords reads.
const (
	setWord         = "set"
	transactionWord = "transaction"
)

// statementWords returns a statement's words in lower case, without comments, with each literal as "?" and
// each quoted name unquoted.
func statementWords(sql string) []string {
	normalised := parser.Normalize(sql, "ON")
	words := []string{}
	var word strings.Builder
	quoted := false
	for index := 0; index < len(normalised); index++ {
		character := normalised[index]
		switch {
		case character == '`' && quoted && index+1 < len(normalised) && normalised[index+1] == '`':
			word.WriteByte('`')
			index++
		case character == '`':
			quoted = !quoted
		case character == ' ' && !quoted:
			if word.Len() > 0 {
				words = append(words, word.String())
				word.Reset()
			}
		default:
			word.WriteByte(character)
		}
	}
	if word.Len() > 0 {
		words = append(words, word.String())
	}
	return words
}

// setsTransaction reports whether a SET statement's words are SET TRANSACTION's, with or without a scope,
// whose assignments the parser names rather than the client.
func setsTransaction(words []string) bool {
	return len(words) > 2 && words[0] == setWord && (words[1] == transactionWord || words[2] == transactionWord)
}

// oneShots reports which of a SET's assignments hold for the next transaction only: all of SET TRANSACTION's, and
// unscoped @@transaction_isolation or @@transaction_read_only. It is false when they cannot be told apart.
func oneShots(words []string, assignments int) (oneShot []bool, ok bool) {
	oneShot = make([]bool, assignments)
	if len(words) < 2 || words[0] != setWord {
		return nil, false
	}
	if words[1] == transactionWord {
		for index := range oneShot {
			oneShot[index] = true
		}
		return oneShot, true
	}
	parts := [][]string{{}}
	depth := 0
	for _, word := range words[1:] {
		switch {
		case word == "(":
			depth++
		case word == ")":
			depth--
		case word == "," && depth == 0:
			parts = append(parts, []string{})
			continue
		}
		parts[len(parts)-1] = append(parts[len(parts)-1], word)
	}
	if len(parts) != assignments {
		return nil, false
	}
	for index, part := range parts {
		oneShot[index] = len(part) > 0 && (part[0] == "@@"+transactionIsolation || part[0] == "@@"+transactionReadOnly)
	}
	return oneShot, true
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
