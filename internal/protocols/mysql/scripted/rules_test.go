package scripted_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

const (
	pagedOrders = "SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id LIMIT ?"
	recentItems = "SELECT id FROM items WHERE created_at > ? AND order_id = ?"
)

// A map rule rewrites one side's statements before the later rules, and exact pairing, see them.
func TestMapRewritesStatementsBySide(t *testing.T) {
	statements := newNormaliser(t, `
		egress.mysql("`+pagedOrders+`").map((statement, side) =>
			side === "candidate" ? { ...statement, statement: statement.statement.replace(/ LIMIT \d+$/, "") } : statement);
	`)
	engine := newEngine()
	engine.offer(t, statements.NewSession(), "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id", orders)

	reply, err := statements.NewSession().Candidate(t.Context(),
		parse("SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id LIMIT 100"), engine.claim)
	assert.NoError(t, err)

	assert.Equal(t, normaliser.Reply(orders), reply)
	assert.Equal(t, 0, len(engine.units))
}

// A mapped statement is resolved by the later rules, and the first rule that is not a map decides.
func TestMappedStatementsAreResolvedByLaterRules(t *testing.T) {
	statements := newNormaliser(t, `
		egress.mysql("`+pagedOrders+`").map((statement) => ({ ...statement, statement: "SELECT 1" }));
		egress.mysql("SELECT 1").ignore();
		egress.mysql("`+pagedOrders+`").match();
	`)
	session := statements.NewSession()

	offer, err := session.Reference(t.Context(), parse("SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id LIMIT 5"), orders)
	assert.NoError(t, err)
	_, candidateErr := statements.NewSession().Candidate(t.Context(),
		parse("SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id LIMIT 5"), newEngine().claim)

	assert.Equal(t, normaliser.Offer{Ignored: true}, offer)
	assert.Equal(t, error(normaliser.UnmatchedError{Route: "select ?", Reason: "the reference's statement is ignored, so none answers it"}), candidateErr)
}

// A map function that throws, or returns text that is not one statement, cannot be answered on either side.
func TestMapFailuresCannotBeAnswered(t *testing.T) {
	for name, test := range map[string]struct {
		mapping string
		reason  string
	}{
		"Throws":        {mapping: `() => { throw new Error("boom"); }`, reason: "a rule's function failed: map function threw an exception"},
		"TwoStatements": {mapping: `(statement) => ({ ...statement, statement: "SELECT 1; SELECT 2" })`, reason: "a rule's function failed: map function: statement is not one statement that parses"},
		"Unparsable":    {mapping: `(statement) => ({ ...statement, statement: "SELEC" })`, reason: "a rule's function failed: map function: statement is not one statement that parses"},
	} {
		t.Run(name, func(t *testing.T) {
			statements := newNormaliser(t, `egress.mysql("`+pagedOrders+`").map(`+test.mapping+`);`)
			const sql = "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id LIMIT 5"
			expected := normaliser.UnsupportedError{Route: "select `id`,`label` from `orders` where `merchant_id` = ? order by `id` limit ?", Reason: test.reason}

			_, referenceErr := statements.NewSession().Reference(t.Context(), parse(sql), orders)
			_, candidateErr := statements.NewSession().Candidate(t.Context(), parse(sql), newEngine().claim)

			assert.Equal(t, error(expected), referenceErr)
			assert.Equal(t, error(expected), candidateErr)
		})
	}
}

// A match rule with a normalise function pairs statements by what it returns, here without the timestamp.
func TestMatchPairsByTheNormalisedStatement(t *testing.T) {
	statements := newNormaliser(t, `
		egress.mysql("`+recentItems+`").match((statement) => ({ ...statement, values: [null, statement.values[1]] }));
	`)
	engine := newEngine()
	engine.offer(t, statements.NewSession(), "SELECT id FROM items WHERE created_at > '2026-12-01 10:00:00' AND order_id = 7", normaliser.OK{})
	engine.offer(t, statements.NewSession(), "SELECT id FROM items WHERE created_at > '2026-12-01 10:00:00' AND order_id = 8", normaliser.OK{AffectedRows: 8})

	reply, err := statements.NewSession().Candidate(t.Context(),
		parse("SELECT id FROM items WHERE created_at > '2026-12-01 10:00:07' AND order_id = 8"), engine.claim)
	assert.NoError(t, err)
	_, err = statements.NewSession().Candidate(t.Context(),
		parse("SELECT id FROM items WHERE created_at > '2026-12-01 10:00:07' AND order_id = 9"), engine.claim)

	assert.Equal(t, normaliser.Reply(normaliser.OK{AffectedRows: 8}), reply)
	assert.IsError(t, err, errUnmatched)
}

