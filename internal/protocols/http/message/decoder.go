// Package message decodes HTTP requests and responses into engine messages.
package message

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/http/codec"
	"github.com/block/spectre/internal/protocols/http/route"
	"github.com/block/spectre/internal/protocols/http/rpc"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

// Decoder decodes HTTP payloads as the schema types that scripts declare, or that
// RPC paths name. It is immutable and safe for concurrent use.
type Decoder struct {
	schema       *schema.Schema
	operations   *rpc.Operations
	codec        *codec.Codec
	routes       *route.Matcher
	scripts      *comparison.Scripts
	handle       script.Handle
	maxBodyBytes int
}

// New checks the descriptors against the schema, and every declared request
// wildcard against its type, before decoding anything.
func New(scripts *comparison.Scripts, handle script.Handle, set *descriptorpb.FileDescriptorSet, routes *route.Matcher, maxBodyBytes int) (*Decoder, error) {
	loaded := scripts.Schema()
	operations := rpc.New(loaded.Methods())
	wire, err := codec.New(loaded, operations, set)
	if err != nil {
		return nil, errors.Wrap(err, "configure wire decoding")
	}
	for _, declared := range routes.Requests() {
		if exactRequest(declared.Type) {
			continue // Wildcards only select these endpoints, and bind nothing.
		}
		root, err := loaded.Type(declared.Type)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve endpoint %q", declared.Pattern)
		}
		for _, name := range route.Wildcards(declared.Pattern) {
			if _, err := resolveBinding(root, name, false); err != nil {
				return nil, errors.Wrapf(err, "bind endpoint %q wildcard %q", declared.Pattern, name)
			}
		}
	}
	return &Decoder{schema: loaded, operations: operations, codec: wire, routes: routes, scripts: scripts, handle: handle, maxBodyBytes: maxBodyBytes}, nil
}

// Request is one captured dependency request.
type Request struct {
	// Method is the HTTP request method.
	Method string
	// Host selects the destination's endpoints. Any port is ignored.
	Host string
	// Path is escaped, as endpoints match it the way ServeMux does.
	Path string
	// RawQuery is the encoded query string without the leading "?".
	RawQuery string
	// Header holds the request headers.
	Header http.Header
	// Body contains at most the configured capture limit.
	Body []byte
	// Overflow reports that Body is truncated and must not be decoded.
	Overflow bool
	// Digest is the whole body's, which requests that DigestsRequest reports pair by.
	Digest Option[Digest]
}

// Request decodes a dependency request as its declared type, or as its RPC
// method's input. An error means the request cannot be identified.
func (d *Decoder) Request(request Request) (schema.Value, error) {
	if request.Overflow {
		return nil, errors.New("request exceeds the comparison size limit")
	}
	endpoint, wildcards, declared := d.routes.Request(request.Method, request.Host, request.Path)
	if declared && exactRequest(endpoint.Type) {
		return d.decodeExactRequest(endpoint.Type, request)
	}
	selected, err := requestWire(request.Header.Get("Content-Type"))
	if declared && selected != wireGRPC && selected != wireProtobuf {
		selected, err = wireHTTPJSON, nil
	}
	if err != nil {
		return nil, err
	}
	name := endpoint.Type
	if !declared {
		operation, err := d.conventionalMethod(request.Path)
		if err != nil {
			return nil, err
		}
		name = operation.Request
	}
	root, err := d.schema.Type(name)
	if err != nil {
		return nil, errors.Wrap(err, "endpoint type is unusable")
	}
	instance, err := d.decodeRequest(root, selected, request, wildcards)
	if err != nil {
		return nil, errors.Wrapf(err, "decode request as %s", root.Name)
	}
	return instance, nil
}

// DigestsRequest reports whether a request pairs by its body's digest, so the body
// must be hashed whole rather than captured.
func (d *Decoder) DigestsRequest(method, host, path string) bool {
	endpoint, _, declared := d.routes.Request(method, host, path)
	return declared && endpoint.Type == script.BytesRequest
}

