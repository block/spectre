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

// Checked validates and types a response body before a later rule reads it.
func (p Payload) Checked(body schema.Type) (Payload, error) {
	if value, present := p.Body.Get(); present {
		checked, err := schema.As(body, value)
		if err != nil {
			return Payload{}, errors.Wrap(err, "validate body")
		}
		p.Body = Some(checked)
	}
	return p, nil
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
		var err error
		if payload, err = readMember(payload, body, key, member); err != nil {
			return Payload{}, err
		}
	}
	return payload, nil
}

// readMember adds a member of a function's result to payload, checking it.
func readMember(payload Payload, body schema.Type, key string, member schema.Value) (Payload, error) {
	switch key {
	case "status":
		code, ok := readStatus(member)
		if !ok {
			return Payload{}, errors.New("status must be an integer from 100 to 599")
		}
		payload.Status = Some(code)
	case "body":
		checked, err := schema.As(body, member)
		if err != nil {
			return Payload{}, errors.Wrap(err, "validate body")
		}
		payload.Body = Some(checked)
	default:
		return Payload{}, errors.Errorf("response has an unknown member %q", key)
	}
	return payload, nil
}

// readStatus reads an integer from 100 to 599.
func readStatus(member schema.Value) (code int, ok bool) {
	number, isNumber := member.(schema.NumberValue)
	if !isNumber {
		return 0, false
	}
	value := number.Float()
	integral := value == math.Trunc(value)
	inRange := value >= 100 && value <= 599
	return int(value), integral && inRange
}
