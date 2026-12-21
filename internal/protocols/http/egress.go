package http

import (
	"context"
	"io"
	"maps"
	"net"
	nethttp "net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/gobwas/glob"

	"github.com/block/spectre/internal/baggage"
	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/descriptors"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/httpservice"
	"github.com/block/spectre/internal/httpservice/health"
	"github.com/block/spectre/internal/httpservice/logging"
	"github.com/block/spectre/internal/logger"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/netaddr"
	"github.com/block/spectre/internal/protocols"
	"github.com/block/spectre/internal/protocols/http/message"
	"github.com/block/spectre/internal/protocols/http/route"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/proxy"
	"github.com/block/spectre/internal/schema"
)

// Egress serves reference and candidate traffic on separate listeners. Candidate
// requests never reach a dependency under any condition.
type Egress struct {
	serve        httpservice.ServeConfig
	maxBodyBytes int
	transport    nethttp.RoundTripper
	destinations []destination
	listeners    []*netaddr.Endpoint
	candidates   *proxy.Candidates
	requests     chan struct{}
	decoder      *message.Decoder
	// memory holds decoded source responses, which outlive their recordings.
	memory           *proxy.Budget
	referencePoint   *point
	candidatePoint   *point
	referenceHandler nethttp.Handler
	candidateHandler nethttp.Handler
	health           *health.Handler
}

// NewEgress constructs an egress proxy on the shared side that the mirror owns. The
// mirror closes and shuts the side down, and marks the proxy unready.
func NewEgress(
	ctx context.Context,
	config EgressConfig,
	handle script.Handle,
	scripts *comparison.Scripts,
	side protocols.Side,
	transport nethttp.RoundTripper,
) (*Egress, error) {
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if transport == nil {
		return nil, errors.New("transport is required")
	}
	if scripts == nil || side.Spools == nil || side.Candidates == nil || side.Health == nil {
		return nil, errors.New("scripts, spools, candidates and health are required")
	}
	candidateListen := netaddr.ParseListen(config.CandidateListen)
	if !candidateListen.IsUnix() && !candidateListen.IsLoopback() {
		return nil, errors.New("candidate listener must use a loopback IP address or a unix socket")
	}
	listeners := []*netaddr.Endpoint{netaddr.ParseListen(config.ReferenceListen), candidateListen}
	destinations, err := egressDestinations(ctx, config.Destinations, transport, listeners)
	if err != nil {
		return nil, err
	}
	static, err := descriptors.LoadDescriptorSets(config.Descriptors)
	if err != nil {
		return nil, errors.Wrap(err, "load static descriptors")
	}
	declared := handle.Declared(scripts.Program())
	routes, err := route.NewMatcher(declared.Egress.Rules, declared.Ingress.Rules)
	if err != nil {
		return nil, errors.Wrap(err, "configure request hashing")
	}
	decoder, err := message.New(scripts, handle, static, routes, config.ComparisonMaxBodyBytes)
	if err != nil {
		return nil, errors.Wrap(err, "configure request decoding")
	}
	egress := &Egress{
		serve:        config.ServeConfig(),
		maxBodyBytes: config.ComparisonMaxBodyBytes,
		transport:    transport,
		destinations: destinations,
		listeners:    listeners,
		candidates:   side.Candidates,
		requests:     make(chan struct{}, config.MaxInFlightRequests),
		decoder:      decoder,
		// Recordings are replayed, so they keep bodies of any size the spools hold.
		referencePoint: newPoint(side.Reference, side.Spools, None[int](), false, true),
		candidatePoint: newPoint(side.Candidate, side.Spools, None[int](), false, true),
		memory:         side.Spools.Memory(),
		health:         side.Health,
	}
	egress.referenceHandler = logging.New(nethttp.HandlerFunc(egress.serveReference), logger.EventReceived)
	egress.candidateHandler = logging.New(nethttp.HandlerFunc(egress.serveCandidate), logger.EventReceived)
	return egress, nil
}

// destination is the upstream of the request hosts its pattern matches.
type destination struct {
	pattern *glob.Pattern
	proxy   *httputil.ReverseProxy
}

