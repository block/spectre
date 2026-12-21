package script

import (
	"math"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/schema"
)

// Payload is an ingress response as rules' functions see it: its status and body, either of
// which is None when it is not compared.
type Payload struct {
	Status Option[int]
	Body   Option[schema.Value]
}

// PayloadCodec converts payloads to and from the objects that scripts see. A payload that a script
// returns holds at most a status from 100 to 599 and a body of type body.
func PayloadCodec(body schema.Type) rules.Codec[Payload] {
	return rules.Codec[Payload]{
		Value: payloadValue,
		Read: func(scope *javascript.Scope, value sobek.Value) (Payload, error) {
			read, err := scope.Read(value)
			if err != nil {
				return Payload{}, errors.WithStack(err)
			}
			return readPayload(body, read)
		},
	}
}

func payloadValue(scope *javascript.Scope, payload Payload) (sobek.Value, error) {
	members := map[string]schema.Value{}
	if status, ok := payload.Status.Get(); ok {
		code, err := schema.NewNumber(float64(status))
		if err != nil {
			return nil, errors.WithStack(err)
		}
		members["status"] = code
	}
	if body, ok := payload.Body.Get(); ok {
		members["body"] = body
	}
	object, err := schema.NewObject(members)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return errors.WithStack2(scope.Value(object))
}

// readPayload checks a function's result: an object with at most a status and a body of type body.
func readPayload(body schema.Type, result schema.Value) (Payload, error) {
	response, ok := result.(schema.ObjectValue)
	if !ok {
		return Payload{}, errors.New("response function must return an object")
	}
	payload := Payload{Status: None[int](), Body: None[schema.Value]()}
	for _, key := range response.Keys() {
		member, _ := response.Member(key)
		switch key {
		case "status":
			number, isNumber := member.(schema.NumberValue)
			code := number.Float()
			if !isNumber || code != math.Trunc(code) || code < 100 || code > 599 {
				return Payload{}, errors.New("status must be an integer from 100 to 599")
			}
			payload.Status = Some(int(code))
		case "body":
			checked, err := schema.As(body, member)
			if err != nil {
				return Payload{}, errors.Wrap(err, "validate body")
			}
			payload.Body = Some(checked)
		default:
			return Payload{}, errors.Errorf("response has an unknown member %q", key)
		}
	}
	return payload, nil
}
