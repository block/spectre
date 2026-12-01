package normaliser

import (
	"strings"
	"unicode"

	"github.com/block/spectre/internal/model"
)

// statementRoute names statements that start with no keyword.
const statementRoute = model.Route("statement")

// RouteOf returns the leading keyword of a statement's text in upper case, which names it without values.
func RouteOf(text string) model.Route {
	trimmed := strings.TrimLeftFunc(text, func(r rune) bool { return unicode.IsSpace(r) || r == '(' })
	end := strings.IndexFunc(trimmed, func(r rune) bool { return !unicode.IsLetter(r) })
	if end < 0 {
		end = len(trimmed)
	}
	if end == 0 {
		return statementRoute
	}
	return model.Route(strings.ToUpper(trimmed[:end]))
}

// CommandRoute returns the route of a command that is a statement, or that selects a database as USE does.
// It is the route that a unit of the command would have.
func CommandRoute(command Command) model.Route {
	switch command := command.(type) {
	case Query:
		return RouteOf(command.Text())
	case UnparsedQuery:
		return RouteOf(command.SQL)
	case UseDatabase:
		return "USE"
	}
	return statementRoute
}