// egressDestinations returns the configured destinations in host pattern order.
func egressDestinations(ctx context.Context, upstreams map[string]string, transport nethttp.RoundTripper,
	listeners []*netaddr.Endpoint,
) ([]destination, error) {
	destinations := make([]destination, 0, len(upstreams))
	seen := map[string]bool{}
	for _, host := range slices.Sorted(maps.Keys(upstreams)) {
		upstream := upstreams[host]
		name := strings.ToLower(host)
		if name == "" || strings.Contains(name, ":") {
			return nil, errors.Errorf("destination host %q must be a host name without a port", host)
		}
		if seen[name] {
			return nil, errors.Errorf("destination host %q is configured more than once", host)
		}
		seen[name] = true
		endpoint, err := netaddr.ParseBackend(upstream)
		if err != nil {
			return nil, errors.Wrapf(err, "parse destination %q", host)
		}
		if targetsListener(endpoint, listeners) {
			return nil, errors.Errorf("destination %q must not target an egress listener", host)
		}
		pattern, err := glob.Compile(name)
		if err != nil {
			return nil, errors.Wrapf(err, "destination host %q is not a valid glob", host)
		}
		proxy, err := NewReverseProxy(ctx, endpoint, transport, false)
		if err != nil {
			return nil, errors.Wrapf(err, "proxy destination %q", host)
		}
		destinations = append(destinations, destination{pattern: pattern, proxy: proxy})
	}
	return destinations, nil
}

// Serve accepts reference and candidate traffic until the context is cancelled or a
// server fails. Readiness turns true once the servers start.
func (e *Egress) Serve(ctx context.Context, reference net.Listener, candidate net.Listener) error {
	bindings := []httpservice.Binding{
		httpservice.NewBinding(reference, e.referenceHandler),
		httpservice.NewBinding(candidate, e.candidateHandler),
	}
	lifecycle := httpservice.NewLifecycle(e.markReady, func() {}, func(context.Context) error { return nil })
	return errors.Wrap(httpservice.Serve(ctx, e.serve, bindings, lifecycle), "serve egress")
}

// Health reports the egress readiness.
func (e *Egress) Health() *health.Handler {
	return e.health
}

func (e *Egress) markReady(context.Context) {
	e.health.SetReady(true)
}

// serveReference forwards immediately. The engine identifies a copy of the
// request in parallel, so a failure to identify it never affects the reference.
func (e *Egress) serveReference(writer nethttp.ResponseWriter, request *nethttp.Request) {
	release, admitted := e.admit().Get()
	if !admitted {
		nethttp.Error(writer, "egress request capacity exceeded", nethttp.StatusServiceUnavailable)
		return
	}
	defer release()
	ctx := request.Context()
	// Taking the ID before the request is copied keeps it out of hashing.
	requestID, err := baggage.TakeRequestID(request.Header)
	if err != nil {
		logger.FromContext(ctx).WarnContext(ctx, "Reference request is not paired", "error", err)
	}
	upstream := e.upstream(request)
	// Snapshot the request now, because the engine may decode it after the handler returns.
	snapshot := newMessageRequest(request)
	plan := e.decoder.Requests(snapshot.Method, snapshot.Host, snapshot.Path)
	route := e.route(plan.Route(), request)
	ignored := ignores(plan.Rule())
	var captured requestSink = newRequestCapture(e.maxBodyBytes)
	if plan.Digests(model.Reference) {
		captured = newRequestDigest(request.Header)
	}
	outbound := request.Clone(ctx)
	switch {
	case !upstream.Ok():
		captured.closeWriter(errors.New("request has no usable destination"))
	case isEmpty(request) || ignored:
		// The reverse proxy drops empty bodies without closing them.
		captured.closeWriter(io.EOF)
	default:
		outbound.Body = newTeeBody(request.Body, captured)
	}
	sent := newOrigin(snapshot.Method, snapshot.Header)
	reference := referenceRequest{plan: plan, sent: sent, captured: captured, snapshot: snapshot}
	payload := func(ctx context.Context) (schema.Value, error) {
		paired, err := e.pairReference(ctx, reference)
		if err != nil {
			sent.resolve(message.ResolvedRequest{}, err)
		}
		return paired, err
	}
	resolve := func(ctx context.Context) error {
		_, err := payload(ctx)
		return err
	}
	decode, replaced := e.referenceDecoder(plan.Rule(), sent, requestID, route, resolve)
	// Requests that the candidate never sends are forwarded unpaired.
	pairedID := requestID
	if ignored || replaced {
		pairedID = None[engine.RequestID]()
	}
	decision, err := e.referencePoint.process(processing(ctx, plan.Optional()), pairedID, route, None[string](), payload)
	if err != nil {
		logger.FromContext(ctx).ErrorContext(ctx, "Reference request was not recorded", "error", err)
		forwardUnrecorded(writer, outbound, upstream)
		return
	}
	e.referencePoint.respond(writer, outbound, decision, upstream, decode)
}

