package event

import (
	"maps"
	"slices"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/event/script"
	"github.com/block/spectre/internal/schema"
	"github.com/block/spectre/internal/state"
)

// eventRules are the rules that scripts declared through the event binding.
type eventRules struct {
	declared script.Declarations
	plans    map[model.Direction]rules.Plan[script.Selector]
	// routes are the candidate types that egress types pair under, from the first pairs of each.
	routes map[string]string
}

func newRules(declared script.Declarations) eventRules {
	routes := map[string]string{}
	for _, rule := range declared.Egress.Rules {
		if candidate, paired := rule.Selector.Candidate.Get(); paired && routes[rule.Selector.Type] == "" {
			routes[rule.Selector.Type] = candidate
		}
	}
	return eventRules{declared: declared, routes: routes, plans: map[model.Direction]rules.Plan[script.Selector]{
		model.Ingress: rules.NewPlan(declared.Ingress.Rules), model.Egress: rules.NewPlan(declared.Egress.Rules),
	}}
}

// plan is the execution plan for a direction's traffic.
func (r eventRules) plan(direction model.Direction) rules.Plan[script.Selector] {
	return r.plans[direction]
}

// of returns the rules of a direction.
func (r eventRules) of(direction model.Direction) []rules.Rule[script.Selector] {
	if direction == model.Ingress {
		return r.declared.Ingress.Rules
	}
	return r.declared.Egress.Rules
}

// selects returns whether a rule selects the events of a type from a side. A run's results are
// selected by the reference's type on both sides, and triggers by each side's own type.
func (r eventRules) selects(chosen selection) func(selector script.Selector) bool {
	if chosen.Direction == model.Egress && chosen.Side == model.Candidate {
		return func(selector script.Selector) bool { return r.pairedType(selector.Type) == chosen.EventType }
	}
	return func(selector script.Selector) bool { return selector.Type == chosen.EventType }
}

// deciding is the first rule that selects events of a type from a side and is not a map rule, or a
// match rule when there is none.
func (r eventRules) deciding(chosen selection) rules.Rule[script.Selector] {
	selects := r.selects(chosen)
	for _, rule := range r.of(chosen.Direction) {
		if _, maps := rule.Action.(rules.ActionMap); !maps && selects(rule.Selector) {
			return rule
		}
	}
	return rules.Rule[script.Selector]{Action: rules.ActionMatch{}}
}

// scripted reports whether a direction's rules may call a script function: to resolve events, to
// translate a payload, or to compare.
func (r eventRules) scripted(direction model.Direction) bool {
	declared := r.of(direction)
	return r.plans[direction].Scripted() || slices.ContainsFunc(declared, func(rule rules.Rule[script.Selector]) bool {
		compare, compares := rule.Action.(rules.ActionCompare)
		return rule.Selector.Translate.Ok() || (compares && compare.Callback.Ok())
	})
}

// shadowed reports whether a reference type has an ingress rule, so its runs are shadowed.
func (r eventRules) shadowed(eventType string) bool {
	return slices.ContainsFunc(r.declared.Ingress.Rules, func(rule rules.Rule[script.Selector]) bool {
		return rule.Selector.Type == eventType
	})
}

// delivery is the type the candidate receives a run as, and how it translates the payload. The
// first rule of the type that names each decides it.
func (r eventRules) delivery(eventType string) (candidate string, translation Option[script.Translation]) {
	candidate = eventType
	paired := false
	for _, rule := range r.declared.Ingress.Rules {
		if rule.Selector.Type != eventType {
			continue
		}
		if named, ok := rule.Selector.Candidate.Get(); ok && !paired {
			candidate, paired = named, true
		}
		if !translation.Ok() {
			translation = rule.Selector.Translate
		}
	}
	return candidate, translation
}

// ignoredResults says why a run's results are not compared, if its deciding rule ignores them.
func (r eventRules) ignoredResults(eventType string) Option[string] {
	if _, ignored := r.deciding(selection{Direction: model.Ingress, Side: model.Reference, EventType: eventType}).Action.(rules.ActionIgnore); ignored {
		return Some(ignoredResult)
	}
	return None[string]()
}

// pairedType is the type the candidate's triggers pair with a reference type under.
func (r eventRules) pairedType(eventType string) string {
	if candidate, ok := r.routes[eventType]; ok {
		return candidate
	}
	return eventType
}

// route is the route the reference's triggers of eventType pair under: the candidate's type.
func (r eventRules) route(eventType string) model.Route {
	return model.Route(r.pairedType(eventType)) //nolint:typeboundary // Routes are event types.
}

// types are the types that the rules name, which the schema must declare.
func (r eventRules) types() []schema.TypeRef {
	named := []schema.TypeRef{}
	for _, direction := range []model.Direction{model.Ingress, model.Egress} {
		for _, rule := range r.of(direction) {
			named = append(named, actionTypes(rule.Action)...)
			if translation, ok := rule.Selector.Translate.Get(); ok {
				named = append(named, translation.From, translation.To)
			}
		}
	}
	return named
}

// actionTypes are the type names that a rule's action was declared with.
func actionTypes(action rules.Action) []schema.TypeRef {
	switch action := action.(type) {
	case rules.ActionMap:
		return action.Types
	case rules.ActionMatch:
		return action.Types
	case rules.ActionCompare:
		return action.Types
	case rules.ActionIgnore, rules.ActionCombine, rules.ActionSplit:
	}
	return nil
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
