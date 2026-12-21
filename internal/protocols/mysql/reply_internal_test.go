package mysql

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/exact"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/protocols/mysql/session"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

var items = normaliser.Rows{
	Columns: []normaliser.Column{
		{Schema: "shop", Table: "i", OrgTable: "items", Name: "id", OrgName: "id", Charset: 63, Length: 20, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.PRI_KEY_FLAG},
		{Schema: "shop", Table: "i", OrgTable: "items", Name: "sku", OrgName: "sku", Charset: 255, Length: 128, Type: mysql.MYSQL_TYPE_VAR_STRING},
	},
	Rows: [][]normaliser.Value{{Some("1"), Some("apple")}, {Some("2"), None[string]()}, {Some(""), Some("")}},
}

func TestRepliesAreReadFromTheirPackets(t *testing.T) {
	for _, test := range []struct {
		name  string
		reply normaliser.Reply
	}{
		{name: "Rows", reply: items},
		{name: "NoRows", reply: normaliser.Rows{Columns: items.Columns}},
		{name: "OK", reply: normaliser.OK{AffectedRows: 2, InsertID: 300, Status: mysql.SERVER_STATUS_IN_TRANS, Warnings: 1}},
		{name: "Error", reply: normaliser.Error{Code: 1146, State: "42S02", Message: "Table 'shop.missing' doesn't exist"}},
	} {
		for _, deprecateEOF := range []bool{false, true} {
			t.Run(test.name, func(t *testing.T) {
				reader := readerOf(deprecateEOF)
				assert.Equal(t, Some([]normaliser.Reply{test.reply}), readByteByByte(t, reader, packetsOf(test.reply, 0, deprecateEOF)))
				assert.True(t, reader.offerable())
				if rows, ok := test.reply.(normaliser.Rows); ok {
					// Reading holds the budget that saving the reply takes over.
					assert.Equal(t, replySize(rows), reader.size())
				}
			})
		}
	}
}

// A command of several statements has a result for each that ran, and each may be replayed on its
// own, so none says more results follow it.
func TestRepliesWithMoreResultsHoldEachResult(t *testing.T) {
	failure := normaliser.Error{Code: 1146, State: "42S02", Message: "Table 'shop.missing' doesn't exist"}
	for _, deprecateEOF := range []bool{false, true} {
		t.Run(fmt.Sprintf("DeprecateEOF%t", deprecateEOF), func(t *testing.T) {
			reader := readerOf(deprecateEOF)
			stream := slices.Concat(
				packetsOf(items, mysql.SERVER_MORE_RESULTS_EXISTS, deprecateEOF),
				packetsOf(normaliser.OK{AffectedRows: 1, Status: mysql.SERVER_STATUS_AUTOCOMMIT}, mysql.SERVER_MORE_RESULTS_EXISTS, deprecateEOF),
				packetsOf(items, mysql.SERVER_MORE_RESULTS_EXISTS, deprecateEOF),
				packetsOf(failure, 0, deprecateEOF),
			)
			assert.Equal(t, Some([]normaliser.Reply{
				items, normaliser.OK{AffectedRows: 1, Status: mysql.SERVER_STATUS_AUTOCOMMIT}, items, failure,
			}), readByteByByte(t, reader, stream))
			assert.True(t, reader.offerable())
			assert.Equal(t, 2*replySize(items), reader.size())
		})
	}
}

func TestLocalFileUploadsAreNotOffered(t *testing.T) {
	reader := readerOf(true)
	reply := readByteByByte(t, reader, frame(1, append([]byte{mysql.LocalInFile_HEADER}, "/tmp/items.csv"...)))
	assert.True(t, reply.Ok())
	assert.False(t, reader.offerable())
}

func TestErrorsAmongRowsEndTheReply(t *testing.T) {
	failure := normaliser.Error{Code: mysql.ER_QUERY_INTERRUPTED, State: "70100", Message: "Query execution was interrupted"}
	packets := packetsOf(items, 0, true)
	stream := append(packets[:bytes.Index(packets, frame(0, row(items.Rows[1])))], packetsOf(failure, 0, true)...)
	assert.Equal(t, Some([]normaliser.Reply{failure}), readByteByByte(t, readerOf(true), stream))
}

func TestMalformedRepliesFail(t *testing.T) {
	for _, test := range []struct {
		name    string
		payload []byte
	}{
		{name: "NoColumns", payload: []byte{0}},
		{name: "OKWithoutStatus", payload: []byte{mysql.OK_HEADER, 0, 0}},
		{name: "TruncatedColumnCount", payload: []byte{0xfc, 1}},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := readerOf(true).read(test.payload)
			assert.Error(t, err)
		})
	}
}

