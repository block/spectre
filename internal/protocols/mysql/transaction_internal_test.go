package mysql

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/protocols/mysql/session"
	"github.com/block/spectre/internal/schema"
)

// Egress hashes pairings as the built-in spectre.mysql.Pairing type, so each must validate as one.
func TestPairingsAreMySQLPairings(t *testing.T) {
	binding, _ := scripted.NewBinding()
	loaded, err := schema.ParseSources(t.Context(), map[string]string{}, binding.Payloads())
	assert.NoError(t, err)
	server := &Server{schema: loaded}
	for name, by := range map[string]pairing{
		"Statement": {Key: normaliser.Key{Database: "app", Statement: "BEGIN"}},
		"Pattern": {
			Key:   normaliser.Key{Database: "app", Pattern: "SELECT ?, ?", Values: []normaliser.Value{Some("1"), None[string]()}},
			Opens: true, Transaction: Some(newTransactionID()),
		},
		"Context":   {Key: normaliser.Key{Database: "app", Statement: "SELECT 1"}, Context: Some(handshakeContext(map[string]session.Value{}))},
		"Outcome":   {Key: normaliser.Key{Database: "app"}, Outcome: Some(session.Rollback), Transaction: Some(newTransactionID())},
		"Savepoint": {Key: normaliser.Key{Database: "app"}, Savepoint: Some(2), Transaction: Some(newTransactionID())},
	} {
		t.Run(name, func(t *testing.T) {
			declared, err := loaded.Type(scripted.Pairing)
			assert.NoError(t, err)
			value, err := server.request(by)(t.Context())
			assert.NoError(t, err)
			assert.Equal(t, schema.Type(declared), value.Type())
		})
	}
}

// Statements that end a transaction or change a savepoint pair by what they do, whatever their text. Those
// that end one are also routed by it, while savepoint statements already are by their command.
func TestTransactionStatementsPairByTheirEffect(t *testing.T) {
	transaction := Some(session.Transaction(1))
	key := normaliser.Key{Database: "app", Statement: "COMMIT WORK"}
	for name, test := range map[string]struct {
		statement session.Statement
		route     model.Route
		by        pairing
	}{
		"Data": {
			statement: session.Statement{Kind: session.Data, Transaction: transaction},
			route:     "commit work", by: pairing{Key: key},
		},
		"Commit": {
			statement: session.Statement{Kind: session.Begin, Transaction: transaction, Ends: Some(session.Commit)},
			route:     commitRoute, by: pairing{Key: normaliser.Key{Database: "app"}, Outcome: Some(session.Commit)},
		},
		"Rollback": {
			statement: session.Statement{Kind: session.End, Transaction: transaction, Ends: Some(session.Rollback)},
			route:     rollbackRoute, by: pairing{Key: normaliser.Key{Database: "app"}, Outcome: Some(session.Rollback)},
		},
		"Savepoint": {
			statement: session.Statement{Kind: session.Savepoint, Savepoint: Some(session.SavepointChange{Action: session.SetSavepoint, Depth: 2})},
			route:     "commit work", by: pairing{Key: normaliser.Key{Database: "app"}, Savepoint: Some(2)},
		},
		"ReleaseSavepoint": {
			statement: session.Statement{Kind: session.Savepoint, Savepoint: Some(session.SavepointChange{Action: session.ReleaseSavepoint, Depth: 1})},
			route:     "commit work", by: pairing{Key: normaliser.Key{Database: "app"}, Savepoint: Some(1)},
		},
		"RollbackToSavepoint": {
			statement: session.Statement{Kind: session.Savepoint, Savepoint: Some(session.SavepointChange{Action: session.RollbackToSavepoint, Depth: 1})},
			route:     "commit work", by: pairing{Key: normaliser.Key{Database: "app"}, Savepoint: Some(1)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.route, routeOf(test.statement.Ends, "commit work"))
			assert.Equal(t, test.by, pairedBy(test.statement, pairing{Key: key}))
		})
	}
}

