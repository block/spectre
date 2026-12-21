package message

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

// wire identifies the decoder that produces one canonical JSON model.
type wire int

const (
	wireConnectJSON wire = iota + 1
	wireGRPC
	// wireHTTPJSON is a raw HTTP body whose JSON is the endpoint's declared type.
	wireHTTPJSON
	// wireProtobuf is a bare serialized protobuf message carried as the HTTP body.
	wireProtobuf
)

const jsonMediaType = "application/json"

// requestWire selects the RPC wire protocol from the request content type.
func requestWire(contentType string) (wire, error) {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		return 0, errors.Errorf("request content type is not supported: %v", err)
	}
	switch mediaType {
	case jsonMediaType:
		return wireConnectJSON, nil
	case "application/grpc", "application/grpc+proto":
		return wireGRPC, nil
	case "application/x-protobuf", "application/protobuf":
		return wireProtobuf, nil
	default:
		return 0, errors.Errorf("request protocol is not supported: %q", mediaType)
	}
}

// Response is one captured response.
type Response struct {
	// StatusCode is the backend's HTTP status before RPC-level status handling.
	StatusCode int
	Header     http.Header
	Trailer    http.Header
	// Body contains at most the configured capture limit.
	Body []byte
	// Digest is the whole body's, for responses that may be compared as Bytes.
	Digest Option[DigestResult]
}

// ResponsePlan decodes the responses to one ingress request. Its rules select
// each response's decoding when it arrives; a response none selects uses unruled.
type ResponsePlan struct {
	decoder *Decoder
	request script.Request
	rules   []script.Rule
	// requested is the request's wire, if its content type names one.
	requested wire
	unruled   decoding
	// unsupported is why SPECTRE cannot compare any response to the request.
	unsupported Option[string]
}

