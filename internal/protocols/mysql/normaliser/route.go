package normaliser

import (
	"strings"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"

	"github.com/block/spectre/internal/model"
)

// statementRoute names commands that are no statement, and statements whose digest is empty, such as a comment.
const statementRoute = model.Route("statement")

// Routes of statements that name a savepoint. Client stacks choose savepoint names, so a route never holds one.
const (
	setSavepointRoute        = model.Route("SAVEPOINT")
	releaseSavepointRoute    = model.Route("RELEASE SAVEPOINT")
	rollbackToSavepointRoute = model.Route("ROLLBACK TO SAVEPOINT")
)

// Digest returns a statement's text without its values, comments, optimiser hints or spacing, in lower case.
func Digest(sql string) string {
	return compactPunctuation(parser.Normalize(sql, "ON"))
}

// compactPunctuation removes the spaces Normalize puts around dots, before commas and inside parentheses.
// Normalize has replaced every value by then, so a space or punctuation inside a quoted name is the name's own.
func compactPunctuation(normalised string) string {
	var digest strings.Builder
	quoted := false
	for index := range len(normalised) {
		character := normalised[index]
		if character == '`' {
			// Normalize writes a backtick inside a name unescaped, so such a name may lose spaces, but always the same.
			quoted = !quoted
		}
		if !quoted && isSpaceAdjoiningPunctuation(normalised, index) {
			continue
		}
		digest.WriteByte(character)
	}
	return digest.String()
}

// isSpaceAdjoiningPunctuation reports whether the character at index is a space that follows a dot or an
// opening parenthesis, or precedes a dot, a comma or a closing parenthesis.
func isSpaceAdjoiningPunctuation(normalised string, index int) bool {
	if normalised[index] != ' ' {
		return false
	}
	follows := index > 0 && strings.IndexByte(".(", normalised[index-1]) >= 0
	precedes := index+1 < len(normalised) && strings.IndexByte(".,)", normalised[index+1]) >= 0
	return follows || precedes
}

// CommandRoute returns the digest of a command's statement, or USE for a command that selects a database.
// Statements that pair by the same text have the same route, so a parsed statement's is that of its tree.
func CommandRoute(command Command) model.Route {
	switch command := command.(type) {
	case Query:
		if route, ok := savepointRouteOf(command.Statement); ok {
			return route
		}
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

// savepointRouteOf returns the route of a statement that names a savepoint, whether or not it changes one.
func savepointRouteOf(statement ast.StmtNode) (route model.Route, ok bool) {
	switch statement := statement.(type) {
	case *ast.SavepointStmt:
		return setSavepointRoute, true
	case *ast.ReleaseSavepointStmt:
		return releaseSavepointRoute, true
	case *ast.RollbackStmt:
		return rollbackToSavepointRoute, statement.SavepointName != ""
	}
	return "", false
}
