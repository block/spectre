package mysql

import (
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/session"
)

type transactionPrefix struct{}

func (transactionPrefix) Prefix() string { return "transaction" }

// transactionID names one reference transaction, so a candidate transaction claims
// only its replies once it has claimed one.
type transactionID struct {
	typeid.TypeID[transactionPrefix]
}

func newTransactionID() transactionID {
	return typeid.Must(typeid.New[transactionID]())
}

// pairing is what egress pairs a unit by: its key and session, within the transaction it ran in.
type pairing struct {
	Key normaliser.Key `json:"key"`
	// Context is the session that a data statement ran under.
	Context Option[session.Context] `json:"context,omitzero"`
	// Outcome pairs a statement that ends its transaction by how it ends it, whatever the statement.
	Outcome Option[session.Outcome] `json:"outcome,omitzero"`
	// Savepoint pairs a savepoint statement by the depth of the savepoint it names, whatever its name.
	Savepoint Option[int] `json:"savepoint,omitzero"`
	// Opens pairs the first unit of a transaction only with the first unit of another.
	Opens bool `json:"opens,omitzero"`
	// Transaction pairs a unit only with units of the same transaction.
	Transaction Option[transactionID] `json:"transaction,omitzero"`
}

// Routes of statements that pair by what they do to their transaction, rather than by their text.
const (
	commitRoute              = model.Route("COMMIT")
	rollbackRoute            = model.Route("ROLLBACK")
	savepointRoute           = model.Route("SAVEPOINT")
	releaseSavepointRoute    = model.Route("RELEASE SAVEPOINT")
	rollbackToSavepointRoute = model.Route("ROLLBACK TO SAVEPOINT")
)

// pairedBy returns the route and pairing of a statement's unit. Client stacks end transactions and name
// savepoints in different ways, so such statements pair by their effect, in their default database.
func pairedBy(statement session.Statement, route model.Route, by pairing) (model.Route, pairing) {
	by.Context = statement.Context
	if outcome, ends := statement.Ends.Get(); ends {
		by.Key, by.Outcome = normaliser.Key{Database: by.Key.Database}, Some(outcome)
	}
	if change, ok := statement.Savepoint.Get(); ok {
		by.Key, by.Savepoint = normaliser.Key{Database: by.Key.Database}, Some(change.Depth)
	}
	return routeOf(statement.Ends, statement.Savepoint, route), by
}

// routeOf returns the route of a statement, given that of its text. One that pairs by its effect on its
// transaction is routed by that effect, so its route never holds a savepoint's name.
func routeOf(ends Option[session.Outcome], savepoint Option[session.SavepointChange], route model.Route) model.Route {
	if outcome, ok := ends.Get(); ok {
		if outcome == session.Rollback {
			return rollbackRoute
		}
		return commitRoute
	}
	if change, ok := savepoint.Get(); ok {
		switch change.Action {
		case session.SetSavepoint:
			return savepointRoute
		case session.ReleaseSavepoint:
			return releaseSavepointRoute
		case session.RollbackToSavepoint:
			return rollbackToSavepointRoute
		}
	}
	return route
}

// scopedUnit is a reference unit, the request and pairing egress pairs it by, and the
// transaction it names to the candidate that claims it, if any.
type scopedUnit struct {
	normaliser.Unit
	requestID Option[engine.RequestID]
	pairing   pairing
	names     Option[transactionID]
	// optional reports that the candidate may leave the unit's statement out.
	optional bool
}

// requests follows which request each of a connection's transactions belongs to. A transaction belongs to
// the request that its statements name, so it is also the request of its statements that name none.
type requests struct {
	transaction Option[session.Transaction]
	requestID   Option[engine.RequestID]
}

// next returns the request of a statement with span, given the request it names, if any. One inside a
// transaction that names none takes the transaction's, and one that names another fails.
func (r *requests) next(span session.Span, named Option[engine.RequestID]) (Option[engine.RequestID], error) {
	transaction, isInside := span.Transaction.Get()
	if isInside {
		r.track(transaction)
	}
	id, ok := named.Get()
	switch {
	case !ok && isInside:
		return r.requestID, nil
	case !ok:
		return None[engine.RequestID](), nil
	}
	// A transaction that outlives its request, such as one left open on a pooled connection, names two.
	if current, known := r.requestID.Get(); isInside && known && current != id {
		return None[engine.RequestID](), errors.New("transaction carries conflicting SPECTRE request IDs")
	}
	if opened, open := span.After.Get(); open {
		r.track(opened)
		r.requestID = named
	}
	return named, nil
}

