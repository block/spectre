package http_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/block/spectre/internal/descriptors"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	httpprotocol "github.com/block/spectre/internal/protocols/http"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/state"
)

type requestView struct {
	Method string
	Path   string
	Query  string
	Header string
	Body   string
}

type forwardingView struct {
	Host           string
	Target         string
	Forwarded      string
	ForwardedFor   string
	ForwardedHost  string
	ForwardedPort  string
	ForwardedProto string
	RealIP         string
}

func TestForwardsRequestToBothBackends(t *testing.T) {
	referenceRequests := make(chan requestView, 1)
	candidateRequests := make(chan requestView, 1)
	candidateReceived := make(chan struct{})
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		candidateRequests <- readRequest(t, request)
		close(candidateReceived)
		writer.Header().Set("X-Backend", "candidate")
		writer.WriteHeader(http.StatusTeapot)
		_, err := writer.Write([]byte("candidate response"))
		assert.NoError(t, err)
	}))
	t.Cleanup(candidate.Close)
	reference := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		referenceRequests <- readRequest(t, request)
		<-candidateReceived
		writer.Header().Set("X-Backend", "reference")
		writer.WriteHeader(http.StatusCreated)
		_, err := writer.Write([]byte("reference response"))
		assert.NoError(t, err)
	}))
	t.Cleanup(reference.Close)

	handler := newTestHandler(t, reference.URL, candidate.URL)
	serveIngress(t.Context(), t, handler)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	request, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/items?mode=full", strings.NewReader("request body"))
	assert.NoError(t, err)
	request.Header.Set("X-Test", "mirror-me")
	response, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	assert.NoError(t, err)

	expectedRequest := requestView{
		Method: http.MethodPost,
		Path:   "/v1/items",
		Query:  "mode=full",
		Header: "mirror-me",
		Body:   "request body",
	}
	assert.Equal(t, expectedRequest, <-referenceRequests)
	assert.Equal(t, expectedRequest, <-candidateRequests)
	assert.Equal(t, http.StatusCreated, response.StatusCode)
	assert.Equal(t, "reference", response.Header.Get("X-Backend"))
	assert.Equal(t, "reference response", string(responseBody))
}

// clientRequestBaggage is a request ID a client sends, which ingress never trusts.
const clientRequestBaggage = "spectre_request_id=srid_01jx0000000000000000000000"

func TestPassesOneRequestIDToBothBackends(t *testing.T) {
	baggage := make(chan []string, 2)
	backend := func(writer http.ResponseWriter, request *http.Request) {
		baggage <- request.Header.Values("Baggage")
		_, _ = io.Copy(io.Discard, request.Body)
		writer.WriteHeader(http.StatusOK)
	}
	candidate := httptest.NewServer(http.HandlerFunc(backend))
	t.Cleanup(candidate.Close)
	reference := httptest.NewServer(http.HandlerFunc(backend))
	t.Cleanup(reference.Close)
	for name, test := range map[string]struct {
		header http.Header
		others []string
	}{
		"KeepsOtherMembers": {
			header: http.Header{"Baggage": {"tenant=a, " + clientRequestBaggage, "user=b"}},
			others: []string{"tenant=a", "user=b"},
		},
		// A client may name baggage as hop-by-hop, which drops its own members but never the ID.
		"ConnectionNamesBaggage": {
			header: http.Header{"Baggage": {"tenant=a, " + clientRequestBaggage}, "Connection": {"baggage"}},
			others: []string{},
		},
	} {
		t.Run(name, func(t *testing.T) {
			// The request is undeclared, so its comparison quarantines the candidate, and each needs its own ingress.
			handler := newTestHandler(t, reference.URL, candidate.URL)
			serveIngress(t.Context(), t, handler)
			request := httptest.NewRequest(http.MethodGet, "http://proxy.example/v1/items", nil)
			request.Header = test.header

			handler.ServeHTTP(httptest.NewRecorder(), request)

			first, second := <-baggage, <-baggage
			assert.Equal(t, first, second)
			assert.Equal(t, 1, len(first))
			members := strings.Split(first[0], ",")
			assert.Equal(t, test.others, members[:len(members)-1])
			assert.True(t, strings.HasPrefix(members[len(members)-1], "spectre_request_id=srid_"))
			assert.NotEqual(t, clientRequestBaggage, members[len(members)-1])
		})
	}
}

func TestUsesConfiguredH2CProtocol(t *testing.T) {
	referenceProtocol := make(chan int, 1)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	protocols := new(http.Protocols)
	protocols.SetUnencryptedHTTP2(true)
	referenceServer := &http.Server{
		Handler: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			referenceProtocol <- request.ProtoMajor
			writer.WriteHeader(http.StatusNoContent)
		}),
		Protocols: protocols,
	}
	go func() {
		if err := referenceServer.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve h2c backend: %v", err)
		}
	}()
	t.Cleanup(func() { assert.NoError(t, referenceServer.Close()) })
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(candidate.Close)
	config := newTestConfig(t, "h2c://"+listener.Addr().String(), candidate.URL)
	transport := httpservice.NewTransport(config.TransportConfig)
	t.Cleanup(transport.CloseIdleConnections)
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)

	response, err := http.Get(proxy.URL)
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, response.StatusCode)
	assert.NoError(t, response.Body.Close())
	select {
	case protocol := <-referenceProtocol:
		assert.Equal(t, 2, protocol)
	case <-time.After(time.Second):
		t.Fatal("h2c backend did not receive request")
	}
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestForwardsToUnixSocketBackends(t *testing.T) {
	dir := shortSocketDir(t)
	referenceSocket := filepath.Join(dir, "reference.sock")
	candidateSocket := filepath.Join(dir, "candidate.sock")
	candidateReceived := make(chan requestView, 1)
	serveUnix(t, candidateSocket, http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		candidateReceived <- readRequest(t, request)
		writer.Header().Set("X-Backend", "candidate")
		writer.WriteHeader(http.StatusTeapot)
		_, err := writer.Write([]byte("candidate response"))
		assert.NoError(t, err)
	}))
	serveUnix(t, referenceSocket, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-Backend", "reference")
		writer.WriteHeader(http.StatusCreated)
		_, err := writer.Write([]byte("reference response"))
		assert.NoError(t, err)
	}))

	config := newTestConfig(t, "http+unix:"+referenceSocket, "http+unix:"+candidateSocket)
	transport := httpservice.NewTransport(config.TransportConfig)
	t.Cleanup(transport.CloseIdleConnections)
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)

	request, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/items?mode=full", strings.NewReader("request body"))
	assert.NoError(t, err)
	request.Header.Set("X-Test", "mirror-me")
	response, err := http.DefaultClient.Do(request)
	assert.NoError(t, err)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	assert.NoError(t, err)

	assert.Equal(t, http.StatusCreated, response.StatusCode)
	assert.Equal(t, "reference", response.Header.Get("X-Backend"))
	assert.Equal(t, "reference response", string(body))
	expected := requestView{Method: http.MethodPost, Path: "/v1/items", Query: "mode=full", Header: "mirror-me", Body: "request body"}
	select {
	case got := <-candidateReceived:
		assert.Equal(t, expected, got)
	case <-time.After(time.Second):
		t.Fatal("candidate did not receive mirrored request")
	}
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestServesOverUnixSocketListener(t *testing.T) {
	ingressSocket := filepath.Join(shortSocketDir(t), "ingress.sock")
	reference := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(reference.Close)
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(candidate.Close)

	config := newTestConfig(t, reference.URL, candidate.URL)
	config.Listen = "unix:" + ingressSocket
	network, address := config.ListenNetworkAddress()
	assert.Equal(t, "unix", network)
	assert.Equal(t, ingressSocket, address)

	handler := newTestHandler(t, reference.URL, candidate.URL)
	serveIngress(t.Context(), t, handler)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), network, address)
	assert.NoError(t, err)
	server := &http.Server{Handler: handler}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve ingress over unix: %v", err)
		}
	}()
	t.Cleanup(func() { assert.NoError(t, server.Close()) })

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network string, address string) (net.Conn, error) {
			_, _ = network, address
			return (&net.Dialer{}).DialContext(ctx, "unix", ingressSocket)
		},
	}}
	response, err := client.Get("http://ingress/proxy-check")
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, response.StatusCode)
	assert.NoError(t, response.Body.Close())
}