func newResponsePlan(decoder *Decoder, request script.Request, rules []script.Rule, requested wire, unruled decoding) ResponsePlan {
	return ResponsePlan{decoder: decoder, request: request, rules: rules, requested: requested, unruled: unruled}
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

// Select chooses how side's response with status and header is decoded. Rules select by
// status and headers alone, so this needs no body.
func (p ResponsePlan) Select(ctx context.Context, side model.Side, status int, header http.Header) ResponseDecoding {
	if len(p.rules) == 0 {
		return newResponseDecoding(p.decoder, p.unruled, script.Selected{}, side)
	}
	selected, err := p.decoder.selectRules(ctx, p.rules, p.request, script.Response{Status: status, Header: header})
	if err != nil {
		return newResponseDecoding(p.decoder, failedDecoding(errors.Wrap(err, "select rule")), script.Selected{}, side)
	}
	decoding, err := p.decoding(selected, side)
	if err != nil {
		return newResponseDecoding(p.decoder, failedDecoding(err), script.Selected{}, side)
	}
	if _, ignored := selected.Action().(rules.ActionIgnore); ignored {
		return newResponseDecoding(p.decoder, decoding, script.Selected{}, side)
	}
	return newResponseDecoding(p.decoder, decoding, selected, side)
}

// decoding returns how side's response is decoded: as what the first selected rule says,
// which for a map rule is its type for the side. An ignoring rule ignores whatever maps precede it.
func (p ResponsePlan) decoding(selected script.Selected, side model.Side) (decoding, error) {
	deciding, decided := selected.Deciding.Get()
	if !decided && len(selected.Maps) == 0 {
		return p.unruled, nil
	}
	var name schema.TypeRef
	switch action := selected.Action().(type) {
	case rules.ActionIgnore:
		return ignoredDecoding("rule " + deciding.Selector.String() + " ignores the response"), nil
	case rules.ActionMatch:
		name = firstType(action.Types, selected, side)
	case rules.ActionCompare:
		name = firstType(action.Types, selected, side)
	case rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
		err := errors.Errorf("rule %s has an unknown action", deciding.Selector)
		return failedDecoding(err), err
	}
	declared, err := p.decoder.bodyType(name)
	if err != nil {
		return failedDecoding(err), err
	}
	return p.decoder.matched(declared, p.requested, p.request.Method), nil
}

// firstType is the type that side's response decodes as: its type for the first map rule, if any,
// and otherwise the deciding rule's type.
func firstType(deciding []schema.TypeRef, selected script.Selected, side model.Side) schema.TypeRef {
	if len(selected.Maps) > 0 {
		types := selected.Maps[0].Types
		if side == model.Candidate {
			return types[1]
		}
		return types[0]
	}
	return deciding[0]
}

// ResponseDecoding is how one response is decoded, chosen from its status and headers
// before its body is read.
type ResponseDecoding struct {
	decoder  *Decoder
	decoding decoding
	// selected are the rules whose maps and normaliser apply to the decoded content.
	selected script.Selected
	side     model.Side
}

func newResponseDecoding(decoder *Decoder, decoding decoding, selected script.Selected, side model.Side) ResponseDecoding {
	return ResponseDecoding{decoder: decoder, decoding: decoding, selected: selected, side: side}
}

// ReadsBody reports whether decoding reads the response body, rather than only its
// status, headers, or digest, so the body need not be copied otherwise.
func (d ResponseDecoding) ReadsBody() bool {
	return d.decoding.readsBody()
}

// Decode returns the response's comparable content.
func (d ResponseDecoding) Decode(response Response) engine.Content {
	content := d.decoding.decode(response)
	maps := len(d.selected.Maps) > 0
	switch action := d.selected.Action().(type) {
	case rules.ActionMatch:
		if maps || action.Normalise.Ok() {
			content.Normalise = Some(d.normaliser(content.Status, content.Message))
		}
	case rules.ActionCompare:
		if maps {
			content.Normalise = Some(d.normaliser(content.Status, content.Message))
		}
		content.Compare = Some(d.decoder.comparer(action, d.selected))
	case rules.ActionIgnore, rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
	}
	return content
}

// normaliser applies the rules to the decoded content.
func (d ResponseDecoding) normaliser(status Option[string], message Option[schema.Value]) engine.Normaliser {
	return d.decoder.normaliser(d.selected, d.side, status, message)
}

// decoding decodes responses one way. One that failed to resolve reports the
// same error for every response, but still compares HTTP status.
type decoding struct {
	decoder *Decoder
	// declared is an object type, unknown, or string, which decodes bodies as text.
	declared      schema.Type
	selected      wire
	requestMethod string
	failure       Option[error]
	ignored       Option[string]
}

func newDecoding(decoder *Decoder, declared schema.Type, selected wire, requestMethod string) decoding {
	return decoding{decoder: decoder, declared: declared, selected: selected, requestMethod: requestMethod}
}

func failedDecoding(err error) decoding {
	return decoding{failure: Some(err)}
}

func ignoredDecoding(reason string) decoding {
	return decoding{ignored: Some(reason)}
}

// readsBody reports whether decode reads the body, which ignored, failed, and digest
// decodings never do.
func (p decoding) readsBody() bool {
	return !p.ignored.Ok() && !p.failure.Ok() && !isDigest(p.declared)
}

// skipped returns why the decoding never compares responses, if it does not.
func (p decoding) skipped() Option[string] {
	return p.ignored
}

// decode returns a response's comparable content.
func (p decoding) decode(response Response) engine.Content {
	status := Some(strconv.Itoa(response.StatusCode))
	if reason, ignored := p.ignored.Get(); ignored {
		return engine.Content{Status: status, Ignored: Some(reason)}
	}
	if failure, failed := p.failure.Get(); failed {
		return engine.Content{Status: status, Failure: Some(failure)}
	}
	if isDigest(p.declared) {
		message, err := p.decodeDigest(response.StatusCode, response.Digest)
		return newContent(status, message, err)
	}
	if _, text := p.declared.(schema.StringType); text {
		message, err := p.decodeText(response)
		return newContent(status, message, err)
	}
	if p.selected == wireGRPC {
		return p.decodeGRPC(response)
	}
	var message Option[schema.Value]
	var err error
	switch p.selected {
	case wireConnectJSON:
		message, err = p.decodeConnect(response)
	case wireHTTPJSON:
		message, err = p.decodeHTTPJSON(response)
	case wireProtobuf:
		message, err = p.decodeProtobuf(response)
	case wireGRPC:
		err = errors.New("gRPC responses must be decoded with their RPC status")
	default:
		err = errors.Errorf("unknown wire protocol: %d", p.selected)
	}
	return newContent(status, message, err)
}

// bodyless reports whether a response with statusCode may have no body, as HEAD, 204,
// and 304 responses may.
func (p decoding) bodyless(statusCode int) bool {
	return p.requestMethod == http.MethodHead || statusCode == http.StatusNoContent || statusCode == http.StatusNotModified
}

// decodeText compares the body as exact text, except for empty HEAD, 204, and
// 304 responses, which have no message.
func (p decoding) decodeText(response Response) (Option[schema.Value], error) {
	if p.bodyless(response.StatusCode) && len(response.Body) == 0 {
		return None[schema.Value](), nil
	}
	body, err := p.decoder.decompress(response.Header, response.Body)
	if err != nil {
		return None[schema.Value](), err
	}
	if !utf8.Valid(body) {
		return None[schema.Value](), errors.New("Text body is not UTF-8")
	}
	instance, err := schema.As(p.declared, schema.NewString(string(body)))
	if err != nil {
		return None[schema.Value](), errors.WithStack(err)
	}
	return Some(instance), nil
}

// decodeDigest compares the body by its digest, except for empty HEAD, 204, and 304
// responses, which have no message.
func (p decoding) decodeDigest(statusCode int, digested Option[DigestResult]) (Option[schema.Value], error) {
	result, ok := digested.Get()
	if !ok {
		return None[schema.Value](), errors.New("response body was not digested")
	}
	if result.Err != nil {
		return None[schema.Value](), errors.Wrap(result.Err, "digest response body")
	}
	digest := result.Digest
	if p.bodyless(statusCode) && digest.Size == 0 {
		return None[schema.Value](), nil
	}
	value, err := p.decoder.digestValue(digest)
	if err != nil {
		return None[schema.Value](), err
	}
	return Some(value), nil
}

func newContent(status Option[string], message Option[schema.Value], err error) engine.Content {
	if err != nil {
		return engine.Content{Status: status, Failure: Some(err)}
	}
	return engine.Content{Status: status, Message: message}
}

// decodeConnect decodes error envelopes as the built-in Connect error type, because
// they are not instances of the RPC output message.
func (p decoding) decodeConnect(response Response) (Option[schema.Value], error) {
	if !hasJSONMediaType(response.Header) {
		return None[schema.Value](), errors.Errorf("Connect response is not JSON: %q", response.Header.Get("Content-Type"))
	}
	if response.StatusCode != http.StatusOK {
		payload, err := connectErrorPayload(response.Body)
		if err != nil {
			return None[schema.Value](), errors.Wrap(err, "Connect error response contains malformed JSON")
		}
		connectError, err := p.decoder.connectError()
		if err != nil {
			return None[schema.Value](), err
		}
		instance, err := schema.As(connectError, payload)
		if err != nil {
			return None[schema.Value](), errors.Wrap(err, "validate Connect error response")
		}
		return Some(instance), nil
	}
	return p.decodeTyped(response.Header, response.Body)
}

// decodeHTTPJSON validates bodies as the declared type, except for empty HEAD,
// 204, and 304 responses. Error bodies use the same type as successful ones.
func (p decoding) decodeHTTPJSON(response Response) (Option[schema.Value], error) {
	if p.bodyless(response.StatusCode) && len(response.Body) == 0 {
		return None[schema.Value](), nil
	}
	return p.decodeTyped(response.Header, response.Body)
}

// decodeGRPC compares the gRPC status, and the message only when it is OK. A
// non-200 HTTP status is the comparable status, because no gRPC status applies.
func (p decoding) decodeGRPC(response Response) engine.Content {
	if response.StatusCode != http.StatusOK {
		status := Some(strconv.Itoa(response.StatusCode))
		return newContent(status, None[schema.Value](), errors.Errorf("gRPC response has HTTP status %d", response.StatusCode))
	}
	unknown := None[string]()
	if !hasGRPCMediaType(response.Header) {
		return newContent(unknown, None[schema.Value](), errors.Errorf("gRPC response has an invalid content type: %q", response.Header.Get("Content-Type")))
	}
	code, err := grpcStatus(response.Header, response.Trailer)
	if err != nil {
		return newContent(unknown, None[schema.Value](), errors.Wrap(err, "response has no valid gRPC status"))
	}
	status := Some("grpc-status " + strconv.Itoa(code))
	if code != 0 {
		return newContent(status, None[schema.Value](), nil)
	}
	message, err := p.decodeTyped(response.Header, response.Body)
	return newContent(status, message, err)
}

// decodeProtobuf decodes bare protobuf bodies. A non-OK status carries an error
// body that is not the method output, so only the status is compared.
func (p decoding) decodeProtobuf(response Response) (Option[schema.Value], error) {
	if response.StatusCode != http.StatusOK {
		return None[schema.Value](), nil
	}
	if !hasProtobufMediaType(response.Header) {
		return None[schema.Value](), errors.Errorf("protobuf response has an invalid content type: %q", response.Header.Get("Content-Type"))
	}
	return p.decodeTyped(response.Header, response.Body)
}

func (p decoding) decodeTyped(header http.Header, body []byte) (Option[schema.Value], error) {
	instance, err := p.decoder.decodeResponse(p.declared, p.selected, header, body)
	if err != nil {
		return None[schema.Value](), errors.Wrapf(err, "decode response as %s", p.declared)
	}
	return Some(instance), nil
}

func connectErrorPayload(body []byte) (schema.Value, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}
	payload, err := schema.Decode(schema.UnknownType{}, body)
	return payload, errors.Wrap(err, "decode Connect error JSON")
}

