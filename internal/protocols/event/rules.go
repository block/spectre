package event

import (
	"maps"
	"slices"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/schema"
	"github.com/block/spectre/internal/state"
)

// rules index the events that scripts declared through the event binding.
type rules struct {
	// handled are the ingress.event rules by reference type.
	handled map[string]script.Handled
	// triggered are the egress.event rules by reference type.
	triggered map[string]script.Event
	// compared types each trigger route's payloads, for the egress.event rules.
	compared map[model.Route]schema.TypeRef
}

func newRules(declared script.Declarations) rules {
	r := rules{handled: map[string]script.Handled{}, triggered: map[string]script.Event{}, compared: map[model.Route]schema.TypeRef{}}
	for _, handled := range declared.Handled {
		r.handled[handled.Type] = handled
	}
	for _, event := range declared.Triggered {
		r.triggered[event.Type] = event
		r.compared[model.Route(event.Candidate)] = event.Payload.Compared
	}
	return r
}

// handledEvent is the ingress.event rule for a reference type.
func (r rules) handledEvent(eventType string) (handled script.Handled, ok bool) {
	handled, ok = r.handled[eventType]
	return handled, ok
}

// triggeredEvent is the egress.event rule for a reference type.
func (r rules) triggeredEvent(eventType string) (event script.Event, ok bool) {
	event, ok = r.triggered[eventType]
	return event, ok
}

// route is the route the reference's triggers of eventType pair under: the candidate's type.
func (r rules) route(eventType string) model.Route {
	if event, ok := r.triggered[eventType]; ok {
		return model.Route(event.Candidate)
	}
	return model.Route(eventType)
}

// comparedType is the type a trigger route's payloads are compared as, if the scripts declared one.
func (r rules) comparedType(route model.Route) Option[schema.TypeRef] {
	typeName, ok := r.compared[route]
	if !ok {
		return None[schema.TypeRef]()
	}
	return Some(typeName)
}

// stateType is an ingress[event] type that a migration state node lists.
type stateType struct {
	node     string
	migrated bool
}

// stateTypes maps the ingress[event] types of each node to the node.
func stateTypes(migration Option[[]state.KindNode]) Option[map[string]stateType] {
	nodes, ok := migration.Get()
	if !ok {
		return None[map[string]stateType]()
	}
	types := map[string]stateType{}
	for _, node := range nodes {
		for _, eventType := range slices.Sorted(maps.Keys(node.Settings["types"])) {
			types[eventType] = stateType{node: node.ID, migrated: node.Migrated}
		}
	}
	return Some(types)
}