func TestCandidateDoesNotDelayReferenceResponse(t *testing.T) {
	candidateStarted := make(chan struct{})
	releaseCandidate := make(chan struct{})
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		close(candidateStarted)
		<-releaseCandidate
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(candidate.Close)
	reference := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(reference.Close)
	handler := newTestHandler(t, reference.URL, candidate.URL)
	serveIngress(t.Context(), t, handler)
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)

	result := make(chan error, 1)
	go func() {
		response, err := http.Get(proxy.URL)
		if err == nil {
			response.Body.Close()
		}
		result <- err
	}()
	select {
	case <-candidateStarted:
	case <-time.After(time.Second):
		t.Fatal("candidate request did not start")
	}
	select {
	case err := <-result:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("reference response waited for candidate")
	}
	close(releaseCandidate)
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestComparisonDoesNotDelayReferenceAndDivergenceQuarantines(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	releaseCandidate := make(chan struct{})
	var candidateCalls atomic.Int32
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != candidateAddress {
			return jsonResponse(request, `{"value":"reference"}`), nil
		}
		candidateCalls.Add(1)
		select {
		case <-releaseCandidate:
			return jsonResponse(request, `{"value":"candidate"}`), nil
		case <-request.Context().Done():
			return nil, errors.Wrap(request.Context().Err(), "candidate request")
		}
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)

	firstDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/a%2Fb?query=ignored", nil))
		close(firstDone)
	}()
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("reference response waited for comparison")
	}
	close(releaseCandidate)

	assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response differences: ~ $.value"},
		waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
	assert.Equal(t, []comparisonRecord{{
		Event:       "correlation",
		Protocol:    "http",
		Route:       "GET /compared/a%2Fb",
		Outcome:     "divergent",
		Differences: []string{"~ $.value"},
	}}, logRecords[comparisonRecord](t, logs, "Response comparison completed"))
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/second", nil))
	assert.Equal(t, int32(1), candidateCalls.Load())
	// The reference's requests still count once the candidate gets none.
	assert.Equal(t, model.Requests{Ingress: map[model.Protocol]model.RouteRequests{"http": {Routes: map[model.Route]model.SideCounts{
		"GET /compared/a%2Fb":  {Reference: 1, Candidate: 1},
		"GET /compared/second": {Reference: 1},
	}}}}, handler.Requests())
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestCapturesBackendLatenciesForComparison(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		// The candidate is measurably slower, so the logged delta is positive.
		delay := time.Millisecond
		if request.URL.Host == candidateAddress {
			delay = 20 * time.Millisecond
		}
		time.Sleep(delay)
		return jsonResponse(request, `{"value":"same"}`), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/forecast", nil))

	type latencyRecord struct {
		Outcome string        `json:"outcome"`
		Delta   time.Duration `json:"dt"`
	}
	record := waitForRecords[latencyRecord](t, logs, "Response comparison completed", 1)[0]
	assert.Equal(t, "equivalent", record.Outcome)
	assert.True(t, record.Delta > 0, "candidate latency minus reference latency should be positive, got %s", record.Delta)
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestReferenceFailureQuarantinesCandidate(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != candidateAddress {
			return nil, errors.New("connection refused")
		}
		return jsonResponse(request, `{"value":"candidate"}`), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/failed", nil))

	assert.Equal(t, http.StatusBadGateway, response.Code)
	assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response comparison failed: reference: response failed: connection refused"},
		waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
	assert.Equal(t, []comparisonRecord{{
		Event:    "correlation",
		Protocol: "http",
		Route:    "GET /compared/failed",
		Outcome:  "unable",
		Reason:   "reference: response failed: connection refused",
	}}, logRecords[comparisonRecord](t, logs, "Response comparison completed"))
	assert.NoError(t, handler.Shutdown(t.Context()))
}

// A recorded response is copied into memory for decoding only once the spool memory
// budget has room for the copy.
func TestComparisonNeedsSpoolMemoryForResponseCopy(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return jsonResponse(request, `{"value":"same"}`), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
	spools := newSpoolConfig(t)
	spools.MemoryBytes = 0
	handler, err := newIngressOn(t, newShared(ctx, t, newEngineConfig(t), proxy.NewCandidatesConfig(), spools), config, transport,
		Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), None[state.State]())
	assert.NoError(t, err)
	serveIngress(ctx, t, handler)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/copy", nil))

	assert.Equal(t, http.StatusOK, response.Code)
	reason := waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0].Reason
	assert.Contains(t, reason, "response copy exceeds the 0 byte spool memory limit")
	assert.NoError(t, handler.Shutdown(t.Context()))
}