// requestsOf runs statements, which name requests, through a fresh session, and returns the request
// that each belongs to and whether it failed.
func requestsOf(t *testing.T, statements []string, named []Option[engine.RequestID]) ([]Option[engine.RequestID], []bool) {
	t.Helper()
	parser := normaliser.NewParser()
	state, tracked := testSession(), &requests{}
	requests, failed := []Option[engine.RequestID]{}, []bool{}
	for index, statement := range statements {
		_, err := state.Execute(parser.Parse(statement)[0], func(statement session.Statement) (normaliser.Reply, error) {
			requestID, err := tracked.next(statement.Span, named[index])
			requests, failed = append(requests, requestID), append(failed, err != nil)
			return normaliser.OK{}, nil
		})
		assert.NoError(t, err)
	}
	return requests, failed
}

// A transaction belongs to one request, so its statements that name none, such as a COMMIT
// the driver sends itself, belong to the request its other statements name.
func TestTransactionsLendTheirRequestToStatementsThatNameNone(t *testing.T) {
	first, second := typeid.Must(typeid.New[engine.RequestID]()), typeid.Must(typeid.New[engine.RequestID]())
	for name, test := range map[string]struct {
		statements []string
		named      []Option[engine.RequestID]
		expected   []Option[engine.RequestID]
	}{
		"Autocommit": {
			statements: []string{"SELECT id FROM orders", "SELECT id FROM orders"},
			named:      []Option[engine.RequestID]{Some(first), None[engine.RequestID]()},
			expected:   []Option[engine.RequestID]{Some(first), None[engine.RequestID]()},
		},
		"CommitTakesTheTransactions": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "COMMIT", "SELECT id FROM orders"},
			named:      []Option[engine.RequestID]{None[engine.RequestID](), Some(first), None[engine.RequestID](), None[engine.RequestID]()},
			expected:   []Option[engine.RequestID]{None[engine.RequestID](), Some(first), Some(first), None[engine.RequestID]()},
		},
		"BeginNamesTheTransactions": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "ROLLBACK"},
			named:      []Option[engine.RequestID]{Some(first), None[engine.RequestID](), None[engine.RequestID]()},
			expected:   []Option[engine.RequestID]{Some(first), Some(first), Some(first)},
		},
		"NextTransactionStartsWithNone": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "COMMIT", "BEGIN", "SELECT id FROM orders", "COMMIT"},
			named: []Option[engine.RequestID]{
				None[engine.RequestID](), Some(first), None[engine.RequestID](),
				None[engine.RequestID](), None[engine.RequestID](), None[engine.RequestID](),
			},
			expected: []Option[engine.RequestID]{
				None[engine.RequestID](), Some(first), Some(first),
				None[engine.RequestID](), None[engine.RequestID](), None[engine.RequestID](),
			},
		},
		"StatementsOutsideKeepTheirOwn": {
			statements: []string{"SELECT id FROM orders", "SELECT sku FROM orders"},
			named:      []Option[engine.RequestID]{Some(first), Some(second)},
			expected:   []Option[engine.RequestID]{Some(first), Some(second)},
		},
		"NextTransactionMayNameAnother": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "COMMIT", "BEGIN", "SELECT id FROM orders"},
			named: []Option[engine.RequestID]{
				Some(first), None[engine.RequestID](), None[engine.RequestID](), Some(second), None[engine.RequestID](),
			},
			expected: []Option[engine.RequestID]{Some(first), Some(first), Some(first), Some(second), Some(second)},
		},
		"AutocommitOff": {
			statements: []string{"SET autocommit=0", "SELECT id FROM orders", "COMMIT", "SELECT id FROM orders"},
			named:      []Option[engine.RequestID]{None[engine.RequestID](), Some(first), None[engine.RequestID](), None[engine.RequestID]()},
			expected:   []Option[engine.RequestID]{None[engine.RequestID](), Some(first), Some(first), None[engine.RequestID]()},
		},
	} {
		t.Run(name, func(t *testing.T) {
			requests, failed := requestsOf(t, test.statements, test.named)
			assert.Equal(t, test.expected, requests)
			assert.Equal(t, make([]bool, len(test.statements)), failed)
		})
	}
}

