package script

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
)

// IngressSelector selects the responses of inbound requests that an ingress rule applies to.
type IngressSelector struct {
	Request RequestSelector
	Status  StatusSelector
	// RequestHeaders and ResponseHeaders are sorted by name, and a rule selects
	// only responses that satisfy every one.
	RequestHeaders  []HeaderSelector
	ResponseHeaders []HeaderSelector
}

// Rule is an ingress rule. Rules apply in declaration order: a map rule passes
// its result on, and the first other rule that selects a response decides.
type Rule = rules.Rule[IngressSelector]

// SelectsRequestHeaders reports whether a request has the header values the
// selector requires. Header functions are left to the caller.
func (s IngressSelector) SelectsRequestHeaders(header http.Header) bool {
	return !slices.ContainsFunc(s.RequestHeaders, func(selector HeaderSelector) bool {
		value, fixed := selector.(HeaderValue)
		return fixed && !value.Selects(joinedHeader(header, value.Name))
	})
}

// SelectsEveryResponse reports whether the selector selects every response to a
// request its pattern and request header values select.
func (s IngressSelector) SelectsEveryResponse() bool {
	_, every := s.Status.(StatusAny)
	scripted := slices.ContainsFunc(s.RequestHeaders, func(selector HeaderSelector) bool {
		_, isScript := selector.(HeaderScript)
		return isScript
	})
	return every && !scripted && len(s.ResponseHeaders) == 0
}

// String names the selector the way a script declares it.
func (s IngressSelector) String() string {
	var text strings.Builder
	switch request := s.Request.(type) {
	case RequestPattern:
		fmt.Fprintf(&text, "%s(%q)", Protocol, request.Pattern)
	case RequestScript:
		fmt.Fprintf(&text, "%s(<function>)", Protocol)
	}
	writeHeaders(&text, requestHeaderMethod, s.RequestHeaders)
	switch status := s.Status.(type) {
	case StatusAny:
	case StatusCodes:
		codes := make([]string, 0, len(status.Codes))
		for _, code := range status.Codes {
			codes = append(codes, strconv.Itoa(code))
		}
		fmt.Fprintf(&text, ".status(%s)", strings.Join(codes, ", "))
	case StatusScript:
		text.WriteString(".status(<function>)")
	}
	writeHeaders(&text, responseHeaderMethod, s.ResponseHeaders)
	return text.String()
}

func writeHeaders(text *strings.Builder, method string, headers []HeaderSelector) {
	for _, header := range headers {
		switch header := header.(type) {
		case HeaderValue:
			fmt.Fprintf(text, ".%s(%q, %q)", method, header.Name, header.Value)
		case HeaderScript:
			fmt.Fprintf(text, ".%s(%q, <function>)", method, header.Name)
		}
	}
}

// RequestSelector selects the requests a rule applies to.
//
//sumtype:decl
type RequestSelector interface{ requestSelector() }

// RequestPattern selects requests matching a ServeMux pattern.
type RequestPattern struct{ Pattern string }

// RequestScript selects the requests the script function at Callback accepts.
type RequestScript struct{ Callback int }

func (RequestPattern) requestSelector() {}
func (RequestScript) requestSelector()  {}

// StatusSelector selects the responses a rule applies to by their status.
//
//sumtype:decl
type StatusSelector interface{ statusSelector() }

// StatusAny selects every response.
type StatusAny struct{}

// StatusCodes selects responses with one of the codes.
type StatusCodes struct{ Codes []int }

// StatusScript selects the responses whose status the script function at Callback accepts.
type StatusScript struct{ Callback int }

func (StatusAny) statusSelector()    {}
func (StatusCodes) statusSelector()  {}
func (StatusScript) statusSelector() {}

// HeaderSelector selects the requests or responses a rule applies to by one header.
//
//sumtype:decl
type HeaderSelector interface{ headerName() string }

// HeaderValue selects messages whose header, with its values joined by ", ",
// equals Value. It never selects a message without the header.
type HeaderValue struct{ Name, Value string }

// Selects reports whether a header's joined value equals Value.
func (h HeaderValue) Selects(value Option[string]) bool {
	present, ok := value.Get()
	return ok && present == h.Value
}

// HeaderScript selects the messages whose header the script function at Callback accepts.
type HeaderScript struct {
	Name     string
	Callback int
}

func (h HeaderValue) headerName() string  { return h.Name }
func (h HeaderScript) headerName() string { return h.Name }

// Response is an HTTP response as a rule's selectors see it.
type Response struct {
	Status Option[int]
	Header http.Header
}

// HeaderValue returns a header's values joined by ", ", or None without any.
func (r Response) HeaderValue(name string) Option[string] {
	return joinedHeader(r.Header, name)
}

// Request is an inbound HTTP request as a rule's selectors see it.
type Request struct {
	Method string
	// Path is escaped and excludes the query.
	Path   string
	Header http.Header
}

// HeaderValue returns a header's values joined by ", ", or None without any.
func (r Request) HeaderValue(name string) Option[string] {
	return joinedHeader(r.Header, name)
}

func joinedHeader(header http.Header, name string) Option[string] {
	values := header.Values(name)
	if len(values) == 0 {
		return None[string]()
	}
	return Some(strings.Join(values, ", "))
}
