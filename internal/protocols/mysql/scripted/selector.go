package scripted

import (
	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Selector selects the statements that normalise like a pattern's statement: values, comments,
// spacing, case and quoted names do not matter.
type Selector struct {
	// Text is the pattern as the script wrote it, with "?" in place of each value.
	Text   string
	Digest string
	// Replacement reports that a replacement names the pattern, so its statements pair by pattern and values.
	Replacement bool
}

// newSelector reads a pattern, which must be one statement.
func newSelector(parser *normaliser.Parser, text string) (Selector, error) {
	commands := parser.Parse(text)
	query, ok := commands[0].(normaliser.Query)
	if !ok || len(commands) != 1 {
		return Selector{}, errors.Errorf("pattern %q is not one statement", text)
	}
	return Selector{Text: text, Digest: query.Digest()}, nil
}

// Selects reports whether a statement with the digest matches the pattern.
func (s Selector) Selects(digest string) bool {
	return s.Digest == digest
}