// admit takes a slot of the egress's request capacity, and returns the function that gives it back.
func (e *Egress) admit() Option[func()] {
	select {
	case e.requests <- struct{}{}:
		return Some(func() { <-e.requests })
	default:
		return None[func()]()
	}
}

// ignores reports whether the rule that decides a request ignores it.
func ignores(rule Option[script.EgressRule]) bool {
	deciding, decided := rule.Get()
	if !decided {
		return false
	}
	_, ignored := deciding.Action.(rules.ActionIgnore)
	return ignored
}

func isEmpty(request *nethttp.Request) bool {
	return request.Body == nil || request.Body == nethttp.NoBody || request.ContentLength == 0
}

// processing is the context that the engine processes a request in, which tells it whether the
// request is optional.
func processing(ctx context.Context, optional bool) context.Context {
	if optional {
		return engine.WithOptionalRequest(ctx)
	}
	return ctx
}

// forwardUnrecorded sends a request on that the engine could not record, or fails it when it has no destination.
func forwardUnrecorded(writer nethttp.ResponseWriter, outbound *nethttp.Request, upstream Option[*httputil.ReverseProxy]) {
	if destination, ok := upstream.Get(); ok {
		destination.ServeHTTP(writer, outbound)
		return
	}
	writer.WriteHeader(nethttp.StatusBadGateway)
}

// referenceRequest is a reference request as the engine pairs it: its plan, what it was sent as, and
// the body being captured.
type referenceRequest struct {
	plan     message.RequestPlan
	sent     *origin
	captured requestSink
	snapshot message.Request
}

// pairReference resolves a captured reference request, and returns what pairs it.
func (e *Egress) pairReference(ctx context.Context, reference referenceRequest) (schema.Value, error) {
	snapshot, sent := reference.snapshot, reference.sent
	if _, configured := e.destination(snapshot.Host); !configured {
		return nil, errors.Errorf("reference request to unconfigured host %q", snapshot.Host)
	}
	if err := reference.captured.fill(ctx, &snapshot); err != nil {
		return nil, err
	}
	resolved, err := reference.plan.Resolve(ctx, model.Reference, snapshot)
	sent.resolve(resolved, err)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	paired, ok := resolved.Paired.Get()
	if !ok {
		return nil, errors.New("reference request is ignored")
	}
	return paired, nil
}

// referenceDecoder keeps the reference request on its recording, and hashes the responses that decode as
// Bytes. A request that a replacement splits is split once recorded, and then replaced is true.
func (e *Egress) referenceDecoder(rule Option[script.EgressRule], sent *origin, requestID Option[engine.RequestID], route model.Route,
	resolve func(ctx context.Context) error,
) (decode responseDecoder, replaced bool) {
	decode = noDecode().withOrigin(sent)
	deciding, decided := rule.Get()
	if !decided {
		return decode, false
	}
	if name, claimed := e.decoder.SourceReply(deciding.Selector.Pattern).Get(); claimed {
		decode = decode.withDigests(name == javascript.BytesTypeName)
	}
	split, splits := deciding.Action.(rules.ActionSplit)
	if !splits {
		return decode, false
	}
	decode = decode.withDigests(split.UsingTypes[1] == javascript.BytesTypeName)
	if id, mirrored := requestID.Get(); mirrored {
		decode = decode.afterRecording(func(ctx context.Context, recorded *recording) {
			e.split(ctx, splitRequest{id: id, route: route, resolve: resolve}, split, recorded)
		})
	}
	return decode, true
}

// splitRequest is a reference request that a replacement splits, with what resolves it.
type splitRequest struct {
	id      engine.RequestID
	route   model.Route
	resolve func(ctx context.Context) error
}