func TestTruncatedRowsFail(t *testing.T) {
	reader := readerOf(true)
	framer := newFramer()
	framer.write(packetsOf(normaliser.Rows{Columns: items.Columns}, 0, true))
	for range 1 + len(items.Columns) {
		payload, ok := framer.next()
		assert.True(t, ok)
		_, err := reader.read(payload)
		assert.NoError(t, err)
	}
	_, err := reader.read([]byte{5, 'a'})
	assert.Error(t, err)
}

func TestLongPayloadsContinueInTheNextPacket(t *testing.T) {
	long := bytes.Repeat([]byte{'x'}, maxPayload+3)
	framer := newFramer()
	framer.write(append(append(frame(0, long[:maxPayload]), frame(1, long[maxPayload:])...), frame(2, []byte("next"))...))
	payload, ok := framer.next()
	assert.True(t, ok)
	assert.Equal(t, long, payload)
	payload, ok = framer.next()
	assert.True(t, ok)
	assert.Equal(t, []byte("next"), payload)
	_, ok = framer.next()
	assert.False(t, ok)
}

func TestRepliesBeyondTheBudgetQuarantineAndReturnIt(t *testing.T) {
	server, budget := budgetedServer()
	observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
	long := normaliser.Rows{Columns: items.Columns}
	for range 20 {
		long.Rows = append(long.Rows, items.Rows[0])
	}

	observer.sent(append([]byte{mysql.COM_QUERY}, "SELECT id, sku FROM items /* srid_01jx0000000000000000000000 */"...), true)
	for _, b := range packetsOf(long, 0, true) {
		receive(observer, []byte{b})
	}
	quarantine, quarantined := server.candidates.QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.QuarantineReason{
		Kind:    model.QuarantineCapacity,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: "select `id`,`sku` from `items`"}),
		Detail:  "saved reference replies exceed the MySQL saved replies size",
	}, quarantine.Reason)
	assert.True(t, budget.Reserve(budget.Limit()))
}