// A rule that never reads the body, such as a Bytes match or ignore(), needs no spool
// to record or copy it. A rule that reads it fails when the spool cannot hold it.
func TestRulesThatSkipTheBodyNeedNoSpool(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		path     string
		expected comparisonRecord
	}{
		"Bytes":    {path: "/download/object", expected: comparisonRecord{Route: "GET /download/object", Outcome: "equivalent"}},
		"Ignore":   {path: "/archive/object", expected: comparisonRecord{Route: "GET /archive/object", Outcome: "skipped", Reason: `rule http("GET /archive/{name}") ignores the response`}},
		"Compared": {path: "/compared/item", expected: comparisonRecord{Route: "GET /compared/item", Outcome: "unable", Reason: "reference: record response: spooled data exceeds the 0 byte disk limit"}},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("small")), Request: request}, nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
			spools := newSpoolConfig(t)
			spools.MemoryBytes, spools.DiskBytes = 0, 0
			handler, err := newIngressOn(t, newShared(ctx, t, newEngineConfig(t), proxy.NewCandidatesConfig(), spools), config, transport,
				Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), None[state.State]())
			assert.NoError(t, err)
			serveIngress(ctx, t, handler)

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example"+test.path, nil))

			test.expected.Event, test.expected.Protocol = "correlation", "http"
			assert.Equal(t, []comparisonRecord{test.expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

// A request no rule declares and whose content type is unrecognised is a gap in the
// scripts, so it quarantines rather than skips.
func TestUndeclaredContentTypeQuarantinesCandidate(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		return jsonResponse(request, `{"value":"same"}`), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/test.Echo/Get", nil))

	reason := "reference: undeclared request: request content type is not supported: mime: no media type"
	assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response comparison failed: " + reason},
		waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
	assert.Equal(t, []comparisonRecord{{
		Event:    "correlation",
		Protocol: "http",
		Route:    "GET /test.Echo/Get",
		Outcome:  "unable",
		Reason:   reason,
	}}, logRecords[comparisonRecord](t, logs, "Response comparison completed"))
	assert.NoError(t, handler.Shutdown(t.Context()))
}

// A status difference is divergent even when the candidate's body cannot be decoded.
func TestStatusDifferenceIsDivergentWhenCandidateBodyIsUndecodable(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host != candidateAddress {
			return jsonResponse(request, `{"value":"same"}`), nil
		}
		return &http.Response{
			StatusCode: http.StatusInternalServerError,
			Header:     http.Header{"Content-Type": []string{"text/html"}},
			Body:       io.NopCloser(strings.NewReader("<html>oops</html>")),
			Request:    request,
		}, nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)

	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/item", nil))

	assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response differences: ~ $status 200 → 500"},
		waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
	assert.Equal(t, []comparisonRecord{{
		Event:       "correlation",
		Protocol:    "http",
		Route:       "GET /compared/item",
		Outcome:     "divergent",
		Differences: []string{"~ $status 200 → 500"},
	}}, logRecords[comparisonRecord](t, logs, "Response comparison completed"))
	assert.NoError(t, handler.Shutdown(t.Context()))
}

// A rule can compare only the status of server errors whose bodies differ.
func TestRulesCompareOnlyTheStatusOfServerErrors(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		candidateStatus int
		expected        comparisonRecord
	}{
		"SameStatus":      {candidateStatus: http.StatusInternalServerError, expected: comparisonRecord{Outcome: "equivalent"}},
		"DifferentStatus": {candidateStatus: http.StatusBadGateway, expected: comparisonRecord{Outcome: "divergent", Differences: []string{"~ $status 500 → 502"}}},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				response := &http.Response{
					StatusCode: http.StatusInternalServerError,
					Header:     http.Header{"Content-Type": []string{"text/html; charset=utf-8"}},
					Body:       io.NopCloser(strings.NewReader("<html>reference</html>")),
					Request:    request,
				}
				if request.URL.Host == candidateAddress {
					response.StatusCode = test.candidateStatus
					response.Header = http.Header{"Content-Type": []string{"application/json"}}
					response.Body = io.NopCloser(strings.NewReader(`{"error":"candidate"}`))
				}
				return response, nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/failing/item", nil))

			test.expected.Event, test.expected.Protocol, test.expected.Route = "correlation", "http", "GET /failing/item"
			assert.Equal(t, []comparisonRecord{test.expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

// Map, match, compare and ignore rules decide whether the two responses are equivalent.
func TestIngressRulesDecideEquivalence(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		path      string
		reference string
		candidate string
		expected  comparisonRecord
	}{
		"MatchEqual": {path: "/compared/item", reference: "same", candidate: "same", expected: comparisonRecord{Outcome: "equivalent"}},
		"MatchDiffers": {
			path: "/compared/item", reference: "one", candidate: "two",
			expected: comparisonRecord{Outcome: "divergent", Differences: []string{"~ $.value"}},
		},
		"MapPassesOnToMatch": {path: "/mapped/item", reference: "same", candidate: "SAME", expected: comparisonRecord{Outcome: "equivalent"}},
		"MapStillDiffers": {
			path: "/mapped/item", reference: "one", candidate: "TWO",
			expected: comparisonRecord{Outcome: "divergent", Differences: []string{"~ $.value"}},
		},
		"CompareAccepts": {path: "/checked/item", reference: "one", candidate: "two", expected: comparisonRecord{Outcome: "equivalent"}},
		"CompareRejects": {path: "/checked/item", reference: "one", candidate: "three", expected: comparisonRecord{Outcome: "divergent", Differences: []string{"~ $"}}},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				value := test.reference
				if request.URL.Host == candidateAddress {
					value = test.candidate
				}
				return jsonResponse(request, `{"value":"`+value+`"}`), nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example"+test.path, nil))

			test.expected.Event, test.expected.Protocol, test.expected.Route = "correlation", "http", "GET "+test.path
			assert.Equal(t, []comparisonRecord{test.expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

// Bytes compares bodies past the comparison limit by their decoded digest.
func TestComparesLargeResponsesAsBytes(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	download := strings.Repeat("large object ", 100)
	for name, test := range map[string]struct {
		candidate string
		gzip      bool
		expected  comparisonRecord
	}{
		"Same":        {candidate: download, expected: comparisonRecord{Outcome: "equivalent"}},
		"SameGzipped": {candidate: download, gzip: true, expected: comparisonRecord{Outcome: "equivalent"}},
		"Different":   {candidate: download + "!", expected: comparisonRecord{Outcome: "divergent", Differences: []string{"~ $.sha256", "~ $.size"}}},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				header, body := http.Header{"Content-Type": {"application/octet-stream"}}, []byte(download)
				if request.URL.Host == candidateAddress {
					body = []byte(test.candidate)
					if test.gzip {
						header.Set("Content-Encoding", "gzip")
						body = gzipped(t, body)
					}
				}
				return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(body)), Request: request}, nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
			config.ComparisonMaxBodyBytes = 16
			handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
			assert.NoError(t, err)
			serveIngress(ctx, t, handler)

			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/download/object", nil))

			assert.Equal(t, download, response.Body.String())
			test.expected.Event, test.expected.Protocol, test.expected.Route = "correlation", "http", "GET /download/object"
			assert.Equal(t, []comparisonRecord{test.expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

// Only a selected Bytes rule needs a body's digest, and a bodyless response has no
// encoding to remove.
func TestBytesRulesTolerateUndigestibleResponses(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		method   string
		path     string
		encoding string
		body     string
		expected comparisonRecord
	}{
		"BodylessGzip": {
			method: http.MethodHead, path: "/download/object", encoding: "gzip",
			expected: comparisonRecord{Route: "HEAD /download/object", Outcome: "equivalent"},
		},
		"IgnoredUnsupportedEncoding": {
			method: http.MethodGet, path: "/archive/object", encoding: "br", body: "compressed",
			expected: comparisonRecord{Route: "GET /archive/object", Outcome: "skipped", Reason: `rule http("GET /archive/{name}") ignores the response`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				header := http.Header{"Content-Type": {"application/octet-stream"}, "Content-Encoding": {test.encoding}}
				return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(test.body)), Request: request}, nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, test.method, "http://proxy.example"+test.path, nil))

			test.expected.Event, test.expected.Protocol = "correlation", "http"
			assert.Equal(t, []comparisonRecord{test.expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.False(t, handler.Candidates().QuarantineStatus().Ok())
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

func TestClassifiesResponsesForComparison(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		target   string
		expected comparisonRecord
	}{
		"DeclaredRoute": {
			target:   "/compared/item",
			expected: comparisonRecord{Route: "GET /compared/item", Outcome: "equivalent"},
		},
		"IgnoredRoute": {
			target:   "/ignored/item",
			expected: comparisonRecord{Route: "GET /ignored/item", Outcome: "skipped", Reason: `rule http("GET /ignored/{name}") ignores the request`},
		},
		"ConnectGet": {
			target:   "/test.Echo/Get?encoding=json&message=%7B%7D",
			expected: comparisonRecord{Route: "GET /test.Echo/Get", Outcome: "equivalent"},
		},
		"GRPCNamespace": {
			target:   "/grpc.health.v1.Health/Check?encoding=json",
			expected: comparisonRecord{Route: "GET /grpc.health.v1.Health/Check", Outcome: "skipped", Reason: "gRPC namespace is excluded from response comparison"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				return jsonResponse(request, `{"value":"same"}`), nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example"+test.target, nil))

			expected := test.expected
			expected.Event, expected.Protocol = "correlation", "http"
			assert.Equal(t, []comparisonRecord{expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.Equal(t, []quarantineRecord{}, logRecords[quarantineRecord](t, logs, "Candidate quarantined"))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}
func TestStreamingRPCQuarantinesCandidate(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	candidatePaths := make(chan string, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			candidatePaths <- request.URL.Path
		}
		return noContentResponse(request), nil
	})
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(t.Context(), t, handler)
	request := httptest.NewRequest(http.MethodPost, "http://proxy.example/test.Echo/Watch", nil)
	request.Header.Set("Content-Type", "application/grpc")
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	assert.Equal(t, http.StatusNoContent, response.Code)
	status, quarantined := handler.Candidates().QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.QuarantineReason{
		Kind:    model.QuarantineUnable,
		Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "POST /test.Echo/Watch"}),
		Detail:  "streaming RPC comparison is not supported: test.Echo.Watch",
	}, status.Reason)
	assert.NoError(t, handler.Shutdown(t.Context()))
	assert.Equal(t, 0, len(candidatePaths))
}

func TestServeStopsAfterContextCancellation(t *testing.T) {
	reference := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(reference.Close)
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(candidate.Close)
	handler := newTestHandler(t, reference.URL, candidate.URL)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	t.Cleanup(func() {
		if err := listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			t.Errorf("close listener: %v", err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() { serveDone <- handler.Serve(ctx, listener) }()
	awaitReadiness(t, handler, http.StatusNoContent)

	response, err := http.Get("http://" + listener.Addr().String())
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, response.StatusCode)
	assert.NoError(t, response.Body.Close())
	cancel()
	select {
	case err := <-serveDone:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("ingress server did not stop after cancellation")
	}
}

func TestHealthEndpointsAreLocalAndTrackReadiness(t *testing.T) {
	backendRequests := make(chan struct{}, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		backendRequests <- struct{}{}
		return noContentResponse(request), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+acceptingAddress(t))
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/livez", nil))
	assert.Equal(t, http.StatusNoContent, response.Code)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/readyz", nil))
	assert.Equal(t, http.StatusServiceUnavailable, response.Code)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	ctx, cancel := context.WithCancel(ctx)
	serveDone := make(chan error, 1)
	go func() { serveDone <- handler.Serve(ctx, listener) }()
	healthResponse, err := http.Get("http://" + listener.Addr().String() + "/livez")
	assert.NoError(t, err)
	assert.Equal(t, http.StatusNoContent, healthResponse.StatusCode)
	assert.NoError(t, healthResponse.Body.Close())
	deadline := time.Now().Add(time.Second)
	for {
		healthResponse, err = http.Get("http://" + listener.Addr().String() + "/readyz")
		assert.NoError(t, err)
		assert.NoError(t, healthResponse.Body.Close())
		if healthResponse.StatusCode == http.StatusNoContent {
			break
		}
		assert.Equal(t, http.StatusServiceUnavailable, healthResponse.StatusCode)
		if time.Now().After(deadline) {
			t.Fatal("ingress did not become ready after descriptor comparison")
		}
	}
	select {
	case <-backendRequests:
		t.Fatal("health request reached a backend")
	default:
	}

	cancel()
	select {
	case err := <-serveDone:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("ingress server did not stop after cancellation")
	}
	assert.False(t, strings.Contains(logs.String(), `"msg":"HTTP request"`))
}

func TestWaitsForBackendsToAccept(t *testing.T) {
	for name, reflection := range map[string]bool{"Reflection": true, "NoReflection": false} {
		t.Run(name, func(t *testing.T) {
			reference := listen(t)
			referenceAddress := reference.Addr().String()
			assert.NoError(t, reference.Close())
			candidateSocket := filepath.Join(shortSocketDir(t), "candidate.sock")
			var referenceCalls, candidateCalls atomic.Int32
			// A unix backend's requests carry the host localhost.
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Host == "localhost" {
					candidateCalls.Add(1)
				} else {
					referenceCalls.Add(1)
				}
				return noContentResponse(request), nil
			})
			config := newTestConfig(t, "http://"+referenceAddress, "http+unix:"+candidateSocket)
			config.Reflection = reflection
			handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
			assert.NoError(t, err)
			logs := &syncBuffer{}
			startIngress(withLogs(t, logs), t, handler)

			awaitReadiness(t, handler, http.StatusServiceUnavailable)
			assert.Equal(t, http.StatusServiceUnavailable, sendItemsRequest(t, handler))
			listenOn(t, "tcp", referenceAddress)
			waitForRecords[struct{}](t, logs, "Reference accepts connections", 1)
			awaitReadiness(t, handler, http.StatusServiceUnavailable)
			assert.Equal(t, http.StatusServiceUnavailable, sendItemsRequest(t, handler))
			assert.Equal(t, int32(0), referenceCalls.Load())

			listenOn(t, "unix", candidateSocket)
			awaitReadiness(t, handler, http.StatusNoContent)
			assert.Equal(t, http.StatusNoContent, sendItemsRequest(t, handler))
			deadline := time.Now().Add(5 * time.Second)
			for candidateCalls.Load() == 0 {
				assert.True(t, time.Now().Before(deadline), "ingress never mirrored to the started candidate")
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

// sendItemsRequest sends one request through handler and returns its status.
func sendItemsRequest(t *testing.T, handler *testIngress) int {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/items", nil))
	return response.Code
}

// listenOn listens on address until the test ends, without serving it.
func listenOn(t *testing.T, network string, address string) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), network, address)
	assert.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
}

func TestQuarantinesCandidateThatNeverAccepts(t *testing.T) {
	missing := filepath.Join(shortSocketDir(t), "missing.sock")
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http+unix:"+missing)
	config.Reflection = false
	config.CandidateStartupTimeout = 100 * time.Millisecond
	handler, err := newIngress(t, config, newEngineConfig(t), unreachableTransport(t), None[httpprotocol.DescriptorLoader]())
	assert.NoError(t, err)
	startIngress(t.Context(), t, handler)

	expected := model.QuarantineReason{Kind: model.QuarantineUnable, Detail: "candidate did not accept a connection within 100ms"}
	assert.Equal(t, expected, awaitQuarantine(t, handler))
	awaitReadiness(t, handler, http.StatusServiceUnavailable)
	assert.Equal(t, http.StatusServiceUnavailable, sendItemsRequest(t, handler))
}

func TestSchemaSetupFailureQuarantinesCandidate(t *testing.T) {
	conflictingStatic := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name:    new("test.proto"),
		Syntax:  new("proto3"),
		Package: new("conflict.v1"),
	}}}
	candidate := "http://" + acceptingAddress(t)
	for name, test := range map[string]struct {
		descriptors descriptorLoaderFunc
		static      string
		detail      string
	}{
		"LoadFails": {
			descriptors: func(ctx context.Context, endpoint string) (*descriptorpb.FileDescriptorSet, error) {
				if endpoint == candidate {
					return nil, errors.New("reflection unavailable")
				}
				return matchingDescriptorLoader()(ctx, endpoint)
			},
			detail: "load candidate descriptors: reflection unavailable",
		},
		"BackendsDiffer": {
			descriptors: func(ctx context.Context, endpoint string) (*descriptorpb.FileDescriptorSet, error) {
				_ = ctx
				return &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{Name: &endpoint}}}, nil
			},
			detail: "reference and candidate descriptors differ",
		},
		"StaticConflicts": {
			descriptors: matchingDescriptorLoader(),
			static:      writeDescriptorsDir(t, conflictingStatic),
			detail:      `merge backend and static descriptors: conflicting descriptors for file "test.proto"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			config := newTestConfig(t, "http://"+acceptingAddress(t), candidate)
			config.Descriptors.DescriptorsDir = test.static
			handler, err := newIngress(t, config, newEngineConfig(t), unreachableTransport(t), Some[httpprotocol.DescriptorLoader](test.descriptors))
			assert.NoError(t, err)
			startIngress(t.Context(), t, handler)

			assert.Equal(t, model.QuarantineReason{Kind: model.QuarantineUnable, Detail: test.detail}, awaitQuarantine(t, handler))
			awaitReadiness(t, handler, http.StatusServiceUnavailable)
			assert.Equal(t, http.StatusServiceUnavailable, sendItemsRequest(t, handler))
		})
	}
}

// unreachableTransport fails the test if a request reaches a backend.
func unreachableTransport(t *testing.T) http.RoundTripper {
	t.Helper()
	return roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		t.Errorf("request reached backend %s", request.URL)
		return noContentResponse(request), nil
	})
}

// awaitQuarantine waits for handler's candidate to be quarantined and returns why.
func awaitQuarantine(t *testing.T, handler *testIngress) model.QuarantineReason {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if status, ok := handler.Candidates().QuarantineStatus().Get(); ok {
			return status.Reason
		}
		assert.True(t, time.Now().Before(deadline), "candidate was never quarantined")
		time.Sleep(10 * time.Millisecond)
	}
}

// awaitCalls waits until handler has counted the expected calls.
func awaitCalls(t *testing.T, handler *testIngress, expected model.Calls) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !handler.Calls().Equal(expected) {
		if time.Now().After(deadline) {
			assert.Equal(t, expected, handler.Calls())
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestReflectionRequiresDescriptorLoader(t *testing.T) {
	config := newTestConfig(t, "http://127.0.0.1:50051", "http://127.0.0.1:50052")
	_, err := newIngress(t, config, newEngineConfig(t), http.DefaultTransport, None[httpprotocol.DescriptorLoader]())
	assert.EqualError(t, err, "descriptor loader is required")
}

// Connect decoding needs wire descriptors, so a comparison shows which ones were configured.
func TestComparesWithStaticAndReflectedDescriptors(t *testing.T) {
	static := &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
		Name:   new("static.proto"),
		Syntax: new("proto3"),
	}}}
	reflected, err := matchingDescriptorLoader().Load(t.Context(), "")
	assert.NoError(t, err)
	equivalent := comparisonRecord{Event: "correlation", Protocol: "http", Route: "GET /test.Echo/Get", Outcome: "equivalent"}
	for name, test := range map[string]struct {
		reflection bool
		static     Option[*descriptorpb.FileDescriptorSet]
		expected   comparisonRecord
	}{
		"NoDescriptors": {expected: comparisonRecord{
			Event:    "correlation",
			Protocol: "http",
			Route:    "GET /test.Echo/Get",
			Outcome:  "unable",
			Reason:   `reference: decode response as test.Payload: decode wire payload: resolve wire type: resolve message "test.Payload": proto: not found`,
		}},
		"StaticOnly":         {static: Some(reflected), expected: equivalent},
		"ReflectedOnly":      {reflection: true, expected: equivalent},
		"ReflectedAndStatic": {reflection: true, static: Some(static), expected: equivalent},
	} {
		t.Run(name, func(t *testing.T) {
			config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+acceptingAddress(t))
			config.Reflection = test.reflection
			if set, ok := test.static.Get(); ok {
				config.Descriptors.DescriptorsDir = writeDescriptorsDir(t, set)
			}
			loader := None[httpprotocol.DescriptorLoader]()
			if test.reflection {
				loader = Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader())
			}
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				return jsonResponse(request, `{"value":"same"}`), nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler, err := newIngress(t, config, newEngineConfig(t), transport, loader)
			assert.NoError(t, err)
			serveIngress(ctx, t, handler)
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/test.Echo/Get?encoding=json&message=%7B%7D", nil))

			records := waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1)
			// protobuf randomly uses a non-breaking space in its errors to discourage matching them.
			records[0].Reason = strings.ReplaceAll(records[0].Reason, "\u00a0", " ")
			assert.Equal(t, []comparisonRecord{test.expected}, records)
		})
	}
}
func TestServeDrainsReferenceAfterContextCancellation(t *testing.T) {
	referenceContext := make(chan context.Context, 1)
	releaseReference := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseReference) }) }
	defer release()
	reference := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		referenceContext <- request.Context()
		<-releaseReference
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(reference.Close)
	candidate := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(candidate.Close)
	config := newTestConfig(t, reference.URL, candidate.URL)
	config.ShutdownTimeout = time.Second
	handler, err := newIngress(t, config, newEngineConfig(t), http.DefaultTransport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	assert.NoError(t, err)
	observedListener := newCloseObservedListener(listener)
	ctx, cancel := context.WithCancel(t.Context())
	serveDone := make(chan error, 1)
	go func() { serveDone <- handler.Serve(ctx, observedListener) }()
	awaitReadiness(t, handler, http.StatusNoContent)
	clientDone := make(chan struct {
		status int
		err    error
	}, 1)
	go func() {
		response, err := http.Get("http://" + listener.Addr().String())
		status := 0
		if err == nil {
			status = response.StatusCode
			err = response.Body.Close()
		}
		clientDone <- struct {
			status int
			err    error
		}{status: status, err: err}
	}()
	var requestContext context.Context
	select {
	case requestContext = <-referenceContext:
	case <-time.After(time.Second):
		t.Fatal("reference request did not start")
	}
	cancel()
	select {
	case <-observedListener.closedSignal():
	case <-time.After(time.Second):
		t.Fatal("ingress listener did not close during shutdown")
	}
	assert.NoError(t, requestContext.Err())
	release()
	select {
	case result := <-clientDone:
		assert.NoError(t, result.err)
		assert.Equal(t, http.StatusNoContent, result.status)
	case <-time.After(time.Second):
		t.Fatal("reference response did not finish during graceful shutdown")
	}
	select {
	case err := <-serveDone:
		assert.NoError(t, err)
	case <-time.After(time.Second):
		t.Fatal("ingress server did not finish graceful shutdown")
	}
}

func TestStreamsRequestBodyToCandidate(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	candidateRead := make(chan string, 1)
	candidateReceived := make(chan struct{})
	referenceRead := make(chan string, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		data := make([]byte, len("request chunk"))
		n, err := request.Body.Read(data)
		assert.NoError(t, err)
		switch request.URL.Host {
		case candidateAddress:
			candidateRead <- string(data[:n])
			close(candidateReceived)
		case referenceAddress:
			referenceRead <- string(data[:n])
			select {
			case <-candidateReceived:
			case <-time.After(time.Second):
				return nil, errors.New("candidate did not receive the streaming request body")
			}
		}
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    request,
		}, nil
	})
	handler := newTestHandlerWithTransport(t, "http://"+referenceAddress, "http://"+candidateAddress, transport)
	serveIngress(t.Context(), t, handler)
	body := newBlockingBody([]byte("request chunk"))
	t.Cleanup(func() { _ = body.Close() })
	request := httptest.NewRequest(http.MethodPost, "http://proxy.example/stream", body)
	request.ContentLength = -1
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(response, request)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("reference response waited for the request body to end")
	}

	assert.Equal(t, "request chunk", <-referenceRead)
	assert.Equal(t, "request chunk", <-candidateRead)
	assert.Equal(t, http.StatusNoContent, response.Code)
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestSpoolsRequestBodyLargerThanMemoryForSlowCandidate(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	body := strings.Repeat("0123456789abcdef", 16*1024)
	referenceDone := make(chan struct{})
	candidateBody := make(chan string, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			// The candidate reads only once the reference has read the whole body.
			<-referenceDone
		}
		data, err := io.ReadAll(request.Body)
		assert.NoError(t, err)
		if request.URL.Host == candidateAddress {
			candidateBody <- string(data)
		} else {
			assert.Equal(t, body, string(data))
			close(referenceDone)
		}
		return noContentResponse(request), nil
	})
	config := newTestConfig(t, "http://"+referenceAddress, "http://"+candidateAddress)
	spools := newSpoolConfig(t)
	spools.MemoryBytes, spools.DiskBytes = 4096, len(body)
	handler, err := newIngressOn(t, newShared(t.Context(), t, newEngineConfig(t), proxy.NewCandidatesConfig(), spools), config, transport,
		Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), None[state.State]())
	assert.NoError(t, err)
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	serveIngress(ctx, t, handler)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "http://proxy.example/compared/upload", strings.NewReader(body)))

	assert.Equal(t, http.StatusNoContent, response.Code)
	assert.Equal(t, body, <-candidateBody)
	// Comparison finishes after both responses, so wait for it before checking quarantine.
	assert.Equal(t, []comparisonRecord{{Event: "correlation", Protocol: "http", Route: "POST /compared/upload", Outcome: "equivalent"}},
		waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
	assert.False(t, handler.Candidates().QuarantineStatus().Ok())
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestCandidateSpoolOverflowQuarantinesCandidate(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	candidateStarted := make(chan struct{})
	candidateCancelled := make(chan struct{})
	referenceBody := make(chan string, 2)
	var candidateCalls int
	var callsMu sync.Mutex
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			callsMu.Lock()
			candidateCalls++
			callsMu.Unlock()
			close(candidateStarted)
			<-request.Context().Done()
			close(candidateCancelled)
			return nil, errors.Wrap(request.Context().Err(), "candidate request")
		}
		<-candidateStarted
		data, err := io.ReadAll(request.Body)
		assert.NoError(t, err)
		referenceBody <- string(data)
		return &http.Response{
			StatusCode: http.StatusNoContent,
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    request,
		}, nil
	})
	config := newTestConfig(t, "http://"+referenceAddress, "http://"+candidateAddress)
	spools := newSpoolConfig(t)
	spools.MemoryBytes, spools.DiskBytes = 0, 4
	handler, err := newIngressOn(t, newShared(t.Context(), t, newEngineConfig(t), proxy.NewCandidatesConfig(), spools), config, transport,
		Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), None[state.State]())
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)
	request := httptest.NewRequest(http.MethodPost, "http://proxy.example/overflow", strings.NewReader("12345"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assert.Equal(t, "12345", <-referenceBody)
	assert.Equal(t, http.StatusNoContent, response.Code)
	select {
	case <-candidateCancelled:
	case <-time.After(time.Second):
		t.Fatal("candidate was not cancelled after exceeding the spool")
	}
	secondResponse := httptest.NewRecorder()
	handler.ServeHTTP(secondResponse, httptest.NewRequest(http.MethodPost, "http://proxy.example/quarantined", strings.NewReader("later")))
	assert.Equal(t, "later", <-referenceBody)
	assert.Equal(t, http.StatusNoContent, secondResponse.Code)
	callsMu.Lock()
	assert.Equal(t, 1, candidateCalls)
	callsMu.Unlock()
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestDefaultSpoolSupportsCandidateConcurrencyLimit(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	candidateStarted := make(chan struct{})
	releaseCandidates := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCandidates) }) }
	defer release()
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			candidateStarted <- struct{}{}
			select {
			case <-releaseCandidates:
				return noContentResponse(request), nil
			case <-request.Context().Done():
				return nil, errors.Wrap(request.Context().Err(), "candidate request")
			}
		}
		_, err := io.ReadAll(request.Body)
		assert.NoError(t, err)
		return noContentResponse(request), nil
	})
	config := newTestConfig(t, "http://"+referenceAddress, "http://"+candidateAddress)
	config.CandidateTimeout = 10 * time.Second
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)

	for range proxy.NewCandidatesConfig().CandidateMaxInFlight {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "http://proxy.example/body", strings.NewReader("x")))
		select {
		case <-candidateStarted:
		case <-time.After(time.Second):
			t.Fatal("default spool quarantined the candidate before reaching its concurrency limit")
		}
	}
	release()
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestReferenceEarlyCloseAbortsCandidateWithoutQuarantine(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	candidateError := make(chan error, 1)
	laterCandidate := make(chan struct{}, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			var err error
			if request.Body != nil {
				_, err = io.ReadAll(request.Body)
			}
			if request.URL.Path == "/compared/early" {
				candidateError <- err
				return nil, errors.Wrap(err, "read candidate request")
			}
			laterCandidate <- struct{}{}
			return noContentResponse(request), nil
		}
		if request.URL.Path == "/compared/early" {
			assert.NoError(t, request.Body.Close())
		}
		return noContentResponse(request), nil
	})
	logs := &syncBuffer{}
	ctx := withLogs(t, logs)
	handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
	serveIngress(ctx, t, handler)
	earlyRequest := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://proxy.example/compared/early", strings.NewReader("unread body"))
	earlyRequest.ContentLength = -1
	handler.ServeHTTP(httptest.NewRecorder(), earlyRequest)
	select {
	case err := <-candidateError:
		assert.IsError(t, err, io.ErrUnexpectedEOF)
	case <-time.After(time.Second):
		t.Fatal("candidate request was not aborted after the reference closed its body")
	}

	// The later request only shows the candidate still receives traffic, so its responses are never compared.
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/ignored/later", nil))
	select {
	case <-laterCandidate:
	case <-time.After(time.Second):
		t.Fatal("reference body close quarantined the candidate")
	}
	assert.Equal(t, []quarantineRecord{}, logRecords[quarantineRecord](t, logs, "Candidate quarantined"))
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestCancelledReferenceCancelsCandidateWithoutQuarantine(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		// reference answers the reference request once the candidate request has started.
		reference    func(request *http.Request) (*http.Response, error)
		cancelClient bool
		panicked     any
	}{
		"ClientCancelled": {
			reference: func(request *http.Request) (*http.Response, error) {
				<-request.Context().Done()
				return nil, errors.WithStack(request.Context().Err())
			},
			cancelClient: true,
		},
		"ReferenceAborted": {
			reference: func(request *http.Request) (*http.Response, error) {
				response := noContentResponse(request)
				response.StatusCode = http.StatusOK
				response.Body = io.NopCloser(iotest.ErrReader(errors.New("stream reset")))
				return response, nil
			},
			panicked: http.ErrAbortHandler,
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidateStarted, candidateCancelled := make(chan struct{}), make(chan struct{})
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Path != "/compared/cancelled" {
					return noContentResponse(request), nil
				}
				if request.URL.Host != candidateAddress {
					<-candidateStarted
					return test.reference(request)
				}
				close(candidateStarted)
				select {
				case <-request.Context().Done():
					close(candidateCancelled)
					return nil, errors.WithStack(request.Context().Err())
				case <-time.After(5 * time.Second):
					return noContentResponse(request), nil
				}
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)
			// ReverseProxy only panics to abort a copy when the request comes from an HTTP server.
			clientContext, cancelClient := context.WithCancel(context.WithValue(ctx, http.ServerContextKey, &http.Server{}))
			defer cancelClient()
			request := httptest.NewRequestWithContext(clientContext, http.MethodGet, "http://proxy.example/compared/cancelled", nil)
			served := make(chan any, 1)
			go func() {
				defer func() { served <- recover() }()
				handler.ServeHTTP(httptest.NewRecorder(), request)
			}()
			if test.cancelClient {
				<-candidateStarted
				cancelClient()
			}

			select {
			case <-candidateCancelled:
			case <-time.After(time.Second):
				t.Fatal("candidate request was not cancelled with the reference")
			}
			assert.Equal(t, test.panicked, <-served)
			assert.NoError(t, handler.Shutdown(t.Context()))
			assert.Equal(t, []comparisonRecord{}, logRecords[comparisonRecord](t, logs, "Response comparison completed"))
			assert.Equal(t, []quarantineRecord{}, logRecords[quarantineRecord](t, logs, "Candidate quarantined"))
		})
	}
}

func TestAbortedCandidateResponseQuarantinesCandidate(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	for name, test := range map[string]struct {
		path        string
		expected    comparisonRecord
		quarantined bool
	}{
		"Compared": {
			path:        "/compared/aborted",
			expected:    comparisonRecord{Route: "GET /compared/aborted", Outcome: "unable", Reason: "candidate: response failed: stream reset"},
			quarantined: true,
		},
		"Ignored": {
			path:     "/ignored/aborted",
			expected: comparisonRecord{Route: "GET /ignored/aborted", Outcome: "skipped", Reason: `rule http("GET /ignored/{name}") ignores the request`},
		},
	} {
		t.Run(name, func(t *testing.T) {
			candidatePaths := make(chan string, 2)
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				if request.URL.Host != candidateAddress {
					return noContentResponse(request), nil
				}
				candidatePaths <- request.URL.Path
				response := noContentResponse(request)
				response.StatusCode = http.StatusOK
				response.Body = io.NopCloser(iotest.ErrReader(errors.New("stream reset")))
				return response, nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			handler := newTestHandlerWithFakeBackends(t, candidateAddress, transport)
			serveIngress(ctx, t, handler)
			// ReverseProxy only panics to abort a copy when the request comes from an HTTP server.
			serverRequest := func(path string) *http.Request {
				request := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example"+path, nil)
				return request.WithContext(context.WithValue(request.Context(), http.ServerContextKey, &http.Server{}))
			}
			handler.ServeHTTP(httptest.NewRecorder(), serverRequest(test.path))

			expected := test.expected
			expected.Event, expected.Protocol = "correlation", "http"
			assert.Equal(t, []comparisonRecord{expected}, waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			expectedPaths := []string{test.path, "/later"}
			if test.quarantined {
				assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response comparison failed: candidate: response failed: stream reset"},
					waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
				expectedPaths = []string{test.path}
			}
			handler.ServeHTTP(httptest.NewRecorder(), serverRequest("/later"))
			assert.NoError(t, handler.Shutdown(t.Context()))
			close(candidatePaths)
			paths := []string{}
			for path := range candidatePaths {
				paths = append(paths, path)
			}
			assert.Equal(t, expectedPaths, paths)
		})
	}
}

func TestCandidateTimeoutQuarantinesCandidate(t *testing.T) {
	const timeout = 50 * time.Millisecond
	for name, test := range map[string]struct {
		candidateSlow bool
		reason        string
	}{
		"Candidate": {candidateSlow: true, reason: "candidate did not respond within the candidate timeout"},
		"Reference": {reason: "reference did not respond within the candidate timeout"},
	} {
		t.Run(name, func(t *testing.T) {
			candidateAddress := acceptingAddress(t)
			transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
				isCandidate := request.URL.Host == candidateAddress
				if isCandidate == test.candidateSlow {
					select {
					case <-time.After(4 * timeout):
					case <-request.Context().Done():
						return nil, errors.Wrap(request.Context().Err(), "slow backend")
					}
				}
				return noContentResponse(request), nil
			})
			logs := &syncBuffer{}
			ctx := withLogs(t, logs)
			config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
			config.CandidateTimeout = timeout
			handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
			assert.NoError(t, err)
			serveIngress(ctx, t, handler)

			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "http://proxy.example/compared/slow", nil))

			assert.Equal(t, []comparisonRecord{{Event: "correlation", Protocol: "http", Route: "GET /compared/slow", Outcome: "unable", Reason: test.reason}},
				waitForRecords[comparisonRecord](t, logs, "Response comparison completed", 1))
			assert.Equal(t, quarantineRecord{Event: "quarantine", Reason: "response comparison failed: " + test.reason},
				waitForRecords[quarantineRecord](t, logs, "Candidate quarantined", 1)[0])
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

func TestRewritesUntrustedForwardingHeaders(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	referenceRequest := make(chan forwardingView, 1)
	candidateRequest := make(chan forwardingView, 1)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		view := forwardingView{
			Host:           request.Host,
			Target:         request.URL.Host,
			Forwarded:      request.Header.Get("Forwarded"),
			ForwardedFor:   request.Header.Get("X-Forwarded-For"),
			ForwardedHost:  request.Header.Get("X-Forwarded-Host"),
			ForwardedPort:  request.Header.Get("X-Forwarded-Port"),
			ForwardedProto: request.Header.Get("X-Forwarded-Proto"),
			RealIP:         request.Header.Get("X-Real-IP"),
		}
		if request.URL.Host == candidateAddress {
			candidateRequest <- view
		} else {
			referenceRequest <- view
		}
		return noContentResponse(request), nil
	})
	handler := newTestHandlerWithTransport(t, "http://"+referenceAddress, "http://"+candidateAddress, transport)
	serveIngress(t.Context(), t, handler)
	request := httptest.NewRequest(http.MethodGet, "http://attacker.example/test", nil)
	request.Header.Set("Forwarded", "for=spoofed;host=spoofed;proto=https")
	request.Header.Set("X-Forwarded-For", "spoofed")
	request.Header.Set("X-Forwarded-Host", "spoofed")
	request.Header.Set("X-Forwarded-Port", "443")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Real-IP", "spoofed")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	assert.Equal(t, forwardingView{
		Target:         referenceAddress,
		ForwardedFor:   "192.0.2.1",
		ForwardedProto: "http",
	}, <-referenceRequest)
	assert.Equal(t, forwardingView{
		Target:         candidateAddress,
		ForwardedFor:   "192.0.2.1",
		ForwardedProto: "http",
	}, <-candidateRequest)
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestCandidateConcurrencyLimitQuarantinesAllRequests(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	candidateStarted := make(chan struct{}, 2)
	candidateCancelled := make(chan struct{}, 2)
	var candidateCalls int
	var callsMu sync.Mutex
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			callsMu.Lock()
			candidateCalls++
			callsMu.Unlock()
			candidateStarted <- struct{}{}
			<-request.Context().Done()
			candidateCancelled <- struct{}{}
		}
		return noContentResponse(request), nil
	})
	config := newTestConfig(t, "http://"+referenceAddress, "http://"+candidateAddress)
	handler, err := newIngressOn(t, newShared(t.Context(), t, newEngineConfig(t), proxy.CandidatesConfig{CandidateMaxInFlight: 2}, newSpoolConfig(t)),
		config, transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), None[state.State]())
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)

	for _, path := range []string{"first", "second"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://proxy.example/"+path, nil))
		select {
		case <-candidateStarted:
		case <-time.After(time.Second):
			t.Fatal("candidate request did not start")
		}
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://proxy.example/limit", nil))
	for range 2 {
		select {
		case <-candidateCancelled:
		case <-time.After(time.Second):
			t.Fatal("quarantine did not cancel every candidate request")
		}
	}
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://proxy.example/quarantined", nil))
	callsMu.Lock()
	assert.Equal(t, 2, candidateCalls)
	callsMu.Unlock()
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestMirrorsOnlyRoutesOfMigratedNodes(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	candidatePaths := make(chan string, 8)
	var referencePaths []string
	referenceBaggage := map[string][]string{}
	var referenceMu sync.Mutex
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			candidatePaths <- request.URL.Path
		} else {
			referenceMu.Lock()
			referencePaths = append(referencePaths, request.URL.Path)
			referenceBaggage[request.URL.Path] = request.Header.Values("Baggage")
			referenceMu.Unlock()
		}
		return jsonResponse(request, `{"value":"same"}`), nil
	})
	migration, err := httpKinds(t).Parse([]byte(`
[nodes.migrated]
status = "migrated"
[nodes.migrated.ingress.http.routes]
"GET /test.Echo/{method}" = {}

[nodes.pending.ingress.http.routes]
"GET /pending/{name}" = {}
`))
	assert.NoError(t, err)
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
	handler, err := newIngressWithState(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), Some(migration))
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)

	serve := func(method, path string) {
		request := httptest.NewRequest(method, "http://proxy.example"+path, nil)
		request.Header.Set("Baggage", clientRequestBaggage)
		handler.ServeHTTP(httptest.NewRecorder(), request)
	}
	serve(http.MethodGet, "/pending/a")
	serve(http.MethodGet, "/ignored/a")
	serve(http.MethodPost, "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo")
	// A comparable request, so only routing can quarantine the candidate.
	serve(http.MethodGet, "/test.Echo/Get?encoding=json&message=%7B%7D")
	select {
	case path := <-candidatePaths:
		assert.Equal(t, "/test.Echo/Get", path)
	case <-time.After(time.Second):
		t.Fatal("migrated route was not mirrored")
	}
	// Only compared calls count, under the migration state pattern that lists their route.
	awaitCalls(t, handler, model.Calls{Routes: map[model.Route]uint64{"GET /test.Echo/{method}": 1}})
	assert.False(t, handler.Candidates().QuarantineStatus().Ok())

	serve(http.MethodGet, "/unlisted")
	status, quarantined := handler.Candidates().QuarantineStatus().Get()
	assert.True(t, quarantined)
	assert.Equal(t, model.QuarantineReason{
		Kind:    model.QuarantineUnlisted,
		Traffic: Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: "GET /unlisted"}),
		Detail:  "route GET /unlisted is in no node of the migration state",
	}, status.Reason)
	assert.NoError(t, handler.Shutdown(t.Context()))
	assert.Equal(t, 0, len(candidatePaths))
	referenceMu.Lock()
	defer referenceMu.Unlock()
	assert.Equal(t, []string{"/pending/a", "/ignored/a", "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo", "/test.Echo/Get", "/unlisted"}, referencePaths)
	// Every request gets an ID of its own, so its calls can be told apart from those of no request.
	ids := map[string]bool{}
	for path, values := range referenceBaggage {
		assert.Equal(t, 1, len(values), path)
		assert.True(t, strings.HasPrefix(values[0], "spectre_request_id=srid_"), path)
		ids[values[0]] = true
	}
	assert.Equal(t, 5, len(ids))
	assert.False(t, ids[clientRequestBaggage])
}

func TestQuarantineNamesRouteOfMigrationState(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == candidateAddress {
			return jsonResponse(request, `{"value":"candidate"}`), nil
		}
		return jsonResponse(request, `{"value":"reference"}`), nil
	})
	divergent := model.QuarantineReason{
		Kind: model.QuarantineDivergent, Differences: []model.Difference{{Path: "$.value", Change: model.ChangeChanged, Count: 1}},
	}
	tests := []struct {
		name        string
		pattern     string
		method      string
		url         string
		contentType string
		// reason is the expected quarantine without its traffic and node.
		reason model.QuarantineReason
	}{
		{name: "AnyHost", pattern: "GET /compared/{name}", method: http.MethodGet, url: "http://proxy.example/compared/a", reason: divergent},
		// A pattern with a host must keep it when the quarantine names the node.
		{name: "Host", pattern: "GET api.example/compared/{name}", method: http.MethodGet, url: "http://api.example/compared/a", reason: divergent},
		{
			name: "StreamingRPC", pattern: "POST /test.Echo/Watch", method: http.MethodPost, url: "http://proxy.example/test.Echo/Watch",
			contentType: "application/grpc",
			reason:      model.QuarantineReason{Kind: model.QuarantineUnable, Detail: "streaming RPC comparison is not supported: test.Echo.Watch"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			migration, err := httpKinds(t).Parse(fmt.Appendf(nil, `
[nodes.forecasts]
status = "migrated"
[nodes.forecasts.ingress.http.routes]
%q = {}
`, test.pattern))
			assert.NoError(t, err)
			config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
			handler, err := newIngressWithState(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), Some(migration))
			assert.NoError(t, err)
			serveIngress(t.Context(), t, handler)

			request := httptest.NewRequest(test.method, test.url, nil)
			if test.contentType != "" {
				request.Header.Set("Content-Type", test.contentType)
			}
			handler.ServeHTTP(httptest.NewRecorder(), request)
			expected := test.reason
			expected.Traffic = Some(model.Traffic{Direction: model.Ingress, Protocol: script.Protocol, Route: model.Route(test.pattern)})
			assert.Equal(t, expected, awaitQuarantine(t, handler))
			assert.NoError(t, handler.Shutdown(t.Context()))
		})
	}
}

func TestRejectsInvalidStateRoute(t *testing.T) {
	candidateAddress := acceptingAddress(t)
	migration := state.State{All: []state.Node{{
		ID:      "api",
		Status:  state.Migrated,
		Ingress: map[model.Protocol]state.Settings{script.Protocol: {"routes": {"/no-method": {}}}},
	}}}
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
	_, err := newIngressWithState(t, config, newEngineConfig(t), http.DefaultTransport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()), Some(migration))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "route migration state: node api: route pattern \"/no-method\" must have the form")
}

func TestRejectsIngressRequestsOverCapacity(t *testing.T) {
	referenceAddress := acceptingAddress(t)
	candidateAddress := acceptingAddress(t)
	referenceStarted := make(chan struct{})
	releaseReference := make(chan struct{})
	transport := roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Host == referenceAddress {
			close(referenceStarted)
			<-releaseReference
		}
		return noContentResponse(request), nil
	})
	config := newTestConfig(t, "http://"+referenceAddress, "http://"+candidateAddress)
	config.MaxInFlightRequests = 1
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	serveIngress(t.Context(), t, handler)
	firstDone := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "http://proxy.example/first", nil))
		close(firstDone)
	}()
	select {
	case <-referenceStarted:
	case <-time.After(time.Second):
		t.Fatal("reference request did not start")
	}

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://proxy.example/second", nil))
	assert.Equal(t, http.StatusServiceUnavailable, response.Code)
	close(releaseReference)
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first request did not finish")
	}
	assert.NoError(t, handler.Shutdown(t.Context()))
}

func TestIngressRejectsUnsafeConfiguration(t *testing.T) {
	tests := map[string]struct {
		update  func(*httpprotocol.IngressConfig)
		message string
	}{
		"CandidateMustBeLoopback": {
			update:  func(config *httpprotocol.IngressConfig) { config.Candidate = "http://candidate.example" },
			message: "loopback IP address or a unix socket",
		},
		"UnixBackendSocketMustBeAbsolute": {
			update:  func(config *httpprotocol.IngressConfig) { config.Reference = "http+unix:relative.sock" },
			message: "absolute path or an abstract name",
		},
		"UnixBackendsMustDiffer": {
			update: func(config *httpprotocol.IngressConfig) {
				config.Reference = "http+unix:/tmp/spectre-reference.sock"
				config.Candidate = "http+unix:/tmp/spectre-reference.sock"
			},
			message: "must be different",
		},
		"UnixCandidateTargetsIngress": {
			update: func(config *httpprotocol.IngressConfig) {
				config.Listen = "unix:/tmp/spectre-ingress.sock"
				config.Candidate = "http+unix:/tmp/spectre-ingress.sock"
			},
			message: "must not target the ingress listener",
		},
		"BackendsMustDiffer": {
			update:  func(config *httpprotocol.IngressConfig) { config.Candidate = config.Reference },
			message: "must be different",
		},
		"BackendUserInformation": {
			update:  func(config *httpprotocol.IngressConfig) { config.Reference = "http://user@127.0.0.1:50051" },
			message: "cannot contain user information",
		},
		"BackendPath": {
			update:  func(config *httpprotocol.IngressConfig) { config.Reference = "http://127.0.0.1:50051/base" },
			message: "cannot contain a path",
		},
		"CandidateTimeout": {
			update:  func(config *httpprotocol.IngressConfig) { config.CandidateTimeout = 0 },
			message: "candidate timeout must be positive",
		},
		"ReflectionTimeout": {
			update:  func(config *httpprotocol.IngressConfig) { config.ReflectionTimeout = 0 },
			message: "reflection timeout must be positive",
		},
		"CandidateTargetsIngress": {
			update: func(config *httpprotocol.IngressConfig) {
				config.Listen = "127.0.0.1:50050"
				config.Candidate = "http://127.0.0.1:50050"
			},
			message: "must not target the ingress listener",
		},
		"ReferenceTargetsIngress": {
			update: func(config *httpprotocol.IngressConfig) {
				config.Listen = "127.0.0.1:50050"
				config.Reference = "http://localhost:50050"
			},
			message: "must not target the ingress listener",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			config := newTestConfig(t, "http://127.0.0.1:50051", "http://127.0.0.1:50052")
			test.update(&config)
			_, err := newIngress(t, config, newEngineConfig(t), http.DefaultTransport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

// acceptingAddress is a loopback address that accepts connections until the test
// ends, for a fake backend behind a fake transport.
func acceptingAddress(t *testing.T) string {
	t.Helper()
	listener := listen(t)
	t.Cleanup(func() { _ = listener.Close() })
	return listener.Addr().String()
}

// ingressScript compares, maps, checks or ignores the fixture routes, and compares only the
// status of /failing server errors.
const ingressScript = `
import { ingress, type Bytes, type Text } from "spectre";
import type { Payload } from "test";
ingress.http("GET /failing/{name}").status((status) => status >= 500).match<Text>(({ status }) => ({ status }));
ingress.http("GET /compared/{name}").match<Payload>();
ingress.http("POST /compared/{name}").match<Payload>();
ingress.http("GET /ignored/{name}").ignore();
ingress.http("GET /mapped/{name}").map<Payload, Payload>(({ status, body }, side) => ({ status, body: { value: side === "reference" ? (body?.value ?? "").toUpperCase() : (body?.value ?? "") } }));
ingress.http("GET /mapped/{name}").match<Payload>();
ingress.http("GET /checked/{name}").compare<Payload>((reference, candidate) => reference.body?.value?.length === candidate.body?.value?.length);
ingress.http("/download/{name}").match<Bytes>();
ingress.http("GET /archive/{name}").responseHeader("X-Archive", "yes").match<Bytes>();
ingress.http("GET /archive/{name}").ignore();
`

// comparisonRecord is a "Response comparison completed" log record without its timing.
type comparisonRecord struct {
	Event    string `json:"event"`
	Protocol string `json:"protocol"`
	Route    string `json:"route"`
	Outcome  string `json:"outcome"`
	// Differences are diff lines, as in spectre status.
	Differences []string `json:"differences"`
	Reason      string   `json:"reason"`
}

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	_, err := writer.Write(data)
	assert.NoError(t, err)
	assert.NoError(t, writer.Close())
	return buffer.Bytes()
}

func newTestHandler(t *testing.T, reference, candidate string) *testIngress {
	t.Helper()
	return newTestHandlerWithTransport(t, reference, candidate, http.DefaultTransport)
}

func newTestHandlerWithTransport(t *testing.T, reference, candidate string, transport http.RoundTripper) *testIngress {
	t.Helper()
	config := newTestConfig(t, reference, candidate)
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	return handler
}

// newTestHandlerWithFakeBackends proxies through transport to fake backends, with
// the candidate at candidateAddress.
func newTestHandlerWithFakeBackends(t *testing.T, candidateAddress string, transport http.RoundTripper) *testIngress {
	t.Helper()
	config := newTestConfig(t, "http://"+acceptingAddress(t), "http://"+candidateAddress)
	handler, err := newIngress(t, config, newEngineConfig(t), transport, Some[httpprotocol.DescriptorLoader](matchingDescriptorLoader()))
	assert.NoError(t, err)
	return handler
}

// serveIngress serves handler with ctx until the test ends. Responses are compared
// only once it is ready, so it returns after that.
func serveIngress(ctx context.Context, t *testing.T, handler *testIngress) {
	t.Helper()
	startIngress(ctx, t, handler)
	awaitReadiness(t, handler, http.StatusNoContent)
}

// startIngress serves handler with ctx until the test ends, without waiting for it.
func startIngress(ctx context.Context, t *testing.T, handler *testIngress) {
	t.Helper()
	listener := listen(t)
	ctx, cancel := context.WithCancel(ctx)
	serveDone := make(chan error, 1)
	go func() { serveDone <- handler.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-serveDone:
			assert.NoError(t, err)
		case <-time.After(5 * time.Second):
			t.Error("ingress server did not stop after cancellation")
		}
	})
}

// awaitReadiness waits for handler's readiness endpoint to answer status.
func awaitReadiness(t *testing.T, handler *testIngress, status int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if response.Code == status {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("ingress readiness did not become %d", status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func newTestConfig(t *testing.T, reference, candidate string) httpprotocol.IngressConfig {
	t.Helper()
	config := httpprotocol.NewIngressConfig()
	config.Listen = "127.0.0.1:0"
	config.Reference = reference
	config.Candidate = candidate
	config.CandidateTimeout = time.Second
	return config
}

func newEngineConfig(t *testing.T) engine.Config {
	t.Helper()
	config := engine.NewConfig()
	config.Comparison.ScriptsDir = t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(config.Comparison.ScriptsDir, "ingress.ts"), []byte(ingressScript), 0o600))
	set, err := matchingDescriptorLoader().Load(t.Context(), "")
	assert.NoError(t, err)
	config.Comparison.Schema.SchemaDir = writeSchemaDir(t, set)
	return config
}

// withLogs returns a test context whose logger writes JSON records to logs.
func withLogs(t *testing.T, logs *syncBuffer) context.Context {
	t.Helper()
	return logger.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
}

func noContentResponse(request *http.Request) *http.Response {
	return &http.Response{
		StatusCode: http.StatusNoContent,
		Header:     make(http.Header),
		Body:       http.NoBody,
		Request:    request,
	}
}

func jsonResponse(request *http.Request, body string) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Type": []string{"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       request,
	}
}

func readRequest(t *testing.T, request *http.Request) requestView {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	assert.NoError(t, err)
	return requestView{
		Method: request.Method,
		Path:   request.URL.Path,
		Query:  request.URL.RawQuery,
		Header: request.Header.Get("X-Test"),
		Body:   string(body),
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

type descriptorLoaderFunc func(context.Context, string) (*descriptorpb.FileDescriptorSet, error)

func (f descriptorLoaderFunc) Load(ctx context.Context, endpoint string) (*descriptorpb.FileDescriptorSet, error) {
	return f(ctx, endpoint)
}

// shortSocketDir returns a temporary directory with a short path so unix socket
// names stay within the operating system's limit.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	// A short base path keeps unix socket names within the 104-byte OS limit.
	dir, err := os.MkdirTemp("/tmp", "spectre") //nolint:usetesting // t.TempDir's base path is too long for unix sockets.
	assert.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	return dir
}

// serveUnix runs handler on a unix socket listener and stops it when the test ends.
func serveUnix(t *testing.T, socket string, handler http.Handler) {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", socket)
	assert.NoError(t, err)
	server := &http.Server{Handler: handler}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve unix backend: %v", err)
		}
	}()
	t.Cleanup(func() { assert.NoError(t, server.Close()) })
}

func writeDescriptorsDir(t *testing.T, set *descriptorpb.FileDescriptorSet) string {
	t.Helper()
	data, err := proto.Marshal(set)
	assert.NoError(t, err)
	dir := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(dir, "descriptors.pb"), data, 0o600))
	return dir
}

func writeSchemaDir(t *testing.T, set *descriptorpb.FileDescriptorSet) string {
	t.Helper()
	declarations, err := descriptors.Declarations(t.Context(), set)
	assert.NoError(t, err)
	dir := t.TempDir()
	for name, declaration := range declarations {
		target := filepath.Join(dir, filepath.FromSlash(name))
		assert.NoError(t, os.MkdirAll(filepath.Dir(target), 0o750))
		assert.NoError(t, os.WriteFile(target, []byte(declaration), 0o600))
	}
	return dir
}

func matchingDescriptorLoader() descriptorLoaderFunc {
	return func(ctx context.Context, endpoint string) (*descriptorpb.FileDescriptorSet, error) {
		_, _ = ctx, endpoint
		return &descriptorpb.FileDescriptorSet{File: []*descriptorpb.FileDescriptorProto{{
			Name:    new("test.proto"),
			Package: new("test"),
			Syntax:  new("proto3"),
			MessageType: []*descriptorpb.DescriptorProto{{
				Name: new("Payload"),
				Field: []*descriptorpb.FieldDescriptorProto{{
					Name: new("value"), Number: new(int32(1)), Type: descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
				}},
			}},
			Service: []*descriptorpb.ServiceDescriptorProto{{
				Name: new("Echo"),
				Method: []*descriptorpb.MethodDescriptorProto{{
					Name: new("Get"), InputType: new(".test.Payload"), OutputType: new(".test.Payload"),
				}, {
					Name: new("Watch"), InputType: new(".test.Payload"), OutputType: new(".test.Payload"), ServerStreaming: new(true),
				}},
			}},
		}}}, nil
	}
}

type blockingBody struct {
	data   []byte
	closed chan struct{}
	once   sync.Once
}

type closeObservedListener struct {
	net.Listener
	closed chan struct{}
	once   sync.Once
}

func newCloseObservedListener(listener net.Listener) *closeObservedListener {
	return &closeObservedListener{Listener: listener, closed: make(chan struct{})}
}

func (l *closeObservedListener) closedSignal() <-chan struct{} {
	return l.closed
}

func (l *closeObservedListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

func newBlockingBody(data []byte) *blockingBody {
	return &blockingBody{data: data, closed: make(chan struct{})}
}

func (b *blockingBody) Read(data []byte) (int, error) {
	if len(b.data) > 0 {
		n := copy(data, b.data)
		b.data = b.data[n:]
		return n, nil
	}
	<-b.closed
	return 0, io.EOF
}

func (b *blockingBody) Close() error {
	b.once.Do(func() { close(b.closed) })
	return nil
}