// exactRequest reports whether an endpoint pairs requests by their exact path, query,
// and body, as Text or Bytes.
func exactRequest(name schema.TypeRef) bool {
	return name == script.TextRequest || name == script.BytesRequest
}

// decodeExactRequest decodes a request to a Text or Bytes endpoint as its path, query, and body.
func (d *Decoder) decodeExactRequest(name schema.TypeRef, request Request) (schema.Value, error) {
	var body schema.Value
	if name == script.BytesRequest {
		digest, ok := request.Digest.Get()
		if !ok {
			return nil, errors.New("request body was not digested")
		}
		value, err := d.digestValue(digest)
		if err != nil {
			return nil, err
		}
		body = value
	} else {
		decompressed, err := decompressHTTPBody(request.Header, request.Body, d.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(decompressed) {
			return nil, errors.New("Text body is not UTF-8")
		}
		body = schema.NewString(string(decompressed))
	}
	declared, err := d.schema.Type(name)
	if err != nil {
		return nil, errors.Wrap(err, "endpoint type is unusable")
	}
	object, err := schema.NewObject(map[string]schema.Value{
		"path":  schema.NewString(request.Path),
		"query": schema.NewString(request.RawQuery),
		"body":  body,
	})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return errors.WithStack2(schema.As(declared, object))
}

// SourceResponse decodes a successful response to a dependency request with method and header as name,
// for replacements to read. Any other response is a failure.
func (d *Decoder) SourceResponse(method string, header http.Header, name schema.TypeRef, response Response) engine.Content {
	status := Some(strconv.Itoa(response.StatusCode))
	if response.StatusCode != http.StatusOK {
		return engine.Content{Status: status, Failure: Some(errors.Errorf("response has status %d", response.StatusCode))}
	}
	requested, err := requestWire(header.Get("Content-Type"))
	if err != nil {
		requested = wireHTTPJSON
	}
	declared, err := d.schema.Type(name)
	if err != nil {
		return engine.Content{Status: status, Failure: Some(errors.Wrap(err, "endpoint type is unusable"))}
	}
	content := d.matched(declared, requested, method).decode(response)
	if _, decoded := content.Message.Get(); decoded || content.Failure.Ok() {
		return content
	}
	code, _ := content.Status.Get()
	return engine.Content{Status: content.Status, Failure: Some(errors.Errorf("response has status %q and no message", code))}
}

// Answer is a successful response that the server encodes itself.
type Answer struct {
	Header http.Header
	Body   []byte
}

// Answer encodes message as the successful response to a dependency request with
// header, in its wire format: bare protobuf, or HTTP JSON otherwise.
func (d *Decoder) Answer(header http.Header, message schema.Value) (Answer, error) {
	requested, err := requestWire(header.Get("Content-Type"))
	switch {
	case err == nil && requested == wireGRPC:
		return Answer{}, errors.New("gRPC requests cannot be answered")
	case err == nil && requested == wireProtobuf:
		body, err := d.codec.Encode(message)
		if err != nil {
			return Answer{}, errors.Wrapf(err, "encode answer as %s", message.Type())
		}
		return Answer{Header: http.Header{"Content-Type": {header.Get("Content-Type")}}, Body: body}, nil
	}
	body, err := json.Marshal(message)
	if err != nil {
		return Answer{}, errors.Wrapf(err, "encode answer as %s", message.Type())
	}
	return Answer{Header: http.Header{"Content-Type": {jsonMediaType}}, Body: body}, nil
}

// Responses decides how ingress compares the responses to one request.
func (d *Decoder) Responses(method, path, rawQuery string, header http.Header) ResponsePlan {
	request := script.Request{Method: method, Path: path, Header: header.Clone()}
	if excludedRequestPath(path) {
		return ignoredResponsePlan(d, request, "gRPC namespace is excluded from response comparison")
	}
	selectable, ignored := d.routes.Responses(method, path, header)
	if reason, ok := ignored.Get(); ok {
		return ignoredResponsePlan(d, request, reason)
	}
	// Rules would compare a stream as one message, so they cannot make it comparable.
	if operation, streaming := d.streamingMethod(path); streaming {
		return unsupportedResponsePlan(d, request, "streaming RPC comparison is not supported: "+operation)
	}
	requested, err := requestWire(header.Get("Content-Type"))
	if err != nil {
		requested = wireHTTPJSON
	}
	return newResponsePlan(d, request, selectable, requested, d.unruled(method, path, rawQuery, header))
}

// selectRules returns what the rules select for a response.
func (d *Decoder) selectRules(ctx context.Context, selectable []script.Rule, request script.Request, response script.Response) (script.Selected, error) {
	return errors.WithStack2(script.SelectRules(ctx, d.scripts, d.handle, selectable, request, response))
}

// bodyType returns the type that bodies decode as for a type name that a rule was called with.
func (d *Decoder) bodyType(name schema.TypeRef) (schema.Type, error) {
	switch name {
	case javascript.TextTypeName:
		return schema.StringType{}, nil
	case javascript.BytesTypeName:
		name = script.Digest
	case javascript.UnknownTypeName:
		return schema.UnknownType{}, nil
	}
	declared, err := d.schema.Named(name)
	return declared, errors.WithStack(err)
}

// normaliser applies the rules' maps, then the deciding rule's normaliser, to a response with
// status and message. Only HTTP statuses are numbers, so any other status cannot be mapped.
func (d *Decoder) normaliser(selected script.Selected, side model.Side, status Option[string], message Option[schema.Value]) engine.Normaliser {
	return func(ctx context.Context) (Option[string], Option[schema.Value], error) {
		code, err := strconv.Atoi(status.Default(""))
		if err != nil {
			return None[string](), None[schema.Value](), errors.Errorf("%s needs an HTTP status", describe(selected))
		}
		payload := script.Payload{Status: Some(code), Body: message}
		err = d.scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
			callbacks := d.handle.Instance(evaluator).Ingress
			var err error
			payload, err = d.applyRules(callbacks, selected, side, payload)
			return err
		})
		if err != nil {
			return None[string](), None[schema.Value](), errors.Wrapf(err, "apply %s", describe(selected))
		}
		normalisedStatus := None[string]()
		if normalisedCode, present := payload.Status.Get(); present {
			normalisedStatus = Some(strconv.Itoa(normalisedCode))
		}
		return normalisedStatus, payload.Body, nil
	}
}