// split offers the replies that a replacement builds from a recorded reference response, in place of the
// reference's own request. A response that cannot be read offers nothing, so claims of it find no reference.
func (e *Egress) split(ctx context.Context, request splitRequest, action rules.ActionSplit, recorded *recording) {
	log := logger.FromContext(ctx)
	route := request.route
	sent, _ := recorded.request().Get()
	// The engine never identifies a request that is split, so the request is resolved here.
	if err := request.resolve(ctx); err != nil {
		e.unable(ctx, route, errors.Wrap(err, "decode the request to split"))
		return
	}
	payload, err := sent.referencePayload(ctx)
	if err != nil {
		e.unable(ctx, route, errors.Wrap(err, "decode the request to split"))
		return
	}
	response, hold, err := recorded.response(ctx, e.maxBodyBytes, e.memory)
	if err != nil {
		e.unable(ctx, route, errors.Wrap(err, "read the response to split"))
		return
	}
	defer hold.Release()
	content := sent.sourceResponse(e.decoder, action.UsingTypes[1], response)
	replied, ok := content.Message.Get()
	if !ok {
		log.DebugContext(ctx, "Reference response is not split", "route", route, "failure", content.Failure)
		return
	}
	offered, err := e.decoder.Split(ctx, action, payload, replied)
	if err != nil {
		e.unable(ctx, route, errors.Wrap(err, "split the response"))
		return
	}
	for _, offer := range offered {
		e.offer(ctx, request.id, offer)
	}
}

// offer hands the engine a reply for the candidate's request to a replacement's target.
func (e *Egress) offer(ctx context.Context, requestID engine.RequestID, offered message.Offered) {
	pairing := offered.Pairing
	decision, err := e.referencePoint.process(processing(ctx, pairing.Optional), Some(requestID), pairing.Route, None[string](),
		func(context.Context) (schema.Value, error) { return pairing.Paired, nil })
	forward, ok := decision.(engine.DecisionForward)
	if err != nil || !ok {
		logger.FromContext(ctx).ErrorContext(ctx, "Offered reply was not recorded", "route", pairing.Route, "error", err)
		return
	}
	e.referencePoint.accept(ctx, forward.Exchange, engine.Response{
		Raw: newOfferedReply(pairing.Payload, offered.Reply),
		Decode: func(context.Context) engine.Content {
			return engine.Content{Failure: Some(errors.New("offered replies are not compared"))}
		},
	})
}

// diverged quarantines the candidate for a request that a compare rule's check rejects. The difference
// names no value, because the check says only whether the requests are equivalent.
func (e *Egress) diverged(ctx context.Context, route model.Route) {
	e.candidates.Quarantine(ctx, model.QuarantineReason{
		Kind:        model.QuarantineDivergent,
		Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: route}),
		Differences: []model.Difference{{Path: "$", Change: model.ChangeChanged, Count: 1}},
	})
}

// unable quarantines the candidate for reference traffic that cannot be paired.
func (e *Egress) unable(ctx context.Context, route model.Route, cause error) {
	e.candidates.Quarantine(ctx, model.QuarantineReason{
		Kind:    model.QuarantineUnable,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: route}),
		Detail:  cause.Error(),
	})
}

// destination returns the upstream of the first destination that matches a host,
// ignoring any port.
func (e *Egress) destination(host string) (proxy *httputil.ReverseProxy, configured bool) {
	name := hostname(host)
	for _, destination := range e.destinations {
		if destination.pattern.Match(name) {
			return destination.proxy, true
		}
	}
	return nil, false
}

// upstream returns the destination for a request's host. Other hosts are reached
// over plaintext HTTP as received, unless they would loop back to egress.
func (e *Egress) upstream(request *nethttp.Request) Option[*httputil.ReverseProxy] {
	if destination, configured := e.destination(request.Host); configured {
		return Some(destination)
	}
	endpoint, err := netaddr.ParseBackend("http://" + request.Host)
	if err == nil && targetsListener(endpoint, e.listeners) {
		err = errors.New("host targets an egress listener")
	}
	var destination *httputil.ReverseProxy
	if err == nil {
		destination, err = NewReverseProxy(request.Context(), endpoint, e.transport, false)
	}
	if err != nil {
		logger.FromContext(request.Context()).ErrorContext(request.Context(), "Reference request has no usable destination", "host", request.Host, "error", err)
		return None[*httputil.ReverseProxy]()
	}
	return Some(destination)
}

