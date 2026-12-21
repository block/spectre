package message

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

// ResponsePlan decodes the responses to one ingress request. Its rules select
// each response's decoding when it arrives; a response none selects uses unruled.
type ResponsePlan struct {
	decoder *Decoder
	request script.Request
	rules   []script.Rule
	plan    rules.Plan[script.IngressSelector]
	// requested is the request's wire, if its content type names one.
	requested wire
	unruled   decoding
	// unsupported is why SPECTRE cannot compare any response to the request.
	unsupported Option[string]
}

func newResponsePlan(decoder *Decoder, request script.Request, declared []script.Rule, unruled decoding) ResponsePlan {
	requested, err := requestWire(request.Header.Get("Content-Type"))
	if err != nil {
		requested = wireHTTPJSON
	}
	return ResponsePlan{decoder: decoder, request: request, rules: declared, plan: rules.NewPlan(declared), requested: requested, unruled: unruled}
}

func ignoredResponsePlan(decoder *Decoder, request script.Request, reason string) ResponsePlan {
	return ResponsePlan{decoder: decoder, request: request, unruled: ignoredDecoding(reason)}
}

func unsupportedResponsePlan(decoder *Decoder, request script.Request, reason string) ResponsePlan {
	return ResponsePlan{decoder: decoder, request: request, unruled: failedDecoding(errors.New(reason)), unsupported: Some(reason)}
}

// Unsupported returns why the responses cannot be compared, if SPECTRE does not
// support comparing them. Unlike an ignored request, this quarantines the candidate.
func (p ResponsePlan) Unsupported() Option[string] {
	return p.unsupported
}

// Ignored returns why the responses are never compared, if that is known before any arrives.
func (p ResponsePlan) Ignored() Option[string] {
	if len(p.rules) > 0 {
		return None[string]()
	}
	return p.unruled.skipped()
}

// Digests reports whether a rule may compare a response by its body's digest, so the
// body must be hashed as it arrives.
func (p ResponsePlan) Digests() bool {
	for _, rule := range p.rules {
		var types []schema.TypeRef
		switch action := rule.Action.(type) {
		case rules.ActionMap:
			types = action.Types
		case rules.ActionMatch:
			types = action.Types
		case rules.ActionCompare:
			types = action.Types
		case rules.ActionIgnore, rules.ActionCombine, rules.ActionSplit:
		}
		if slices.Contains(types, javascript.BytesTypeName) {
			return true
		}
	}
	return false
}

// isDigest reports whether a body type is the Digest that Bytes matches decode.
func isDigest(declared schema.Type) bool {
	object, ok := declared.(*schema.ObjectType)
	return ok && object.Name == script.Digest
}

// Decode returns a response's comparable content, as side's response.
func (p ResponsePlan) Decode(ctx context.Context, side model.Side, response Response) engine.Content {
	return p.Select(ctx, side, response.StatusCode, response.Header).Decode(response)
}

// Select chooses the first stage's codec from headers, stopping at a map until its body is read.
func (p ResponsePlan) Select(ctx context.Context, side model.Side, status int, header http.Header) ResponseDecoding {
	decoding := newResponseDecoding(ctx, p, side)
	return decoding.selectFirst(status, header)
}

func (p ResponsePlan) first(ctx context.Context, side model.Side, response script.Response) (Option[script.Rule], decoding) {
	first, err := p.decoder.firstResponse(ctx, p.plan, p.request, response)
	selected := p.unruled
	if rule, ok := first.Get(); ok && err == nil {
		selected, err = p.decoding(rule, side)
	}
	if err != nil {
		selected = failedDecoding(errors.Wrap(err, "select rule"))
	}
	return first, selected
}