// Reference statements that name no valid request quarantine the candidate, as prepared statements
// do, unless they are not paired. Either way, their replies give back what they held.
func TestReferenceStatementsOfNoRequestQuarantineUnlessTheyAreNotPaired(t *testing.T) {
	inProcedure := normaliser.Rows{Columns: items.Columns}
	for name, test := range map[string]struct {
		command byte
		text    string
		results []normaliser.Reply
		// opens is whether the command leaves a transaction open.
		opens    bool
		expected Option[model.QuarantineReason]
	}{
		"NoRequest": {
			command: mysql.COM_QUERY, text: "SELECT id, sku FROM items",
			expected: Some(egressReason(model.QuarantinePairing, "select `id`,`sku` from `items`", "reference statement carries no SPECTRE request ID")),
		},
		"Malformed": {
			command: mysql.COM_QUERY, text: "SELECT id, sku FROM items /* srid_nonsense */",
			expected: Some(egressReason(model.QuarantinePairing, "select `id`,`sku` from `items`", "statement carries a malformed SPECTRE request ID")),
		},
		"Prepared": {
			command: mysql.COM_STMT_PREPARE, text: "SELECT sku FROM items WHERE id = ?",
			expected: Some(egressReason(model.QuarantineUnable, "command", "prepared statements are not supported")),
		},
		"PreparedText": {
			command: mysql.COM_QUERY, text: "PREPARE items FROM 'SELECT sku FROM items'", results: []normaliser.Reply{normaliser.OK{}},
			expected: Some(egressReason(model.QuarantineUnable, "command", "prepared statements are not supported")),
		},
		"ShowVariables": {command: mysql.COM_QUERY, text: "SHOW VARIABLES LIKE 'sql_mode'", expected: None[model.QuarantineReason]()},
		"Set": {
			command: mysql.COM_QUERY, text: "SET time_zone = '+00:00'; SET @mark = 1",
			results: []normaliser.Reply{normaliser.OK{}, normaliser.OK{}}, expected: None[model.QuarantineReason](),
		},
		"SetGlobal": {
			command: mysql.COM_QUERY, text: "SET GLOBAL max_connections = 10", results: []normaliser.Reply{normaliser.OK{}},
			expected: Some(egressReason(model.QuarantineUnable, "command", "SET GLOBAL is not supported")),
		},
		"SettingsRead": {command: mysql.COM_QUERY, text: "SELECT @@session.transaction_isolation AS isolation, 1", expected: None[model.QuarantineReason]()},
		"Begin":        {command: mysql.COM_QUERY, text: "BEGIN", results: []normaliser.Reply{normaliser.OK{}}, opens: true, expected: None[model.QuarantineReason]()},
		"IsolatedBegin": {
			command: mysql.COM_QUERY, text: "SET TRANSACTION ISOLATION LEVEL READ COMMITTED;\nBEGIN",
			results: []normaliser.Reply{normaliser.OK{}, normaliser.OK{}}, opens: true, expected: None[model.QuarantineReason](),
		},
		// The server reports no transaction after BEGIN, so the session model is wrong.
		"ServerDisagrees": {
			command: mysql.COM_QUERY, text: "BEGIN", results: []normaliser.Reply{normaliser.OK{}},
			expected: Some(egressReason(model.QuarantineUnable, "start transaction", "session model disagrees with the server")),
		},
		"CommitOfNoTransaction": {command: mysql.COM_QUERY, text: "COMMIT", results: []normaliser.Reply{normaliser.OK{}}, expected: None[model.QuarantineReason]()},
		"Use":                   {command: mysql.COM_QUERY, text: "USE shop", results: []normaliser.Reply{normaliser.OK{}}, expected: None[model.QuarantineReason]()},
		"InitDB":                {command: mysql.COM_INIT_DB, text: "shop", results: []normaliser.Reply{normaliser.OK{}}, expected: None[model.QuarantineReason]()},
		"SetMalformed": {
			command: mysql.COM_QUERY, text: "SET @mark = 1 /* srid_nonsense */", results: []normaliser.Reply{normaliser.OK{}},
			expected: Some(egressReason(model.QuarantinePairing, "set @`mark`=?", "statement carries a malformed SPECTRE request ID")),
		},
		// Drivers end transactions themselves, so one outside any transaction carries no request ID.
		"Rollback": {command: mysql.COM_QUERY, text: "ROLLBACK", results: []normaliser.Reply{normaliser.OK{}}, expected: None[model.QuarantineReason]()},
		// Drivers start transactions themselves, so they carry no request ID.
		"StartTransaction": {
			command: mysql.COM_QUERY, text: "START TRANSACTION READ ONLY", results: []normaliser.Reply{normaliser.OK{Status: mysql.SERVER_STATUS_IN_TRANS_READONLY}},
			opens: true, expected: None[model.QuarantineReason](),
		},
		"SetAndOther": {
			command: mysql.COM_QUERY, text: "SET @mark = 1; SELECT id, sku FROM items",
			results:  []normaliser.Reply{normaliser.OK{}, items},
			expected: Some(egressReason(model.QuarantinePairing, "select `id`,`sku` from `items`", "reference statement carries no SPECTRE request ID")),
		},
		// A procedure's results are not one for each statement, so they are followed but not offered.
		"Procedure": {
			command: mysql.COM_QUERY, text: "CALL items_of(7)", results: []normaliser.Reply{inProcedure, normaliser.OK{}},
			expected: Some(egressReason(model.QuarantinePairing, "command", "reference statement carries no SPECTRE request ID")),
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, budget := budgetedServer()
			observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
			results := test.results
			if len(results) == 0 {
				results = []normaliser.Reply{items}
			}

			status := outsideTransaction
			if test.opens {
				status = inTransaction
			}
			observer.sent(append([]byte{test.command}, test.text...), true)
			receive(observer, resultsOf(results, status))
			reason := None[model.QuarantineReason]()
			if quarantine, ok := server.candidates.QuarantineStatus().Get(); ok {
				reason = Some(quarantine.Reason)
			}
			assert.Equal(t, test.expected, reason)
			assert.True(t, budget.Reserve(budget.Limit()))
		})
	}
}

