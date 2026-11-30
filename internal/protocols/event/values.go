package event

import (
	"github.com/alecthomas/errors"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/types/known/structpb"
)

// valueJSON encodes a JSON value from the API as JSON, which the scripts and egress read. An
// absent value, or one without a kind, is null.
func valueJSON(value *structpb.Value) ([]byte, error) {
	if value.GetKind() == nil {
		return []byte("null"), nil
	}
	data, err := protojson.Marshal(value)
	if err != nil {
		return nil, errors.Wrap(err, "encode JSON value")
	}
	return data, nil
}

// jsonValue decodes JSON into a value for the API.
func jsonValue(data []byte) (*structpb.Value, error) {
	value := &structpb.Value{}
	if err := protojson.Unmarshal(data, value); err != nil {
		return nil, errors.Wrap(err, "decode JSON value")
	}
	return value, nil
}
