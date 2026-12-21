// Package exact pairs MySQL statements that are the same once parsed, in the same database.
//
// Comments, spacing, keyword case and quoting do not matter, but every value does. A candidate
// statement replays its reference statement's whole reply, without the database.
package exact

import (
	"context"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Normaliser pairs statements that parse to the same text in the same default database.
type Normaliser struct{}

// New returns a normaliser that pairs equal statements.
func New() Normaliser {
	return Normaliser{}
}

// NewSession starts a session with no default database.
func (n Normaliser) NewSession() normaliser.Session { //nolint:ireturn // Sessions are the contract's interface.
	return newSession()
}

// session tracks the default database of one connection.
type session struct {
	database string
}

func newSession() *session {
	return &session{}
}

// Reference offers a statement's reply under its text and default database. Selecting a database, or a statement
// that does not parse, offers nothing. A selection changes the database once the server accepts it.
func (s *session) Reference(_ context.Context, command normaliser.Command, reply normaliser.Reply) (normaliser.Offer, error) {
	if _, unparsed := command.(normaliser.UnparsedQuery); unparsed {
		return normaliser.Offer{}, nil
	}
	text, database, selects := pairing(command)
	if selects {
		if _, ok := reply.(normaliser.OK); ok {
			s.database = database
		}
		return normaliser.Offer{}, nil
	}
	return normaliser.Offer{Units: []normaliser.Unit{{Route: normaliser.CommandRoute(command), Key: s.key(text), Reply: reply}}}, nil
}

// Ignores is never true, as every statement pairs.
func (s *session) Ignores(context.Context, normaliser.Command) (bool, error) {
	return false, nil
}

// Candidate replays the reply of the same reference statement. Selecting a database
// is answered without one, and a statement that does not parse is not answered.
func (s *session) Candidate(ctx context.Context, command normaliser.Command, claim normaliser.Claim,
) (normaliser.Reply, error) { //nolint:ireturn // Replies are the contract's sum type.
	if unparsed, ok := command.(normaliser.UnparsedQuery); ok {
		return nil, normaliser.UnsupportedError{Route: normaliser.CommandRoute(unparsed), Reason: unparsed.Reason}
	}
	text, database, selects := pairing(command)
	if selects {
		s.database = database
		return normaliser.OK{}, nil
	}
	claimed, err := claim(ctx, normaliser.CommandRoute(command), s.key(text))
	return claimed.Reply, errors.WithStack(err)
}

// pairing returns the text a statement pairs by, or the database it selects.
func pairing(command normaliser.Command) (text, database string, selects bool) {
	if selected, ok := normaliser.SelectedDatabase(command); ok {
		return "", selected, true
	}
	switch command := command.(type) {
	case normaliser.UseDatabase, normaliser.UnparsedQuery:
	case normaliser.Query:
		return command.Text(), "", false
	}
	return "", "", false
}

// key is what pairs a statement: its text, and the database that unqualified names are in.
func (s *session) key(text string) normaliser.Key {
	return normaliser.Key{Database: s.database, Statement: text}
}
