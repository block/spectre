package scripted_test

import (
	"context"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/exact"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
)

// A script that is broken, returns rows MySQL cannot send, or loops forever, even in
// the getters of the rows it returns, cannot answer the candidate.
func TestStatementReplacementFailures(t *testing.T) {
	for name, test := range map[string]struct {
		using string
		err   string
	}{
		"Throws": {
			using: `() => { throw new Error("boom"); }`,
			err:   `select ?: replacement's using function threw an exception`,
		},
		"ReturnsObjects": {
			using: `() => [{ id: {} }] as unknown as Row[]`,
			err:   `select ?: row field "id": value of type map[string]interface {} is not a string, number, boolean or null`,
		},
		"RunsTooLong": {
			using: `() => { for (;;) {} }`,
			err:   `select ?: replacement's using function threw an exception: context deadline exceeded at mysql.ts:2:53(1)`,
		},
		"ReadsRowsTooLong": {
			using: `() => [{ get id(): string { for (;;) {} } }]`,
			err:   `select ?: replacement's using function threw an exception: context deadline exceeded at id (mysql.ts:2:62(1))`,
		},
		"RowGetterThrows": {
			using: `() => [{ get id(): string { throw new Error("boom"); } }]`,
			err:   `select ?: replacement's using function threw an exception`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			loaded, handle, err := load(t, `egress.mysql("SELECT 1").replaces("SELECT 2").using(`+test.using+`);`, 50*time.Millisecond)
			assert.NoError(t, err)
			statements, err := scripted.New(loaded, handle, exact.New())
			assert.NoError(t, err)

			_, err = statements.NewSession().Candidate(t.Context(), parse("SELECT 1"), newEngine().claim)

			unsupported, ok := errors.AsType[normaliser.UnsupportedError](err)
			assert.True(t, ok)
			assert.Equal(t, test.err, unsupported.Error())
		})
	}
}

// The reference never ran a statement that the script claims, and the script catches the
// failure; the candidate still cannot be answered with what the script returns.
func TestClaimFailuresEndTheCombinationEvenWhenCaught(t *testing.T) {
	statements := newNormaliser(t, `egress.mysql("SELECT 1").replaces("SELECT 2").using(
		(_, [claim]) => { try { claim(); } catch { } return []; });`)

	_, err := statements.NewSession().Candidate(t.Context(), parse("SELECT 1"), newEngine().claim)

	assert.IsError(t, err, errUnmatched)
}

// Time that a script spends waiting for a claim is not counted against its timeout.
func TestWaitingForClaimsIsNotCounted(t *testing.T) {
	loaded, handle, err := load(t, `egress.mysql("SELECT 1 AS id").replaces("SELECT 2").using(
		(_, [claim]) => claim().map(() => ({ id: "1" })));`, 50*time.Millisecond)
	assert.NoError(t, err)
	statements, err := scripted.New(loaded, handle, exact.New())
	assert.NoError(t, err)
	elapsed := make(chan struct{})
	time.AfterFunc(200*time.Millisecond, func() { close(elapsed) })
	claim := func(ctx context.Context, _ model.Route, _ normaliser.Key) (normaliser.Claimed, error) {
		select {
		case <-elapsed:
		case <-ctx.Done():
		}
		return normaliser.Claimed{Reply: normaliser.Rows{Columns: []normaliser.Column{{Name: "2"}}, Rows: [][]normaliser.Value{{Some("7")}}}}, nil
	}

	reply, err := statements.NewSession().Candidate(t.Context(), parse("SELECT 1 AS id"), claim)
	assert.NoError(t, err)

	rows, ok := reply.(normaliser.Rows)
	assert.True(t, ok)
	assert.Equal(t, [][]normaliser.Value{{Some("1")}}, rows.Rows)
}
