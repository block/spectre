package script

import (
	. "github.com/alecthomas/types/optional"

	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/schema"
)

// Declarations are what scripts declare through the event binding, in declaration order.
type Declarations struct {
	// Handled are the reference event types whose runs are shadowed, from ingress.event.
	Handled []Handled
	// Triggered are the reference event types whose triggers pair, from egress.event.
	Triggered []Event
}

// Event is a reference event type, and how the candidate's events of its paired type compare.
type Event struct {
	Type string
	// Candidate is the candidate's event type, which is also the route triggers pair under.
	Candidate string
	// Payload is how both sides' payloads compare, and for a run, what the candidate receives.
	Payload Comparison
}

// Handled is a reference event type whose runs are shadowed.
type Handled struct {
	Event
	// Result says how a run's results compare. Without it, they compare as JSON of any shape.
	Result Option[Comparison]
}

// Comparison is how the reference's and the candidate's values compare.
type Comparison struct {
	// Compared is the type both sides' values are compared as.
	Compared schema.TypeRef
	// Map maps the reference's value to a Compared value. Without it, the value passes unchanged.
	Map Option[Mapping]
}

// Mapping is a script function from a value of type From to a value of type To.
type Mapping struct {
	// index finds the function among one runtime's callbacks.
	index int
	From  schema.TypeRef
	To    schema.TypeRef
}

func newMapping(index int, from, to schema.TypeRef) Mapping {
	return Mapping{index: index, From: from, To: to}
}

// function finds the mapping's function among one runtime's callbacks.
func (m Mapping) function(functions []sobek.Callable) (function sobek.Callable, ok bool) {
	if m.index < 0 || m.index >= len(functions) {
		return nil, false
	}
	return functions[m.index], true
}
