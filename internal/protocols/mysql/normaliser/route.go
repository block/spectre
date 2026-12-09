package normaliser

import (
	"github.com/pingcap/tidb/pkg/parser"

	"github.com/block/spectre/internal/model"
)

// statementRoute names commands that are no statement, and statements whose digest is empty, such as a comment.
const statementRoute = model.Route("statement")

// Digest returns a statement's text without its values, comments, optimiser hints or spacing, in lower case.
func Digest(sql string) string {
	return parser.Normalize(sql, "ON")
}

// CommandRoute returns the digest of a command's statement, or USE for a command that selects a database.
// Statements that pair by the same text have the same route, so a parsed statement's is that of its tree.
func CommandRoute(command Command) model.Route {
	switch command := command.(type) {
	case Query:
		return routeOf(Digest(command.restoredWithoutCharsets()))
	case UnparsedQuery:
		return routeOf(Digest(command.SQL))
	case UseDatabase:
		return "USE"
	}
	return statementRoute
}

func routeOf(digest string) model.Route {
	if digest == "" {
		return statementRoute
	}
	return model.Route(digest)
}