// serveCandidate replays the matching reference response. The engine quarantines
// the candidate when no reference matches.
func (e *Egress) serveCandidate(writer nethttp.ResponseWriter, request *nethttp.Request) {
	ctx, cancel := context.WithCancel(request.Context())
	defer cancel()
	run, admitted := e.candidates.Start(ctx, cancel).Get()
	if !admitted {
		nethttp.Error(writer, "candidate requests are refused", nethttp.StatusServiceUnavailable)
		return
	}
	defer e.candidates.Finish(run)
	plan := e.decoder.Requests(request.Method, request.Host, request.URL.EscapedPath())
	route := e.route(plan.Route(), request)
	requestID, err := baggage.TakeRequestID(request.Header)
	if err != nil {
		e.candidates.Quarantine(ctx, model.QuarantineReason{
			Kind:    model.QuarantinePairing,
			Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: route}),
			Detail:  err.Error(),
		})
		nethttp.Error(writer, "request ID is invalid", nethttp.StatusBadGateway)
		return
	}
	candidate := candidateRequest{request: request, plan: plan, id: requestID, route: route}
	if rule, decided := plan.Rule().Get(); decided {
		switch action := rule.Action.(type) {
		case rules.ActionIgnore:
			e.refuse(ctx, writer, route, "candidate sent a request whose rule ignores the reference's")
			return
		case rules.ActionSplit:
			e.refuse(ctx, writer, route, "candidate sent a request whose rule splits the reference's into other requests")
			return
		case rules.ActionCombine:
			e.combine(ctx, writer, candidate, action)
			return
		case rules.ActionMap, rules.ActionMatch, rules.ActionCompare:
		}
	}
	e.claim(ctx, writer, candidate)
}

// refuse quarantines the candidate for a request that no reference request can pair with.
func (e *Egress) refuse(ctx context.Context, writer nethttp.ResponseWriter, route model.Route, detail string) {
	e.candidates.Quarantine(ctx, model.QuarantineReason{
		Kind:    model.QuarantineUnmatched,
		Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: route}),
		Detail:  detail,
	})
	nethttp.Error(writer, "no reference request can answer the request", nethttp.StatusBadGateway)
}

// candidateRequest is a candidate request with the plan that its rules give it, and the ID and route
// it pairs by.
type candidateRequest struct {
	request *nethttp.Request
	plan    message.RequestPlan
	id      Option[engine.RequestID]
	route   model.Route
}

// resolveCandidate captures a candidate request and applies the rules to it.
func (e *Egress) resolveCandidate(ctx context.Context, candidate candidateRequest) (message.ResolvedRequest, error) {
	request := candidate.request
	if _, configured := e.destination(request.Host); !configured {
		return message.ResolvedRequest{}, errors.Errorf("candidate request to unconfigured host %q", request.Host)
	}
	captured, err := e.captureCandidate(ctx, request, candidate.plan.Digests(model.Candidate))
	if err != nil {
		return message.ResolvedRequest{}, err
	}
	resolved, err := candidate.plan.Resolve(ctx, model.Candidate, captured)
	return resolved, errors.WithStack(err)
}

// captureCandidate describes a candidate request with its body, or only its digest when digests is true.
func (e *Egress) captureCandidate(ctx context.Context, request *nethttp.Request, digests bool) (message.Request, error) {
	captured := newMessageRequest(request)
	if digests {
		// The body is never forwarded, so only its digest is kept.
		digester := message.NewDigester(request.Header)
		_, err := io.Copy(digester, request.Body)
		digester.Close(err)
		digest, err := digester.Wait(ctx)
		captured.Digest = Some(digest)
		return captured, errors.Wrap(err, "digest candidate request body")
	}
	limit := e.maxBodyBytes
	body, err := io.ReadAll(io.LimitReader(request.Body, int64(limit)+1))
	captured.Body, captured.Overflow = body[:min(len(body), limit)], len(body) > limit
	return captured, errors.Wrap(err, "read candidate request body")
}

// claim answers a candidate request with the reference's response to the equivalent request.
func (e *Egress) claim(ctx context.Context, writer nethttp.ResponseWriter, candidate candidateRequest) {
	request, route := candidate.request, candidate.route
	var resolved message.ResolvedRequest
	payload := func(ctx context.Context) (schema.Value, error) {
		var err error
		resolved, err = e.resolveCandidate(ctx, candidate)
		if err != nil {
			return nil, err
		}
		paired, ok := resolved.Paired.Get()
		if !ok {
			return nil, errors.New("candidate request is ignored")
		}
		return paired, nil
	}
	decision, err := e.candidatePoint.process(ctx, candidate.id, route, None[string](), payload)
	if err != nil {
		nethttp.Error(writer, "no matching reference response", nethttp.StatusBadGateway)
		return
	}
	switch decision := decision.(type) {
	case engine.DecisionIntercept:
		if !e.accepts(ctx, route, resolved, decision.Raw) {
			decision.Raw.Release()
			nethttp.Error(writer, "candidate request differs from the reference's", nethttp.StatusBadGateway)
			return
		}
		if offered, isOffered := decision.Raw.(*offeredReply); isOffered {
			e.answer(writer, request, route, offered.answer())
			return
		}
		e.candidatePoint.respond(writer, request, decision, None[*httputil.ReverseProxy](), noDecode())
	case engine.DecisionForward:
		logger.FromContext(ctx).ErrorContext(ctx, "Forward decision reached a candidate request")
		nethttp.Error(writer, "candidate requests are never forwarded", nethttp.StatusBadGateway)
	}
}

