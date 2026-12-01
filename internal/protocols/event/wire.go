package event

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/schema"
)

// maxBodyBytes bounds a request body, which holds one event or one run result.
const maxBodyBytes = 1 << 20

// kind says which side of a job a report is: enqueuing it or running it.
type kind string

const (
	// kindTrigger reports a job that the service enqueued, which pairs like a dependency call.
	kindTrigger kind = "trigger"
	// kindHandle reports a job that the reference is starting to run, which starts a run.
	kindHandle kind = "handle"
)

// eventReport is the body of POST /events. Attributes are logged but never compared.
type eventReport struct {
	Kind       kind              `json:"kind"`
	Type       string            `json:"type"`
	Payload    Option[jsonValue] `json:"payload,omitzero"`
	Attributes map[string]string `json:"attributes,omitzero"`
}

// jsonValue is JSON of any shape, which a request carries before the scripts say its type.
type jsonValue struct {
	value schema.Value
}

func (v *jsonValue) UnmarshalJSON(data []byte) error {
	value, err := schema.Decode(schema.UnknownType{}, data)
	if err != nil {
		return errors.WithStack(err)
	}
	v.value = value
	return nil
}

func (v jsonValue) decoded() schema.Value {
	return v.value
}

// runID is the body that answers a shadowed handle.
type runID struct {
	RunID string `json:"run_id"`
}

// delivery is one run that the candidate receives, in its terms.
type delivery struct {
	RunID      string            `json:"run_id"`
	Type       string            `json:"type"`
	Payload    schema.Value      `json:"payload"`
	Attributes map[string]string `json:"attributes,omitzero"`
}

// failure is the body of every error response.
type failure struct {
	Error string `json:"error"`
}

// readReport decodes an event report, rejecting unknown fields and a missing kind, type or payload.
func readReport(writer http.ResponseWriter, request *http.Request) (report eventReport, payload schema.Value, err error) {
	decoder := json.NewDecoder(http.MaxBytesReader(writer, request.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		return eventReport{}, nil, errors.Wrap(err, "decode event")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return eventReport{}, nil, errors.New("decode event: body holds more than one JSON value")
	}
	if report.Kind != kindTrigger && report.Kind != kindHandle {
		return eventReport{}, nil, errors.New(`event kind must be "trigger" or "handle"`)
	}
	if report.Type == "" {
		return eventReport{}, nil, errors.New("event needs a type")
	}
	value, ok := report.Payload.Get()
	if !ok {
		return eventReport{}, nil, errors.New("event needs a payload")
	}
	return report, value.decoded(), nil
}

// readResult decodes a run result, which is JSON of any shape until the scripts type it.
func readResult(writer http.ResponseWriter, request *http.Request) (schema.Value, error) {
	data, err := io.ReadAll(http.MaxBytesReader(writer, request.Body, maxBodyBytes))
	if err != nil {
		return nil, errors.Wrap(err, "read result")
	}
	value, err := schema.Decode(schema.UnknownType{}, bytes.TrimSpace(data))
	return value, errors.Wrap(err, "decode result")
}

// responseBody is a JSON response body.
type responseBody interface {
	runID | failure
}

// writeJSON writes a JSON response with status.
func writeJSON[T responseBody](writer http.ResponseWriter, status int, body T) {
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	_ = json.NewEncoder(writer).Encode(body) //nolint:errcheck,errchkjson // Headers are sent, so a failed write cannot be reported.
}

// writeFailure writes an error response with status.
func writeFailure(writer http.ResponseWriter, status int, message string) {
	writeJSON(writer, status, failure{Error: message})
}