// track forgets the request of a transaction other than the one given.
func (r *requests) track(transaction session.Transaction) {
	if current, ok := r.transaction.Get(); !ok || current != transaction {
		r.transaction, r.requestID = Some(transaction), None[engine.RequestID]()
	}
}

// referenceTransactions keys the units of a reference connection's transactions by the
// transaction that each statement ran in.
type referenceTransactions struct {
	requests requests
	// current is the transaction whose units are named, and the ID that names it.
	current Option[session.Transaction]
	id      transactionID
	// named is whether a unit has named the current transaction to the candidate.
	named bool
}

func newReferenceTransactions() *referenceTransactions {
	return &referenceTransactions{}
}

// follow follows a statement whose units are not offered, and returns the request it belongs to, or why it has
// no request when its transaction names another.
func (r *referenceTransactions) follow(span session.Span, named Option[engine.RequestID],
) (Option[engine.RequestID], error) {
	return r.requests.next(span, named)
}

// scope returns a statement's request and units keyed by it and their transaction, or why it has no request. A
// transaction's first unit pairs with any first one and names it; an optional one before it names nothing.
func (r *referenceTransactions) scope(span session.Span, named Option[engine.RequestID], optional bool,
	units func(requestID Option[engine.RequestID]) []normaliser.Unit,
) (Option[engine.RequestID], []scopedUnit, error) {
	requestID, err := r.requests.next(span, named)
	offered := units(requestID)
	scoped := make([]scopedUnit, 0, len(offered))
	inside, isInside := span.Transaction.Get()
	if !isInside {
		for _, unit := range offered {
			scoped = append(scoped, scopedUnit{Unit: unit, requestID: requestID, pairing: pairing{Key: unit.Key}, optional: optional})
		}
		return requestID, scoped, err
	}
	if current, ok := r.current.Get(); !ok || current != inside {
		r.current, r.id, r.named = Some(inside), newTransactionID(), false
	}
	for _, unit := range offered {
		by, names := pairing{Key: unit.Key, Transaction: Some(r.id)}, None[transactionID]()
		if !r.named {
			by = pairing{Key: unit.Key, Opens: true}
			if !optional {
				r.named, names = true, Some(r.id)
			}
		}
		scoped = append(scoped, scopedUnit{Unit: unit, requestID: requestID, pairing: by, names: names, optional: optional})
	}
	return requestID, scoped, err
}

// candidateTransactions keys a candidate connection's claims by the request the current
// command belongs to, and the reference transaction that its transaction pairs with, once a claimed reply names one.
type candidateTransactions struct {
	requests requests
	// current is the transaction that the current statement runs in, if any.
	current Option[session.Transaction]
	request Option[engine.RequestID]
	// claims is the reference transaction that the current transaction pairs with, once known.
	claims Option[transactionID]
}

func newCandidateTransactions() *candidateTransactions {
	return &candidateTransactions{}
}

// next follows the statement whose units are claimed next, which names a request, if any, and returns why
// the statement has no request when its transaction names another.
func (c *candidateTransactions) next(span session.Span, named Option[engine.RequestID]) error {
	requestID, err := c.requests.next(span, named)
	inside, isInside := span.Transaction.Get()
	if current, ok := c.current.Get(); !isInside || !ok || current != inside {
		c.claims = None[transactionID]()
	}
	c.current, c.request = span.Transaction, requestID
	return err
}

// requestID is the request that the current statement belongs to, if any.
func (c *candidateTransactions) requestID() Option[engine.RequestID] {
	return c.request
}

// key is what to claim a unit of the current statement by.
func (c *candidateTransactions) key(key normaliser.Key) pairing {
	if !c.current.Ok() {
		return pairing{Key: key}
	}
	if id, bound := c.claims.Get(); bound {
		return pairing{Key: key, Transaction: Some(id)}
	}
	return pairing{Key: key, Opens: true}
}

// claimed pairs the rest of the transaction with the reference transaction a claimed reply names.
func (c *candidateTransactions) claimed(names Option[transactionID]) {
	if _, bound := c.claims.Get(); !bound && c.current.Ok() {
		c.claims = names
	}
}
