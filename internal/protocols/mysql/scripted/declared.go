package scripted

import (
	"slices"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

const (
	// ignoreMethod is the method that declares a statement the reference may run outside any request.
	ignoreMethod = "ignore"
	// optionalMethod is the method that declares a statement the candidate may leave out.
	optionalMethod = "optional"
)

// Ignored are the statements that the reference may run outside any request. Its zero value ignores none.
type Ignored struct {
	statementSet
}

// newIgnored reads the patterns of ignored statements, each of which must be one statement.
func newIgnored(texts ...string) (Ignored, error) {
	read, err := newStatementSet(ignoreMethod, texts)
	return Ignored{statementSet: read}, err
}

// Optional are the statements that the candidate may leave out. Its zero value has none.
type Optional struct {
	statementSet
}

// newOptional reads the patterns of optional statements, each of which must be one statement.
func newOptional(texts ...string) (Optional, error) {
	read, err := newStatementSet(optionalMethod, texts)
	return Optional{statementSet: read}, err
}

// statementSet is the digests of declared statement patterns.
type statementSet struct {
	digests []string
}

// newStatementSet reads the patterns that a method declared, each of which must be one statement.
func newStatementSet(method string, texts []string) (statementSet, error) {
	parser := normaliser.NewParser()
	digests := make([]string, 0, len(texts))
	for _, text := range texts {
		commands := parser.Parse(text)
		if _, ok := commands[0].(normaliser.Query); !ok || len(commands) != 1 {
			return statementSet{}, errors.Errorf("read egress.mysql.%s(%q).%s(): pattern is not one statement", statementMethod, text, method)
		}
		digests = append(digests, commands[0].(normaliser.Query).Digest())
	}
	return statementSet{digests: digests}, nil
}

// Matches reports whether a command is a statement that matches a declared pattern.
func (s statementSet) Matches(command normaliser.Command) bool {
	query, ok := command.(normaliser.Query)
	return ok && len(s.digests) > 0 && slices.Contains(s.digests, query.Digest())
}