// Reference statements that scripts ignore are never paired, with or without a request ID.
func TestIgnoredReferenceStatementsAreNeverPaired(t *testing.T) {
	const named = " /* srid_01jx0000000000000000000000 */"
	statements := statementsOf(t, exact.New(), `
		egress.mysql("SELECT id, sku FROM items WHERE id > ?").ignore();
		egress.mysql("CALL items_of(?)").ignore();
	`)
	inProcedure := normaliser.Rows{Columns: items.Columns}
	for name, test := range map[string]struct {
		text     string
		results  []normaliser.Reply
		offered  int
		expected Option[model.QuarantineReason]
	}{
		"Ignored":          {text: "select id,  sku FROM items WHERE id > 7 /* boot */", expected: None[model.QuarantineReason]()},
		"IgnoredInRequest": {text: "SELECT id, sku FROM items WHERE id > 7" + named, expected: None[model.QuarantineReason]()},
		"IgnoredFollowed": {
			text: "CALL items_of(7)", results: []normaliser.Reply{inProcedure, normaliser.OK{}}, expected: None[model.QuarantineReason](),
		},
		"Other": {
			text:     "SELECT id, sku FROM items WHERE id < 7",
			expected: Some(egressReason(model.QuarantinePairing, "select `id`,`sku` from `items` where `id` < ?", "reference statement carries no SPECTRE request ID")),
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, budget := budgetedServer()
			reference := &recordingAcceptor{}
			server.reference = reference
			observer := newObserver(t.Context(), server, statements, testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
			results := test.results
			if len(results) == 0 {
				results = []normaliser.Reply{items}
			}

			observer.sent(append([]byte{mysql.COM_QUERY}, test.text...), true)
			receive(observer, resultsOf(results, outsideTransaction))
			reason := None[model.QuarantineReason]()
			if quarantine, ok := server.candidates.QuarantineStatus().Get(); ok {
				reason = Some(quarantine.Reason)
			}
			assert.Equal(t, test.expected, reason)
			assert.Equal(t, test.offered, len(reference.requests))
			assert.True(t, budget.Reserve(budget.Limit()))
		})
	}
}

// Reference statements that scripts make optional are offered as ones the candidate may leave out, and others are not.
func TestOptionalReferenceStatementsAreOfferedAsOptional(t *testing.T) {
	const named = " /* srid_01jx0000000000000000000000 */"
	statements := statementsOf(t, exact.New(), `
		egress.mysql("SELECT id, sku FROM items WHERE id > ?").optional().match();
	`)
	for name, test := range map[string]struct {
		text     string
		expected []bool
	}{
		"Optional":      {text: "select id,  sku FROM `items` WHERE id > 7" + named, expected: []bool{true}},
		"Other":         {text: "SELECT id, sku FROM items WHERE id < 7" + named, expected: []bool{false}},
		"OptionalAmong": {text: "SELECT id, sku FROM items WHERE id > 7; SELECT id, sku FROM items WHERE id < 7" + named, expected: []bool{true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			server, _ := budgetedServer()
			reference := &recordingAcceptor{}
			server.reference = reference
			observer := newObserver(t.Context(), server, statements, testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
			replies := make([]normaliser.Reply, len(test.expected))
			for index := range replies {
				replies[index] = items
			}

			observer.units(sentCommand{code: mysql.COM_QUERY, text: test.text}, Some(replies), None[uint16](), func(ctx context.Context, units []scopedUnit) {
				server.offer(ctx, units)
			})()

			assert.Equal(t, test.expected, reference.optional)
			assert.False(t, server.candidates.QuarantineStatus().Ok())
		})
	}
}

// A reference statement that may change the defaults of new sessions makes the next connection read them again.
func TestReferenceChangesToTheServersDefaultsAreReadAgain(t *testing.T) {
	failed := normaliser.Error{Code: 1227, State: "42000", Message: "Access denied"}
	for name, test := range map[string]struct {
		text      string
		result    normaliser.Reply
		forgotten bool
	}{
		"SetGlobal":      {text: "SET GLOBAL sql_mode = 'ANSI'", result: normaliser.OK{}, forgotten: true},
		"FailedGlobal":   {text: "SET GLOBAL sql_mode = 'ANSI'", result: failed},
		"CreateDatabase": {text: "CREATE DATABASE shop CHARACTER SET latin1", result: normaliser.OK{}, forgotten: true},
		"DropDatabase":   {text: "DROP DATABASE shop", result: normaliser.OK{}, forgotten: true},
		"SetSession":     {text: "SET sql_mode = 'ANSI'", result: normaliser.OK{}},
	} {
		t.Run(name, func(t *testing.T) {
			server, _ := budgetedServer()
			server.facts = Some(upstreamFacts{version: "8.4.0", read: time.Now()})
			observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
			observer.sent(append([]byte{mysql.COM_QUERY}, test.text...), true)
			receive(observer, resultsOf([]normaliser.Reply{test.result}, outsideTransaction))
			assert.Equal(t, test.forgotten, !server.facts.Ok())
		})
	}
}

// A transaction's ending pairs only when the transaction belongs to a request, so a driver can end an empty one
// without an ID. A statement in a transaction that names another request quarantines, even if it pairs nothing.
func TestReferenceTransactionsPairByTheirRequest(t *testing.T) {
	requestID := typeid.Must(typeid.New[engine.RequestID]())
	named := " /* " + requestID.String() + " */"
	other := " /* " + typeid.Must(typeid.New[engine.RequestID]()).String() + " */"
	for name, test := range map[string]struct {
		statements []string
		// statuses are the server's transaction state after each statement.
		statuses           []uint16
		expectedRequests   []Option[engine.RequestID]
		expectedQuarantine Option[model.QuarantineReason]
	}{
		"EmptyCommit":   {statements: []string{"BEGIN", "COMMIT"}, statuses: []uint16{inTransaction, outsideTransaction}},
		"EmptyRollback": {statements: []string{"START TRANSACTION", "ROLLBACK"}, statuses: []uint16{inTransaction, outsideTransaction}},
		"EmptyAutocommitOff": {
			statements: []string{"SET autocommit = 0", "SET @mark = 1", "COMMIT"}, statuses: []uint16{0, 0, 0},
		},
		"Commit": {
			statements:       []string{"BEGIN", "SELECT id, sku FROM items" + named, "COMMIT"},
			statuses:         []uint16{inTransaction, inTransaction, outsideTransaction},
			expectedRequests: []Option[engine.RequestID]{Some(requestID), Some(requestID)},
		},
		"Savepoint": {
			statements:         []string{"BEGIN", "SAVEPOINT mark"},
			statuses:           []uint16{inTransaction, inTransaction},
			expectedQuarantine: Some(egressReason(model.QuarantinePairing, "SAVEPOINT", "reference statement carries no SPECTRE request ID")),
		},
		"SetOfAnotherRequest": {
			statements:         []string{"BEGIN", "SELECT id, sku FROM items" + named, "SET @mark = 1" + other},
			statuses:           []uint16{inTransaction, inTransaction, inTransaction},
			expectedRequests:   []Option[engine.RequestID]{Some(requestID)},
			expectedQuarantine: Some(egressReason(model.QuarantinePairing, "set @`mark`=?", "transaction carries conflicting SPECTRE request IDs")),
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, _ := budgetedServer()
			reference := &recordingAcceptor{}
			server.reference = reference
			observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)

			for index, statement := range test.statements {
				observer.sent(append([]byte{mysql.COM_QUERY}, statement...), true)
				reply := frame(1, ok(0, 0, test.statuses[index], 0))
				if strings.HasPrefix(statement, "SELECT") {
					reply = packetsOf(items, test.statuses[index], true)
				}
				receive(observer, reply)
			}

			assert.Equal(t, test.expectedRequests, reference.requests)
			reason := None[model.QuarantineReason]()
			if quarantine, ok := server.candidates.QuarantineStatus().Get(); ok {
				reason = Some(quarantine.Reason)
			}
			assert.Equal(t, test.expectedQuarantine, reason)
		})
	}
}