func (p ResponsePlan) decoding(rule script.Rule, side model.Side) (decoding, error) {
	var name schema.TypeRef
	switch action := rule.Action.(type) {
	case rules.ActionIgnore:
		return ignoredDecoding("rule " + rule.Selector.String() + " ignores the response"), nil
	case rules.ActionMap:
		name = action.Types[0]
		if side == model.Candidate {
			name = action.Types[1]
		}
	case rules.ActionMatch:
		name = action.Types[0]
	case rules.ActionCompare:
		name = action.Types[0]
	case rules.ActionCombine, rules.ActionSplit:
		return failedDecoding(errors.Errorf("rule %s has an unexpected action", rule.Selector)), nil
	}
	declared, err := p.decoder.bodyType(name)
	if err != nil {
		return failedDecoding(err), err
	}
	return p.decoder.matched(declared, p.requested, p.request.Method), nil
}

// ResponseDecoding captures only what the first selected stage reads, then executes the plan.
type ResponseDecoding struct {
	plan     ResponsePlan
	decoding decoding
	first    Option[script.Rule]
	side     model.Side
	ctx      context.Context
}

func newResponseDecoding(ctx context.Context, plan ResponsePlan, side model.Side) ResponseDecoding {
	return ResponseDecoding{plan: plan, side: side, ctx: ctx}
}

func (d ResponseDecoding) selectFirst(status int, header http.Header) ResponseDecoding {
	d.first, d.decoding = d.plan.first(d.ctx, d.side, script.Response{Status: Some(status), Header: header})
	return d
}

// ReadsBody reports whether the first selected stage reads the body rather than its digest.
func (d ResponseDecoding) ReadsBody() bool {
	return d.decoding.readsBody()
}

// Decode returns comparable content, selecting later rules against each mapped response.
func (d ResponseDecoding) Decode(response Response) engine.Content {
	content := d.decoding.decode(response)
	first, selected := d.first.Get()
	if !selected || content.Failure.Ok() {
		return content
	}
	switch action := first.Action.(type) {
	case rules.ActionMap:
		return d.plan.execute(d.ctx, d.side, response.Header, content)
	case rules.ActionMatch:
		if action.Normalise.Ok() {
			return d.plan.execute(d.ctx, d.side, response.Header, content)
		}
	case rules.ActionCompare:
		return d.plan.compared(action, first.Selector.String(), content)
	case rules.ActionIgnore, rules.ActionCombine, rules.ActionSplit:
	}
	return content
}

// execute resolves the response once; ingress then reads its prepared identity during comparison.
func (p ResponsePlan) execute(ctx context.Context, side model.Side, header http.Header, content engine.Content) engine.Content {
	status, err := mappedStatus(content.Status)
	var resolved rules.Resolved[script.IngressSelector, script.Payload]
	if err == nil {
		resolved, err = p.resolve(ctx, side, header, script.Payload{Status: status, Body: content.Message})
	}
	if err == nil {
		if rule, decided := resolved.Rule.Get(); decided {
			switch action := rule.Action.(type) {
			case rules.ActionIgnore:
				return engine.Content{Status: content.Status, Ignored: Some("rule " + rule.Selector.String() + " ignores the response")}
			case rules.ActionCompare:
				content = p.compared(action, rule.Selector.String(), content)
			case rules.ActionMatch, rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
			}
		}
	}
	content.Normalise = Some[engine.Normaliser](func(context.Context) (Option[string], Option[schema.Value], error) {
		status := None[string]()
		if code, present := resolved.Identity.Status.Get(); present {
			status = Some(strconv.Itoa(code))
		}
		return status, resolved.Identity.Body, err
	})
	return content
}

func (p ResponsePlan) compared(action rules.ActionCompare, description string, content engine.Content) engine.Content {
	content.Compare = Some(p.decoder.comparer(action, "rule "+description))
	return content
}

func (p ResponsePlan) resolve(ctx context.Context, side model.Side, header http.Header, payload script.Payload) (rules.Resolved[script.IngressSelector, script.Payload], error) {
	var resolved rules.Resolved[script.IngressSelector, script.Payload]
	err := p.decoder.runIngress(ctx, func(callbacks rules.Callbacks) error {
		execution := newResponseExecution(p.decoder, callbacks, p.request, header)
		var err error
		resolved, err = p.plan.Execute(execution.operations(), side, payload)
		return errors.WithStack(err)
	})
	return resolved, err
}