// accepts reports whether the rule that decided the candidate's request lets it pair with the claimed
// reference's. A compare rule's check that rejects it, or fails, quarantines the candidate.
func (e *Egress) accepts(ctx context.Context, route model.Route, candidate message.ResolvedRequest, claimed engine.Raw) bool {
	rule, decided := candidate.Rule.Get()
	if !decided {
		return true
	}
	action, compares := rule.Action.(rules.ActionCompare)
	if !compares {
		return true
	}
	equivalent, err := e.compare(ctx, action, candidate, claimed)
	if err != nil {
		e.unable(ctx, route, errors.Wrap(err, "compare request"))
		return false
	}
	if !equivalent {
		e.diverged(ctx, route)
	}
	return equivalent
}

// compare runs a compare rule's check on the candidate's request and the claimed reference's.
func (e *Egress) compare(ctx context.Context, action rules.ActionCompare, candidate message.ResolvedRequest, claimed engine.Raw) (bool, error) {
	reference, ok := claimed.(referenceRaw)
	if !ok {
		return false, errors.Errorf("engine matched %T for a candidate request", claimed)
	}
	referencePayload, err := reference.referencePayload(ctx)
	if err != nil {
		return false, err
	}
	candidatePayload, ok := candidate.Payload.Get()
	if !ok {
		return false, errors.New("candidate request has no payload")
	}
	return errors.WithStack2(e.decoder.Accepts(ctx, action, referencePayload, candidatePayload))
}

// combine answers a candidate request with the response that a replacement builds from the
// reference's responses to its sources.
func (e *Egress) combine(ctx context.Context, writer nethttp.ResponseWriter, candidate candidateRequest, action rules.ActionCombine) {
	request, route := candidate.request, candidate.route
	resolved, err := e.resolveCandidate(ctx, candidate)
	payload, ok := resolved.Payload.Get()
	if err != nil || !ok {
		e.unable(ctx, route, errors.Wrap(err, "decode candidate request"))
		nethttp.Error(writer, "replacement request cannot be decoded", nethttp.StatusBadGateway)
		return
	}
	claim := func(ctx context.Context, source string, pairing message.Pairing, reply schema.TypeRef) (schema.Value, error) {
		return e.claimSource(ctx, candidate.id, source, pairing, reply)
	}
	answer, err := e.decoder.Combine(ctx, action, payload, claim)
	if failed, claimFailed := errors.AsType[claimError](err); claimFailed {
		logger.FromContext(ctx).DebugContext(ctx, "Candidate replacement claimed no reference response", "error", failed)
		nethttp.Error(writer, "no matching reference response", nethttp.StatusBadGateway)
		return
	}
	if err != nil {
		e.unable(ctx, route, errors.Wrap(err, "replacement failed"))
		nethttp.Error(writer, "the replacement failed", nethttp.StatusBadGateway)
		return
	}
	e.answer(writer, request, route, answer)
}

// claimSource waits for the reference's response to a request that a replacement builds, and decodes it as
// reply. The engine has already quarantined the candidate when there is none.
func (e *Egress) claimSource(ctx context.Context, requestID Option[engine.RequestID], source string,
	pairing message.Pairing, reply schema.TypeRef,
) (schema.Value, error) {
	decision, err := e.candidatePoint.process(ctx, requestID, pairing.Route, None[string](),
		func(context.Context) (schema.Value, error) { return pairing.Paired, nil })
	if err != nil {
		return nil, newClaimError(err)
	}
	intercept, ok := decision.(engine.DecisionIntercept)
	if !ok {
		return nil, errors.Errorf("engine decided %T for a claim of %s", decision, source)
	}
	defer intercept.Raw.Release()
	if err := e.checkClaimed(ctx, intercept.Raw, pairing, source); err != nil {
		return nil, err
	}
	return e.claimedReply(ctx, intercept.Raw, source, reply)
}