// A pool resets a connection between requests, which ends its open transaction, so a statement
// after the reset never takes the request of the transaction before it. A refused reset ends nothing.
func TestConnectionResetsEndTheTransactionsRequest(t *testing.T) {
	requestID := typeid.Must(typeid.New[engine.RequestID]())
	for name, test := range map[string]struct {
		reply []byte
		// status is the server's transaction state after the reset.
		status             uint16
		expectedRequests   []Option[engine.RequestID]
		expectedQuarantine Option[model.QuarantineReason]
	}{
		"Accepted": {
			reply:              frame(1, ok(0, 0, outsideTransaction, 0)),
			status:             outsideTransaction,
			expectedRequests:   []Option[engine.RequestID]{Some(requestID)},
			expectedQuarantine: Some(egressReason(model.QuarantinePairing, "select `id`,`sku` from `items`", "reference statement carries no SPECTRE request ID")),
		},
		"Refused": {
			reply:              frame(1, errorPayload(mysql.NewError(mysql.ER_UNKNOWN_ERROR, "refused"))),
			status:             inTransaction,
			expectedRequests:   []Option[engine.RequestID]{Some(requestID), Some(requestID)},
			expectedQuarantine: None[model.QuarantineReason](),
		},
	} {
		t.Run(name, func(t *testing.T) {
			server, _ := budgetedServer()
			reference := &recordingAcceptor{}
			server.reference = reference
			observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
			named := " /* " + requestID.String() + " */"

			observer.sent(append([]byte{mysql.COM_QUERY}, "BEGIN"+named...), true)
			receive(observer, frame(1, ok(0, 0, inTransaction, 0)))
			observer.sent(append([]byte{mysql.COM_QUERY}, "SELECT id, sku FROM items"+named...), true)
			receive(observer, packetsOf(items, inTransaction, true))
			observer.sent([]byte{mysql.COM_RESET_CONNECTION}, true)
			receive(observer, test.reply)
			observer.sent(append([]byte{mysql.COM_QUERY}, "SELECT id, sku FROM items"...), true)
			receive(observer, packetsOf(items, test.status, true))

			assert.Equal(t, test.expectedRequests, reference.requests)
			reason := None[model.QuarantineReason]()
			if quarantine, ok := server.candidates.QuarantineStatus().Get(); ok {
				reason = Some(quarantine.Reason)
			}
			assert.Equal(t, test.expectedQuarantine, reason)
		})
	}
}

