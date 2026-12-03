package proxy_test

import (
	"fmt"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/proxy"
)

func TestCallCounterCountsBeyondItsRoutesAsOther(t *testing.T) {
	counter := proxy.NewCallCounter()
	assert.Equal(t, model.Calls{}, counter.Calls())
	expected := model.Calls{Routes: map[model.Route]uint64{}, Other: 2}
	for i := range 100 {
		route := model.Route(fmt.Sprintf("GET /v1/users/%d", i))
		counter.Count(route)
		expected.Routes[route] = 1
	}
	counter.Count("GET /v1/users/0")
	expected.Routes["GET /v1/users/0"] = 2
	counter.Count("GET /v1/users/100")
	counter.Count("GET /v1/users/101")
	assert.Equal(t, expected, counter.Calls())
}

func TestRequestCounterCountsEachProtocolBeyondItsRoutesAsOther(t *testing.T) {
	counter := proxy.NewRequestCounter()
	assert.Equal(t, model.Requests{}, counter.Requests())
	routes := map[model.Route]model.SideCounts{}
	for i := range 100 {
		route := model.Route(fmt.Sprintf("GET /v1/users/%d", i))
		counter.CountRequest(model.Ingress, model.Reference, "http", route)
		routes[route] = model.SideCounts{Reference: 1}
	}
	counter.CountRequest(model.Ingress, model.Candidate, "http", "GET /v1/users/0")
	routes["GET /v1/users/0"] = model.SideCounts{Reference: 1, Candidate: 1}
	counter.CountRequest(model.Ingress, model.Candidate, "http", "GET /v1/users/100")
	counter.CountRequest(model.Egress, model.Reference, "mysql", "SELECT")
	counter.CountRequest(model.Egress, model.Candidate, "http", "GET forecasts.example/v1/forecasts/{location}")
	assert.Equal(t, model.Requests{
		Ingress: map[model.Protocol]model.RouteRequests{"http": {Routes: routes, Other: model.SideCounts{Candidate: 1}}},
		Egress: map[model.Protocol]model.RouteRequests{
			"mysql": {Routes: map[model.Route]model.SideCounts{"SELECT": {Reference: 1}}},
			"http":  {Routes: map[model.Route]model.SideCounts{"GET forecasts.example/v1/forecasts/{location}": {Candidate: 1}}},
		},
	}, counter.Requests())
}