// applyRules runs the selected map rules, then the deciding rule's normaliser if it has one.
func (d *Decoder) applyRules(callbacks rules.Callbacks, selected script.Selected, side model.Side, payload script.Payload) (script.Payload, error) {
	for _, action := range selected.Maps {
		declared, err := d.bodyType(action.Types[1])
		if err != nil {
			return script.Payload{}, err
		}
		payload, err = callbacks.Map(action.Callback, script.PayloadCodec(declared), side, payload)
		if err != nil {
			return script.Payload{}, errors.WithStack(err)
		}
	}
	if match, ok := selected.Action().(rules.ActionMatch); ok {
		if index, normalises := match.Normalise.Get(); normalises {
			declared, err := d.bodyType(match.Types[0])
			if err != nil {
				return script.Payload{}, err
			}
			payload, err = callbacks.Normalise(index, script.PayloadCodec(declared), payload)
			if err != nil {
				return script.Payload{}, errors.WithStack(err)
			}
		}
	}
	return payload, nil
}

// comparer checks the responses a compare rule pairs with the rule's function.
func (d *Decoder) comparer(action rules.ActionCompare, selected script.Selected) engine.Comparer {
	return func(ctx context.Context, reference, candidate engine.Content) (bool, error) {
		payloads := []script.Payload{}
		for _, content := range []engine.Content{reference, candidate} {
			code, err := strconv.Atoi(content.Status.Default(""))
			if err != nil {
				return false, errors.Errorf("%s needs an HTTP status", describe(selected))
			}
			payloads = append(payloads, script.Payload{Status: Some(code), Body: content.Message})
		}
		index, ok := action.Callback.Get()
		if !ok {
			return false, errors.Errorf("%s has no compare function", describe(selected))
		}
		declared, err := d.bodyType(action.Types[0])
		if err != nil {
			return false, err
		}
		equivalent := false
		err = d.scripts.Evaluate(ctx, func(evaluator *javascript.Evaluator) error {
			var compareErr error
			equivalent, compareErr = d.handle.Instance(evaluator).Ingress.Compare(index, script.PayloadCodec(declared), payloads[0], payloads[1])
			return errors.WithStack(compareErr)
		})
		return equivalent, errors.Wrapf(err, "compare with %s", describe(selected))
	}
}

