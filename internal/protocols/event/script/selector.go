package script

import (
	. "github.com/alecthomas/types/optional"
)

// Selector selects the events of a reference type, and says how the candidate sees them.
type Selector struct {
	// Type is the reference's event type.
	Type string
	// Candidate is the candidate's event type, when pairs names one.
	Candidate Option[string]
	// Translate says what the candidate receives of a run, when payload names a function.
	Translate Option[Translation]
}

func newSelector(eventType string) (Selector, error) {
	return Selector{Type: eventType}, nil
}