// A transaction belongs to one request, so a statement in it that names another request fails, and
// belongs to neither. Such a transaction outlived its request, as one left open on a pooled connection does.
func TestTransactionsThatNameAnotherRequestFail(t *testing.T) {
	first, second := typeid.Must(typeid.New[engine.RequestID]()), typeid.Must(typeid.New[engine.RequestID]())
	for name, test := range map[string]struct {
		statements []string
		named      []Option[engine.RequestID]
		expected   []Option[engine.RequestID]
		failed     []bool
	}{
		"Statement": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "SELECT sku FROM orders", "COMMIT"},
			named:      []Option[engine.RequestID]{Some(first), Some(second), None[engine.RequestID](), None[engine.RequestID]()},
			expected:   []Option[engine.RequestID]{Some(first), None[engine.RequestID](), Some(first), Some(first)},
			failed:     []bool{false, true, false, false},
		},
		"Commit": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "COMMIT"},
			named:      []Option[engine.RequestID]{None[engine.RequestID](), Some(first), Some(second)},
			expected:   []Option[engine.RequestID]{None[engine.RequestID](), Some(first), None[engine.RequestID]()},
			failed:     []bool{false, false, true},
		},
		"AutocommitOff": {
			statements: []string{"SET autocommit=0", "SELECT id FROM orders", "SELECT sku FROM orders"},
			named:      []Option[engine.RequestID]{None[engine.RequestID](), Some(first), Some(second)},
			expected:   []Option[engine.RequestID]{None[engine.RequestID](), Some(first), None[engine.RequestID]()},
			failed:     []bool{false, false, true},
		},
		"SameRequest": {
			statements: []string{"BEGIN", "SELECT id FROM orders", "COMMIT"},
			named:      []Option[engine.RequestID]{Some(first), Some(first), Some(first)},
			expected:   []Option[engine.RequestID]{Some(first), Some(first), Some(first)},
			failed:     []bool{false, false, false},
		},
	} {
		t.Run(name, func(t *testing.T) {
			requests, failed := requestsOf(t, test.statements, test.named)
			assert.Equal(t, test.expected, requests)
			assert.Equal(t, test.failed, failed)
		})
	}
}

// An optional statement that leads a reference transaction pairs as a first statement but names no transaction,
// so the candidate's transaction pairs with the reference's whether or not it runs the statement.
func TestOptionalStatementsLeadingATransactionNameNothing(t *testing.T) {
	lookup := normaliser.Key{Database: "app", Statement: "SHOW FULL FIELDS FROM items"}
	read := normaliser.Key{Database: "app", Statement: "SELECT id FROM items"}
	write := normaliser.Key{Database: "app", Statement: "UPDATE items SET sku = ?"}
	inside := session.Span{Transaction: Some(session.Transaction(1))}
	reference := newReferenceTransactions()
	scoped := map[string]scopedUnit{}
	for _, statement := range []struct {
		key      normaliser.Key
		optional bool
	}{{lookup, true}, {read, false}, {write, false}} {
		_, units, err := reference.scope(inside, None[engine.RequestID](), func(Option[engine.RequestID]) []normaliser.Unit {
			return []normaliser.Unit{{Key: statement.key, Optional: statement.optional}}
		})
		assert.NoError(t, err)
		scoped[statement.key.Statement] = units[0]
	}
	assert.True(t, scoped[lookup.Statement].Optional)
	assert.False(t, scoped[lookup.Statement].names.Ok())

	for name, keys := range map[string][]normaliser.Key{
		"LeavesItOut": {read, write},
		"RunsIt":      {lookup, read, write},
	} {
		t.Run(name, func(t *testing.T) {
			candidate := newCandidateTransactions()
			for _, key := range keys {
				assert.NoError(t, candidate.next(inside, None[engine.RequestID]()))
				unit := scoped[key.Statement]
				assert.Equal(t, unit.pairing, candidate.key(key))
				candidate.claimed(unit.names)
			}
		})
	}
}