// A match rule without a normalise function pairs exactly, as statements that no rule decides do.
func TestMatchWithoutNormalisePairsExactly(t *testing.T) {
	statements := newNormaliser(t, `egress.mysql("`+recentItems+`").match();`)
	engine := newEngine()
	engine.offer(t, statements.NewSession(), "SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7", normaliser.OK{})

	_, err := statements.NewSession().Candidate(t.Context(), parse("SELECT id FROM items WHERE created_at > '2026-12-02' AND order_id = 7"), engine.claim)
	assert.IsError(t, err, errUnmatched)
	reply, err := statements.NewSession().Candidate(t.Context(), parse("select id from items where created_at > '2026-12-01' and order_id = 7 -- tag"), engine.claim)
	assert.NoError(t, err)

	assert.Equal(t, normaliser.Reply(normaliser.OK{}), reply)
}

// A compare rule pairs statements of one pattern whatever their values, then lets its function check them.
func TestCompareChecksPairedStatements(t *testing.T) {
	for name, test := range map[string]struct {
		check     string
		candidate string
		expected  error
	}{
		"Accepted": {
			check:     `(reference, candidate) => reference.values[1] === candidate.values[1]`,
			candidate: "SELECT id FROM items WHERE created_at > '2026-12-02' AND order_id = 7",
		},
		"Divergent": {
			check:     `(reference, candidate) => reference.values[1] === candidate.values[1]`,
			candidate: "SELECT id FROM items WHERE created_at > '2026-12-02' AND order_id = 8",
			expected: normaliser.DivergentError{
				Route:  "select `id` from `items` where `created_at` > ? and `order_id` = ?",
				Reason: "the candidate's statement differs from the reference's it pairs with",
			},
		},
		"ChecksBothPayloads": {
			check:     `(reference, candidate) => reference.statement.includes("2026-12-01") && candidate.statement.includes("2026-12-02") && candidate.database === "shop"`,
			candidate: "SELECT id FROM items WHERE created_at > '2026-12-02' AND order_id = 8",
		},
	} {
		t.Run(name, func(t *testing.T) {
			statements := newNormaliser(t, `egress.mysql("`+recentItems+`").compare(`+test.check+`);`)
			engine := newEngine()
			reference, candidate := statements.NewSession(), statements.NewSession()
			for _, session := range []normaliser.Session{reference, candidate} {
				_, err := session.Reference(t.Context(), normaliser.UseDatabase{Name: "shop"}, normaliser.OK{})
				assert.NoError(t, err)
			}
			engine.offer(t, reference, "SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7", normaliser.OK{AffectedRows: 3})
			_, err := candidate.Candidate(t.Context(), normaliser.UseDatabase{Name: "shop"}, engine.claim)
			assert.NoError(t, err)

			reply, err := candidate.Candidate(t.Context(), parse(test.candidate), engine.claim)

			if test.expected != nil {
				assert.Equal(t, test.expected, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, normaliser.Reply(normaliser.OK{AffectedRows: 3}), reply)
		})
	}
}

// The reference's compared statement is offered with its mapped payload for the check.
func TestCompareOffersTheReferenceStatement(t *testing.T) {
	statements := newNormaliser(t, `egress.mysql("`+recentItems+`").optional().compare(() => true);`)

	offer, err := statements.NewSession().Reference(t.Context(), parse("SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7"), normaliser.OK{})
	assert.NoError(t, err)

	assert.Equal(t, 1, len(offer.Units))
	unit := offer.Units[0]
	assert.Equal(t, normaliser.Key{Pattern: "select `id` from `items` where `created_at` > ? and `order_id` = ?"}, unit.Key)
	assert.True(t, unit.Optional)
	statement, ok := unit.Statement.Get()
	assert.True(t, ok)
	assert.Equal(t, "SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7", statement.Query.SQL)
	assert.Equal(t, []normaliser.Value{Some("2026-12-01"), Some("7")}, statement.Values)
}

// A compare function that throws cannot be answered.
func TestCompareFailuresCannotBeAnswered(t *testing.T) {
	statements := newNormaliser(t, `egress.mysql("`+recentItems+`").compare(() => { throw new Error("boom"); });`)
	engine := newEngine()
	engine.offer(t, statements.NewSession(), "SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7", normaliser.OK{})

	_, err := statements.NewSession().Candidate(t.Context(), parse("SELECT id FROM items WHERE created_at > '2026-12-01' AND order_id = 7"), engine.claim)

	unsupported, ok := errors.AsType[normaliser.UnsupportedError](err)
	assert.True(t, ok)
	assert.Equal(t, "a rule's function failed: compare function threw an exception", unsupported.Reason)
}

// The first rule that is not a map and selects a statement decides it.
func TestFirstDecidingRuleWins(t *testing.T) {
	statements := newNormaliser(t, `
		egress.mysql("SELECT 1").ignore();
		egress.mysql("SELECT 1").optional().match();
	`)

	offer, err := statements.NewSession().Reference(t.Context(), parse("SELECT 1"), normaliser.OK{})
	assert.NoError(t, err)

	assert.Equal(t, normaliser.Offer{Ignored: true}, offer)
}

// Statements that no rule selects are not ignored.
func TestUnselectedStatementsAreNotIgnored(t *testing.T) {
	statements := newNormaliser(t, `egress.mysql("SELECT 1").ignore();`)

	ignored, err := statements.NewSession().Ignores(t.Context(), parse("SELECT id FROM items"))
	assert.NoError(t, err)

	assert.False(t, ignored)
}