// recordingAcceptor records the request of each reference unit offered to egress, and releases its reply.
type recordingAcceptor struct {
	requests []Option[engine.RequestID]
	// optional records for each request whether it was marked optional.
	optional []bool
}

func (r *recordingAcceptor) ProcessRequest(ctx context.Context, requestID Option[engine.RequestID], _ model.Route, _ Option[string],
	_ func(ctx context.Context) (schema.Value, error),
) (engine.Decision, error) {
	r.requests = append(r.requests, requestID)
	r.optional = append(r.optional, engine.OptionalRequest(ctx))
	return engine.DecisionForward{}, nil
}

func (r *recordingAcceptor) ProcessResponse(_ context.Context, _ engine.Exchange, response engine.Response) {
	response.Raw.Release()
}

func (r *recordingAcceptor) Unable(context.Context, engine.Exchange, error) {}

// Each statement of a command offers its own result, under the command's request and the session it ran
// under, until one fails.
func TestStatementsOfACommandOfferTheirOwnResults(t *testing.T) {
	const requestID = "srid_01jx0000000000000000000000"
	failure := normaliser.Error{Code: 1146, State: "42S02", Message: "Table 'shop.missing' doesn't exist"}
	server, _ := budgetedServer()
	observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
	sent := sentCommand{
		code: mysql.COM_QUERY,
		text: "/* " + requestID + " */ SELECT id, sku FROM items; SET @mark = 1; SELECT id FROM missing; SELECT 1 FROM items",
	}

	offered := []scopedUnit{}
	observer.units(sent, Some([]normaliser.Reply{items, normaliser.OK{}, failure}), None[uint16](), func(_ context.Context, units []scopedUnit) {
		offered = units
	})()

	named := Some(typeid.Must(typeid.Parse[engine.RequestID](requestID)))
	assert.Equal(t, []scopedUnit{
		{
			Unit:      normaliser.Unit{Route: "select `id`,`sku` from `items`", Key: normaliser.Key{Statement: "SELECT `id`,`sku` FROM `items`"}, Reply: items},
			requestID: named, pairing: pairing{Key: normaliser.Key{Statement: "SELECT `id`,`sku` FROM `items`"}, Context: Some(handshakeContext(map[string]session.Value{}))},
		},
		{
			Unit:      normaliser.Unit{Route: "select `id` from `missing`", Key: normaliser.Key{Statement: "SELECT `id` FROM `missing`"}, Reply: failure},
			requestID: named, pairing: pairing{
				Key:     normaliser.Key{Statement: "SELECT `id` FROM `missing`"},
				Context: Some(handshakeContext(map[string]session.Value{"mark": session.SignedValue(1)})),
			},
		},
	}, offered)
	assert.False(t, server.candidates.QuarantineStatus().Ok())
}

// The server's transaction state with autocommit on, outside and inside a transaction.
const (
	outsideTransaction = mysql.SERVER_STATUS_AUTOCOMMIT
	inTransaction      = mysql.SERVER_STATUS_AUTOCOMMIT | mysql.SERVER_STATUS_IN_TRANS
)

// resultsOf encodes the results of a command's statements under status, each but the last saying more follow.
func resultsOf(results []normaliser.Reply, status uint16) []byte {
	stream := []byte{}
	for index, result := range results {
		flags := status
		if index < len(results)-1 {
			flags |= mysql.SERVER_MORE_RESULTS_EXISTS
		}
		stream = append(stream, packetsOf(result, flags, true)...)
	}
	return stream
}

