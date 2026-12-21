package scripted

import (
	"math"
	"slices"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

// expireProperty is the RedisComparison property that bounds how far expiries differ.
const expireProperty = "expireMs"

// define defines egress.redis, which starts a rule for the commands of a pattern.
func define(scope *javascript.Scope) (javascript.Members[Declarations, rules.Callbacks], error) {
	builder := rules.NewBuilder(scope, rules.Options[string, int64]{
		Prefix:     "EgressRedis",
		Optional:   true,
		Replaces:   true,
		ReplacedBy: true,
		Selector:   validPattern,
		Tolerance:  Some(expiryTolerance),
	})
	return javascript.Members[Declarations, rules.Callbacks]{
		Egress:   Some(builder.Start("egress.redis", "pattern", validPattern)),
		Declared: builder.Declared,
		Instance: builder.Callbacks(),
	}, nil
}

// validPattern returns a pattern that compiles.
func validPattern(text string) (string, error) {
	_, err := compile(text)
	return text, err
}

// expiryTolerance reads a RedisComparison: how many whole milliseconds expiries may differ.
func expiryTolerance(value sobek.Value) (milliseconds int64, err error) {
	object, isObject := value.(*sobek.Object)
	if !isObject || !slices.Equal(object.Keys(), []string{expireProperty}) {
		return 0, errors.Errorf("requires a function or { %s }", expireProperty)
	}
	number := object.Get(expireProperty).ToFloat()
	if math.IsNaN(number) || number < 0 || number != math.Trunc(number) {
		return 0, errors.Errorf("%s must be a whole number of at least 0", expireProperty)
	}
	return int64(number), nil
}