// describe names the rule that decides a response.
func describe(selected script.Selected) string {
	if rule, ok := selected.Deciding.Get(); ok {
		return "rule " + rule.Selector.String()
	}
	return "the mapping rules"
}

func (d *Decoder) decompress(header http.Header, body []byte) ([]byte, error) {
	return decompressHTTPBody(header, body, d.maxBodyBytes)
}

// unruled decodes responses no rule selects as their RPC method's output. An
// unrecognised content type is a gap in the scripts, so it fails rather than skips.
func (d *Decoder) unruled(method, path, rawQuery string, header http.Header) decoding {
	selected, err := requestWire(header.Get("Content-Type"))
	switch {
	case err != nil && header.Get("Content-Type") == "" && connectGet(method, rawQuery):
		selected = wireConnectJSON
	case err != nil:
		return failedDecoding(errors.Wrap(err, "undeclared request"))
	}
	operation, err := d.conventionalMethod(path)
	if err != nil {
		return failedDecoding(err)
	}
	output, err := d.schema.Type(operation.Response)
	if err != nil {
		return failedDecoding(errors.Wrap(err, "endpoint type is unusable"))
	}
	return newDecoding(d, output, selected, method)
}

// matched decodes the responses a rule selects as declared. Their bodies are HTTP
// JSON unless the request is gRPC or protobuf, whose messages need an object type.
func (d *Decoder) matched(declared schema.Type, requested wire, method string) decoding {
	selected := requested
	if selected != wireGRPC && selected != wireProtobuf {
		selected = wireHTTPJSON
	}
	switch declared.(type) {
	case schema.StringType, *schema.ObjectType:
	case schema.UnknownType, *schema.UnionType:
		if selected != wireHTTPJSON {
			return failedDecoding(errors.Errorf("protobuf responses cannot be decoded as %s", declared))
		}
	case schema.NumberType, schema.BigIntType, schema.BooleanType, schema.EnumType, schema.NullableType, schema.ListType, schema.MapType,
		schema.UnionMemberType:
		return failedDecoding(errors.Errorf("responses cannot be decoded as %s", declared))
	}
	return newDecoding(d, declared, selected, method)
}

// connectError returns the type of a Connect error body, which may be empty.
func (d *Decoder) connectError() (schema.Type, error) {
	declared, err := d.schema.Type(script.ConnectError)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return schema.NullableType{Type: declared}, nil
}

func connectGet(method, rawQuery string) bool {
	query, err := url.ParseQuery(rawQuery)
	return err == nil && method == http.MethodGet && query.Get("encoding") == "json"
}

func excludedRequestPath(path string) bool {
	// Reflection and other gRPC control services are not application schema targets.
	return strings.HasPrefix(strings.Trim(path, "/"), "grpc.")
}

// rpcMethod follows the gRPC and Connect convention of naming the method in
// the last two path segments.
func rpcMethod(path string) (name string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 2 {
		return "", false
	}
	return parts[len(parts)-2] + "." + parts[len(parts)-1], true
}

func (d *Decoder) streamingMethod(path string) (name string, streaming bool) {
	name, ok := rpcMethod(path)
	return name, ok && d.codec.Streaming(name)
}

func (d *Decoder) conventionalMethod(path string) (rpc.Operation, error) {
	name, ok := rpcMethod(path)
	if !ok {
		return rpc.Operation{}, errors.Errorf("RPC path does not identify a method: %q", path)
	}
	if d.codec.Streaming(name) {
		return rpc.Operation{}, errors.Errorf("streaming RPC comparison is not supported: %s", name)
	}
	operation, err := d.operations.Operation(name)
	if err != nil {
		return rpc.Operation{}, errors.Wrap(err, "RPC method is absent from the comparison schema")
	}
	return operation, nil
}

