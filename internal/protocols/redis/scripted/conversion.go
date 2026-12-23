package scripted

import (
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// Conversion permits replay between the two negotiated connection protocols in one direction.
type Conversion struct {
	Reference resp.Version
	Candidate resp.Version
}

// CheckConversion requires an explicit policy when the connection protocols differ.
func CheckConversion(policy Option[Conversion], reference, candidate resp.Version) error {
	if reference == candidate {
		return nil
	}
	if conversion, ok := policy.Get(); ok && conversion == (Conversion{Reference: reference, Candidate: candidate}) {
		return nil
	}
	return errors.Errorf("RESP%d reference reply requires convertRESP({ reference: %d, candidate: %d }) for a RESP%d candidate", reference, reference, candidate, candidate)
}

// conversionModifier adds Redis's explicit protocol conversion policy to the shared rule builder.
func conversionModifier(builder *rules.Builder[Selector, int64], object *sobek.Object, selector Selector) {
	builder.Method(object, "EgressRedisRule", "convertRESP", func(call sobek.FunctionCall) sobek.Value {
		conversion, err := readConversion(call)
		if err != nil {
			panic(builder.Scope().Runtime().NewTypeError("spectre.EgressRedisRule.convertRESP: %v", err))
		}
		if selector.Conversion.Ok() {
			panic(builder.Scope().Runtime().NewTypeError("spectre.EgressRedisRule.convertRESP may only be called once per rule"))
		}
		selector.Conversion = Some(conversion)
		return builder.Narrowed(object, selector)
	})
}

func readConversion(call sobek.FunctionCall) (Conversion, error) {
	if len(call.Arguments) != 1 {
		return Conversion{}, errors.New("requires { reference: 2 | 3, candidate: 2 | 3 }")
	}
	object, ok := call.Argument(0).(*sobek.Object)
	if !ok || !slices.Equal(slices.Sorted(slices.Values(object.Keys())), []string{"candidate", "reference"}) {
		return Conversion{}, errors.New("requires { reference: 2 | 3, candidate: 2 | 3 }")
	}
	reference, err := conversionVersion(object.Get("reference"))
	if err != nil {
		return Conversion{}, err
	}
	candidate, err := conversionVersion(object.Get("candidate"))
	if err != nil {
		return Conversion{}, err
	}
	if reference == candidate {
		return Conversion{}, errors.New("reference and candidate must differ")
	}
	return Conversion{Reference: reference, Candidate: candidate}, nil
}

func conversionVersion(value sobek.Value) (resp.Version, error) {
	switch value.Export().(type) {
	case int64, float64:
		version, ok := resp.ParseVersion(value.String())
		if ok {
			return version, nil
		}
	}
	return 0, errors.New("reference and candidate must be the number 2 or 3")
}