// egressReason is the reason MySQL traffic of route quarantined the candidate for.
func egressReason(kind model.QuarantineKind, route model.Route, detail string) model.QuarantineReason {
	return model.QuarantineReason{
		Kind:    kind,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: route}),
		Detail:  detail,
	}
}

func TestRepliesBeingReadHoldTheBudgetUntilTheConnectionEnds(t *testing.T) {
	server, budget := budgetedServer()
	observer := newObserver(t.Context(), server, statementsOf(t, exact.New(), ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)
	packets := packetsOf(items, 0, true)

	observer.sent(append([]byte{mysql.COM_QUERY}, "SELECT id, sku FROM items"...), true)
	receive(observer, packets[:len(packets)-12])
	assert.False(t, budget.Reserve(budget.Limit()))
	observer.close()
	assert.True(t, budget.Reserve(budget.Limit()))
}

// A script fails to split the reference's reply, so nothing is offered, and the reply
// gives back what it held of the budget.
func TestRepliesThatAreNotOfferedReturnTheBudget(t *testing.T) {
	server, budget := budgetedServer()
	observer := newObserver(t.Context(), server, statementsOf(t, sessionsOf{failingSession{}}, ""), testSession(), mysql.CLIENT_PROTOCOL_41|mysql.CLIENT_DEPRECATE_EOF)

	observer.sent(append([]byte{mysql.COM_QUERY}, "SELECT id, sku FROM items"...), true)
	receive(observer, packetsOf(items, 0, true))

	assert.True(t, budget.Reserve(budget.Limit()))
}

// statementsOf loads one script's MySQL declarations into a normaliser that pairs other statements by fallback.
func statementsOf(t *testing.T, fallback normaliser.Normaliser, script string) *scripted.Normaliser {
	t.Helper()
	config := comparison.NewConfig()
	config.ScriptsDir, config.Schema.SchemaDir = t.TempDir(), t.TempDir()
	source := `import { egress } from "spectre";` + script
	assert.NoError(t, os.WriteFile(filepath.Join(config.ScriptsDir, "mysql.ts"), []byte(source), 0o600))
	binding, handle := scripted.NewBinding()
	loaded, err := comparison.New(t.Context(), config, []javascript.Binding{binding})
	assert.NoError(t, err)
	statements, err := scripted.New(loaded, handle, fallback)
	assert.NoError(t, err)
	return statements
}

// sessionsOf is a normaliser whose every session is the one session.
type sessionsOf struct {
	session normaliser.Session
}

func (s sessionsOf) NewSession() normaliser.Session { //nolint:ireturn // Sessions are the contract's interface.
	return s.session
}

// failingSession cannot offer any reference reply.
type failingSession struct{}

func (failingSession) Reference(context.Context, normaliser.Command, normaliser.Reply) (normaliser.Offer, error) {
	return normaliser.Offer{}, errors.New("script threw")
}

func (failingSession) Ignores(context.Context, normaliser.Command) (bool, error) {
	return false, nil
}

func (failingSession) Candidate(context.Context, normaliser.Command, normaliser.Claim) (normaliser.Reply, error) { //nolint:ireturn // Replies are a sum type.
	return nil, errors.New("failing sessions only follow the reference")
}

func TestSavedRepliesHoldTheirSizeUntilReleased(t *testing.T) {
	budget := proxy.NewBudget(replyBytes + rowBytes + valueBytes + len("apple"))
	saved, reserved := reserveReply(budget, normaliser.Rows{Rows: [][]normaliser.Value{{Some("apple")}}}, None[normaliser.Statement]())
	assert.True(t, reserved)
	_, reserved = reserveReply(budget, normaliser.OK{}, None[normaliser.Statement]())
	assert.False(t, reserved)
	saved.Release()
	saved.Release()
	_, reserved = reserveReply(budget, normaliser.OK{}, None[normaliser.Statement]())
	assert.True(t, reserved)
}

// receive passes data to the observer, and runs the offer of a reply it finishes.
func receive(observer *observer, data []byte) {
	if offer, finished := observer.received(data).Get(); finished {
		offer()
	}
}

// budgetedServer is a server with room to save one reply of items, and no engine.
func budgetedServer() (*Server, *proxy.Budget) {
	budget := proxy.NewBudget(replySize(items) + 100)
	return &Server{
		budget: budget, parser: normaliser.NewParser(),
		candidates: proxy.NewCandidates(proxy.CandidatesConfig{CandidateMaxInFlight: 1}, model.Egress, proxy.NewSharedQuarantine()),
	}, budget
}

func readerOf(deprecateEOF bool) *replyReader {
	if deprecateEOF {
		return newReplyReader(mysql.CLIENT_PROTOCOL_41 | mysql.CLIENT_DEPRECATE_EOF)
	}
	return newReplyReader(mysql.CLIENT_PROTOCOL_41)
}

// readByteByByte reads stream one byte at a time, as the slowest database would send it.
func readByteByByte(t *testing.T, reader *replyReader, stream []byte) Option[[]normaliser.Reply] {
	t.Helper()
	framer := newFramer()
	for _, b := range stream {
		framer.write([]byte{b})
		for {
			payload, ok := framer.next()
			if !ok {
				break
			}
			reply, err := reader.read(payload)
			assert.NoError(t, err)
			if reply.Ok() {
				return reply
			}
		}
	}
	return None[[]normaliser.Reply]()
}

// packetsOf encodes reply as a database sends it, ending with status.
func packetsOf(reply normaliser.Reply, status uint16, deprecateEOF bool) []byte {
	switch reply := reply.(type) {
	case normaliser.Rows:
		resultset := resultsetOf(reply)
		stream := frame(1, mysql.PutLengthEncodedInt(uint64(len(reply.Columns))))
		for _, field := range resultset.Fields {
			stream = append(stream, frame(0, field.Dump())...)
		}
		if !deprecateEOF {
			stream = append(stream, frame(0, eof(0))...)
		}
		for _, data := range resultset.RowDatas {
			stream = append(stream, frame(0, data)...)
		}
		if deprecateEOF {
			return append(stream, frame(0, append([]byte{mysql.EOF_HEADER}, ok(0, 0, status, 0)[1:]...))...)
		}
		return append(stream, frame(0, eof(status))...)
	case normaliser.OK:
		return frame(1, ok(reply.AffectedRows, reply.InsertID, reply.Status|status, reply.Warnings))
	case normaliser.Error:
		return frame(1, errorPayload(&mysql.MyError{Code: reply.Code, State: reply.State, Message: reply.Message}))
	}
	panic("unknown reply")
}

// row encodes values in the text protocol.
func row(values []normaliser.Value) []byte {
	return resultsetOf(normaliser.Rows{Rows: [][]normaliser.Value{values}}).RowDatas[0]
}

func ok(affected, insertID uint64, status, warnings uint16) []byte {
	payload := append([]byte{mysql.OK_HEADER}, mysql.PutLengthEncodedInt(affected)...)
	payload = append(payload, mysql.PutLengthEncodedInt(insertID)...)
	payload = binary.LittleEndian.AppendUint16(payload, status)
	return binary.LittleEndian.AppendUint16(payload, warnings)
}

func eof(status uint16) []byte {
	return binary.LittleEndian.AppendUint16([]byte{mysql.EOF_HEADER, 0, 0}, status)
}

// frame puts payload in one packet. Sequence numbers are not checked by readers.
func frame(sequence uint8, payload []byte) []byte {
	header := binary.LittleEndian.AppendUint32(nil, uint32(len(payload))|uint32(sequence)<<24)
	return append(header, payload...)
}

// testSession is a connection's session on a server that has only the transaction settings, none compared.
func testSession() *session.Session {
	settings := map[string]Option[string]{
		"autocommit": Some("ON"), "completion_type": Some("NO_CHAIN"), "transaction_isolation": Some("REPEATABLE-READ"),
		"transaction_read_only": Some("OFF"),
	}
	variables := map[string]session.Variable{}
	for name, value := range settings {
		variables[name] = session.Variable{Value: value}
	}
	collations := map[string]session.Collation{"utf8mb4_0900_ai_ci": {ID: uint16(mysql.DEFAULT_COLLATION_ID), CharacterSet: "utf8mb4", Default: true, Width: 4}}
	return session.New(session.NewDefaults(session.Read{Session: settings, Variables: variables, Collations: collations}),
		mysql.DEFAULT_COLLATION_ID, None[string]())
}

// handshakeContext is the context of a statement on a testSession, with user variables.
func handshakeContext(variables map[string]session.Value) session.Context {
	return session.Context{
		Settings: map[string]session.SettingValue{
			"character_set_client": session.Text("utf8mb4"), "character_set_connection": session.Text("utf8mb4"),
			"character_set_results": session.Text("utf8mb4"), "collation_connection": session.Text("utf8mb4_0900_ai_ci"),
		},
		Variables:       variables,
		Characteristics: session.Characteristics{Isolation: session.RepeatableRead},
	}
}