// digestValue returns digest as an instance of the built-in Digest type.
func (d *Decoder) digestValue(digest Digest) (schema.Value, error) {
	declared, err := d.schema.Type(script.Digest)
	if err != nil {
		return nil, errors.Wrap(err, "resolve digest type")
	}
	size, err := schema.NewNumber(float64(digest.Size))
	if err != nil {
		return nil, errors.WithStack(err)
	}
	object, err := schema.NewObject(map[string]schema.Value{"size": size, "sha256": schema.NewString(digest.SHA256)})
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return errors.WithStack2(schema.As(declared, object))
}

// decodeResponse decodes a response body as declared.
func (d *Decoder) decodeResponse(declared schema.Type, selected wire, header http.Header, body []byte) (schema.Value, error) {
	payload, err := d.decodePayload(declared, selected, header, body)
	if err != nil {
		return nil, err
	}
	instance, err := schema.As(declared, payload)
	if err != nil {
		return nil, errors.Wrap(err, "validate response")
	}
	return instance, nil
}

// decodeRequest binds raw HTTP path and query values before validating required fields.
func (d *Decoder) decodeRequest(input *schema.ObjectType, selected wire, request Request, wildcards map[string]string) (schema.Value, error) {
	payload, err := d.decodePayload(input, selected, request.Header, request.Body)
	if err != nil {
		return nil, err
	}
	if selected == wireHTTPJSON {
		object, ok := payload.(schema.ObjectValue)
		if !ok {
			return nil, errors.New("HTTP request body must be an object")
		}
		payload, err = bindHTTPParameters(input, object.Members(), request, wildcards)
		if err != nil {
			return nil, err
		}
	}
	instance, err := schema.As(input, payload)
	if err != nil {
		return nil, errors.Wrap(err, "validate request")
	}
	encoded, err := json.Marshal(instance)
	if err != nil {
		return nil, errors.Wrap(err, "encode bound request")
	}
	if len(encoded) > d.maxBodyBytes {
		return nil, errors.New("decoded payload exceeds the comparison size limit")
	}
	return instance, nil
}

// decodePayload decodes a body as JSON of type unknown, for validation as declared. Only
// object types decode from protobuf wires, since their descriptors share the type's name.
func (d *Decoder) decodePayload(declared schema.Type, selected wire, header http.Header, body []byte) (schema.Value, error) {
	if selected == wireHTTPJSON {
		if len(body) == 0 {
			return errors.WithStack2(schema.NewObject(nil))
		}
		if !hasJSONMediaType(header) {
			return nil, errors.Errorf("body is not JSON: %q", header.Get("Content-Type"))
		}
		decompressed, err := decompressHTTPBody(header, body, d.maxBodyBytes)
		if err != nil {
			return nil, err
		}
		return decodeJSON(decompressed)
	}
	message, ok := schema.NonNull(declared).(*schema.ObjectType)
	if !ok {
		return nil, errors.Errorf("protobuf payloads cannot be decoded as %s", declared)
	}
	var format codec.Format
	switch selected {
	case wireConnectJSON:
		format = codec.ConnectJSON
	case wireGRPC:
		format = codec.GRPC
	case wireProtobuf:
		format = codec.Protobuf
	case wireHTTPJSON:
		return nil, errors.New("HTTP JSON must be decoded without a wire codec")
	default:
		return nil, errors.Errorf("unknown wire protocol: %d", selected)
	}
	data, err := d.codec.Decode(message.Name, format, header, body, d.maxBodyBytes)
	if err != nil {
		return nil, errors.Wrap(err, "decode wire payload")
	}
	return decodeJSON(data)
}

func decodeJSON(data []byte) (schema.Value, error) {
	payload, err := schema.Decode(schema.UnknownType{}, data)
	return payload, errors.Wrap(err, "decode JSON")
}
