package model

import "maps"

// Side names the service that sent a request through a proxy.
type Side string

const (
	// Reference is the service that answers real traffic.
	Reference Side = "reference"
	// Candidate is the service that receives a mirror of it.
	Candidate Side = "candidate"
)

// SideCounts counts requests from each side.
type SideCounts struct {
	Reference uint64 `json:"reference,omitzero"`
	Candidate uint64 `json:"candidate,omitzero"`
}

// Added returns the counts with one more request from side.
func (s SideCounts) Added(side Side) SideCounts {
	switch side {
	case Reference:
		s.Reference++
	case Candidate:
		s.Candidate++
	}
	return s
}

// RouteRequests counts one proxy's requests on each route.
type RouteRequests struct {
	Routes map[Route]SideCounts `json:"routes,omitempty"`
	// Other counts requests to routes beyond the most a mirror counts.
	Other SideCounts `json:"other,omitzero"`
}

// Equal reports whether both count the same requests.
func (r RouteRequests) Equal(other RouteRequests) bool {
	return r.Other == other.Other && maps.Equal(r.Routes, other.Routes)
}

// Requests counts the requests each side sent through a mirror's proxies while
// they mirrored, in one run, by protocol, whether or not they were compared.
type Requests struct {
	Ingress map[Protocol]RouteRequests `json:"ingress,omitempty"`
	Egress  map[Protocol]RouteRequests `json:"egress,omitempty"`
}

func (Requests) update() {}

// Equal reports whether both count the same requests.
func (r Requests) Equal(other Requests) bool {
	return maps.EqualFunc(r.Ingress, other.Ingress, RouteRequests.Equal) &&
		maps.EqualFunc(r.Egress, other.Egress, RouteRequests.Equal)
}
