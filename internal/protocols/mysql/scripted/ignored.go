package scripted

import (
	"slices"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// ignoreMethod is the method that declares a statement the reference may run outside any request.
const ignoreMethod = "ignore"

// Ignored are the statements that the reference may run outside any request. Its zero value ignores none.
type Ignored struct {
	digests []string
}

// NewIgnored reads the patterns of ignored statements, each of which must be one statement.
func NewIgnored(texts ...string) (Ignored, error) {
	statements := normaliser.NewParser()
	digests := make([]string, 0, len(texts))
	for _, text := range texts {
		commands := statements.Parse(text)
		if _, ok := commands[0].(normaliser.Query); !ok || len(commands) != 1 {
			return Ignored{}, errors.Errorf("read egress.mysql.%s(%q).%s(): pattern is not one statement", statementMethod, text, ignoreMethod)
		}
		digests = append(digests, digest(text))
	}
	return Ignored{digests: digests}, nil
}

// Matches reports whether a command is a statement that matches an ignored pattern.
func (i Ignored) Matches(command normaliser.Command) bool {
	query, ok := command.(normaliser.Query)
	return ok && len(i.digests) > 0 && slices.Contains(i.digests, digest(query.SQL))
}
