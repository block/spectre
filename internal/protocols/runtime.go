package protocols

import (
	"maps"
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
	"github.com/block/spectre/internal/spool"
	"github.com/block/spectre/internal/state"
)

// Runtime is what the mirror shares with a provider. It holds only the
// provider's own protocol, so a provider cannot reach another's traffic.
type Runtime struct {
	Schema  *schema.Schema
	Scripts *comparison.Scripts
	// Sockets are the sockets whose policies the provider serves, by name.
	Sockets map[string]Socket
	// Ingresses are the ingresses of the provider's protocol, by name.
	Ingresses map[string]Ingress
	// Ingress and Egress are present for each direction that the provider's Kinds name.
	Ingress Option[Side]
	Egress  Option[Side]
}

// OnlySocket returns a provider's socket, for a provider that serves at most one.
// More than one is an error.
func OnlySocket(sockets map[string]Socket) (Option[NamedSocket], error) {
	name, socket, found, err := only("socket", sockets)
	if err != nil || !found {
		return None[NamedSocket](), err
	}
	return Some(NamedSocket{Name: name, Socket: socket}), nil
}

// only returns the one table of tables, if there is one. More than one is an error.
func only[T any](kind string, tables map[string]T) (name string, table T, found bool, err error) {
	names := slices.Sorted(maps.Keys(tables))
	switch len(names) {
	case 0:
		return "", table, false, nil
	case 1:
		return names[0], tables[names[0]], true, nil
	default:
		return "", table, false, errors.Errorf("serves one %s, but has %ss %s", kind, kind, strings.Join(names, ", "))
	}
}

// QuarantineStatus reports the quarantine in effect, if any.
type QuarantineStatus interface {
	QuarantineStatus() Option[model.Quarantine]
}

// Side is one direction's shared machinery: the engine's points for this
// protocol, the candidate admission every protocol shares, and readiness.
type Side struct {
	Reference engine.Acceptor
	Candidate engine.Acceptor
	// Bypassed counts reference requests that the provider sends without Reference.
	Bypassed engine.Bypassed
	// Candidates admits candidate work, and the mirror stops it before the provider.
	Candidates *proxy.Candidates
	// Quarantiner quarantines the candidate. Ingress reasons name the migration
	// state node that owns their route, which Candidates alone would not.
	Quarantiner engine.Quarantiner
	// Quarantines reports a quarantine in either direction, after which the candidate gets no traffic.
	Quarantines QuarantineStatus
	// Health is this provider's own readiness, which it sets. The mirror combines all providers' handlers.
	Health *health.Handler
	// Nodes are the migration-state nodes with this kind, when the mirror has a state.
	Nodes Option[[]state.KindNode]
	// Spools holds bodies too large for memory. Every protocol and direction shares its budgets.
	Spools *spool.Store
	// SourceResponse is the type that replacements read an endpoint's responses as.
	// It is None for every ingress route.
	SourceResponse func(route model.Route) Option[schema.TypeRef]
}