// checkClaimed fails unless a compare rule's check accepts the candidate's request as the claimed
// reference's. A request it rejects quarantines the candidate.
func (e *Egress) checkClaimed(ctx context.Context, claimed engine.Raw, pairing message.Pairing, source string) error {
	action, compares := pairing.Compare.Get()
	if !compares {
		return nil
	}
	reference, referenced := claimed.(referenceRaw)
	if !referenced {
		return errors.Errorf("engine matched %T for a claim of %s", claimed, source)
	}
	referencePayload, err := reference.referencePayload(ctx)
	if err != nil {
		return err
	}
	equivalent, err := e.decoder.Accepts(ctx, action, referencePayload, pairing.Payload)
	if err != nil {
		return errors.Wrapf(err, "compare claim of %s", source)
	}
	if !equivalent {
		e.diverged(ctx, pairing.Route)
		return newClaimError(errors.New("candidate request differs from the reference request"))
	}
	return nil
}

// claimedReply decodes the claimed reference's response to a replacement's source as reply.
func (e *Egress) claimedReply(ctx context.Context, claimed engine.Raw, source string, reply schema.TypeRef) (schema.Value, error) {
	switch raw := claimed.(type) {
	case *offeredReply:
		return raw.answer(), nil
	case *recording:
		sent, _ := raw.request().Get()
		response, hold, err := raw.response(ctx, e.maxBodyBytes, e.memory)
		if err != nil {
			return nil, errors.Wrapf(err, "read the reference response to %s", source)
		}
		defer hold.Release()
		content := sent.sourceResponse(e.decoder, reply, response)
		decoded, decodable := content.Message.Get()
		if !decodable {
			failure, _ := content.Failure.Get()
			return nil, errors.Wrapf(failure, "decode the reference response to %s", source)
		}
		return decoded, nil
	}
	return nil, errors.Errorf("engine matched %T for a claim of %s", claimed, source)
}

// answer writes a replacement response. One that cannot be encoded quarantines the
// candidate, because the candidate would otherwise see a response the reference never could.
func (e *Egress) answer(writer nethttp.ResponseWriter, request *nethttp.Request, route model.Route, answer schema.Value) {
	encoded, err := e.decoder.Answer(request.Header, answer)
	if err != nil {
		e.candidates.Quarantine(request.Context(), model.QuarantineReason{
			Kind:    model.QuarantineUnable,
			Traffic: Some(model.Traffic{Direction: model.Egress, Protocol: script.Protocol, Route: route}),
			Detail:  errors.Wrap(err, "encode replacement response").Error(),
		})
		nethttp.Error(writer, "replacement response cannot be encoded", nethttp.StatusBadGateway)
		return
	}
	maps.Copy(writer.Header(), encoded.Header)
	writer.Header().Set("Content-Length", strconv.Itoa(len(encoded.Body)))
	writer.WriteHeader(nethttp.StatusOK)
	if _, err := writer.Write(encoded.Body); err != nil {
		logger.FromContext(request.Context()).WarnContext(request.Context(), "Replacement response was not written", "error", err)
	}
}

// route names a request by the pattern of the rule that selects it, so requests that differ only
// in path wildcards pair. Others are named by method, host without any port, and path.
func (e *Egress) route(selected Option[model.Route], request *nethttp.Request) model.Route {
	if declared, ok := selected.Get(); ok {
		return declared
	}
	return model.Route(request.Method + " " + hostname(request.Host) + request.URL.EscapedPath())
}

// newMessageRequest describes a request without its body, detached from the
// request's own header map.
func newMessageRequest(request *nethttp.Request) message.Request {
	return message.Request{
		Method:   request.Method,
		Host:     request.Host,
		Path:     request.URL.EscapedPath(),
		RawQuery: request.URL.RawQuery,
		Header:   request.Header.Clone(),
	}
}

// hostname selects a destination by host name alone, ignoring any port.
func hostname(host string) string {
	return strings.ToLower((&url.URL{Host: host}).Hostname())
}

func targetsListener(endpoint *netaddr.Endpoint, listeners []*netaddr.Endpoint) bool {
	return slices.ContainsFunc(listeners, endpoint.TargetsListener)
}