// decompressHTTPBody returns the body decoded per its Content-Encoding: identity
// passes through, gzip is inflated under the size limit, others are rejected.
func decompressHTTPBody(header http.Header, body []byte, maxBodyBytes int) ([]byte, error) {
	switch encoding := strings.ToLower(strings.TrimSpace(header.Get("Content-Encoding"))); encoding {
	case "", "identity":
		return body, nil
	case "gzip", "x-gzip":
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, errors.Wrap(err, "open gzip body")
		}
		decompressed, err := io.ReadAll(io.LimitReader(reader, int64(maxBodyBytes)+1))
		closeErr := reader.Close()
		if err != nil {
			return nil, errors.Wrap(err, "decompress gzip body")
		}
		if closeErr != nil {
			return nil, errors.Wrap(closeErr, "close gzip body")
		}
		if len(decompressed) > maxBodyBytes {
			return nil, errors.New("decompressed body exceeds the size limit")
		}
		return decompressed, nil
	default:
		return nil, errors.Errorf("unsupported Content-Encoding: %q", encoding)
	}
}

func hasJSONMediaType(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && mediaType == jsonMediaType
}

func hasGRPCMediaType(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && (mediaType == "application/grpc" || mediaType == "application/grpc+proto")
}

func hasProtobufMediaType(header http.Header) bool {
	mediaType, _, err := mime.ParseMediaType(header.Get("Content-Type"))
	return err == nil && (mediaType == "application/x-protobuf" || mediaType == "application/protobuf")
}

// grpcStatus reads the status from the headers of a trailers-only response, or
// from the trailers.
func grpcStatus(header, trailer http.Header) (int, error) {
	value := header.Get("Grpc-Status")
	if value == "" {
		value = trailer.Get("Grpc-Status")
	}
	status, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.Wrap(numberError(err), "parse gRPC status")
	}
	if status < 0 {
		return 0, errors.Errorf("gRPC status is negative: %d", status)
	}
	return status, nil
}
