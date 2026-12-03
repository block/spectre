package proxy

import (
	"maps"
	"sync"

	"github.com/block/spectre/internal/model"
)

// RequestCounter counts each side's requests through each proxy, by protocol and
// route. It is safe for concurrent use.
type RequestCounter struct {
	mu       sync.Mutex
	requests model.Requests
}

// NewRequestCounter returns a counter that has counted no requests.
func NewRequestCounter() *RequestCounter {
	return &RequestCounter{}
}

// CountRequest counts one request from side on a protocol's route. Once a
// protocol's direction tracks its most routes, requests to new routes count as other.
func (c *RequestCounter) CountRequest(direction model.Direction, side model.Side, protocol model.Protocol, route model.Route) {
	c.mu.Lock()
	defer c.mu.Unlock()
	protocols := &c.requests.Ingress
	if direction == model.Egress {
		protocols = &c.requests.Egress
	}
	if len(*protocols) == 0 {
		*protocols = map[model.Protocol]model.RouteRequests{}
	}
	counted := (*protocols)[protocol]
	if len(counted.Routes) == 0 {
		counted.Routes = map[model.Route]model.SideCounts{}
	}
	if counts, ok := counted.Routes[route]; ok || len(counted.Routes) < maxCountedRoutes {
		counted.Routes[route] = counts.Added(side)
	} else {
		counted.Other = counted.Other.Added(side)
	}
	(*protocols)[protocol] = counted
}

// Requests returns the requests counted so far.
func (c *RequestCounter) Requests() model.Requests {
	c.mu.Lock()
	defer c.mu.Unlock()
	return model.Requests{Ingress: cloneProtocols(c.requests.Ingress), Egress: cloneProtocols(c.requests.Egress)}
}

func cloneProtocols(protocols map[model.Protocol]model.RouteRequests) map[model.Protocol]model.RouteRequests {
	cloned := maps.Clone(protocols)
	for protocol, requests := range cloned {
		requests.Routes = maps.Clone(requests.Routes)
		cloned[protocol] = requests
	}
	return cloned
}
