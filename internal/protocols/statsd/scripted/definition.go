package scripted

import (
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/statsd/metric"
)

// The rule interface and the tag method, as scripts name them.
const (
	prefix    = "EgressStatsD"
	tagMethod = "tag"
	// qualifiedTag prefixes the tag method's errors.
	qualifiedTag = "spectre." + prefix + "Rule." + tagMethod
)

// define defines egress.statsd, whose rules are the shared rules with a tag modifier.
func define(scope *javascript.Scope) (javascript.Members[Declared, rules.Callbacks], error) {
	runtime := scope.Runtime()
	builder := rules.NewBuilder(scope, rules.Options[Selector, Comparison]{
		Prefix:    prefix,
		Optional:  true,
		Tolerance: Some(readComparison),
		Modifiers: Some(tagModifier),
	})
	statsd := runtime.ToValue(func(call sobek.FunctionCall) sobek.Value {
		const qualified = "egress.statsd"
		if len(call.Arguments) != 1 {
			panic(runtime.NewTypeError("spectre.%s requires a pattern", qualified))
		}
		pattern := scope.StringArgument(call, 0, qualified, "pattern")
		if _, err := PatternExpression(pattern); err != nil {
			panic(runtime.NewTypeError("spectre.%s: %v", qualified, err))
		}
		return builder.Rule(Selector{Pattern: pattern})
	})
	return javascript.Members[Declared, rules.Callbacks]{
		Egress:   Some(statsd),
		Declared: builder.Declared,
		Instance: builder.Callbacks(),
	}, nil
}

// tagModifier adds the tag method, which narrows the rule to metrics whose tag matches.
func tagModifier(builder *rules.Builder[Selector, Comparison], object *sobek.Object, selector Selector) {
	runtime := builder.Scope().Runtime()
	builder.Method(object, prefix+"Rule", tagMethod, func(call sobek.FunctionCall) sobek.Value {
		if len(call.Arguments) != 2 {
			panic(runtime.NewTypeError("%s requires a name and a value or function", qualifiedTag))
		}
		name := builder.Scope().StringArgument(call, 0, prefix+"Rule."+tagMethod, "name")
		var tag TagSelector
		if value, isString := call.Argument(1).Export().(string); isString {
			tag = TagValue{Name: name, Value: value}
		} else if function, isFunction := sobek.AssertFunction(call.Argument(1)); isFunction {
			tag = TagScript{Name: name, Callback: builder.Function(TagFunction, function)}
		} else {
			panic(runtime.NewTypeError("%s requires a string or a function", qualifiedTag))
		}
		return builder.Narrowed(object, Selector{Pattern: selector.Pattern, Tags: append(slices.Clone(selector.Tags), tag)})
	})
}

// readComparison reads a MetricComparison object.
func readComparison(value sobek.Value) (Comparison, error) {
	object, isObject := value.(*sobek.Object)
	if !isObject {
		return Comparison{}, errors.New("requires a function or a comparison")
	}
	names := statisticNames()
	if key, unknown := unknownKey(object, names); unknown {
		return Comparison{}, errors.Errorf("does not compare %q; it compares %s", key, strings.Join(names, ", "))
	}
	comparison := Comparison{}
	for _, statistic := range metric.Statistics() {
		property, defined := definedProperty(object, string(statistic)).Get()
		if !defined {
			continue
		}
		tolerance, err := readTolerance(string(statistic), property)
		if err != nil {
			return Comparison{}, err
		}
		comparison.Checks = append(comparison.Checks, Check{Statistic: statistic, Tolerance: tolerance})
	}
	if len(comparison.Checks) == 0 {
		return Comparison{}, errors.Errorf("requires at least one of %s", strings.Join(names, ", "))
	}
	return comparison, nil
}

// statisticNames are the names of the statistics that a comparison may name.
func statisticNames() []string {
	statistics := metric.Statistics()
	names := make([]string, 0, len(statistics))
	for _, statistic := range statistics {
		names = append(names, string(statistic))
	}
	return names
}

// unknownKey is the first of an object's keys that is not one of allowed.
func unknownKey(object *sobek.Object, allowed []string) (key string, unknown bool) {
	for _, key := range object.Keys() {
		if !slices.Contains(allowed, key) {
			return key, true
		}
	}
	return "", false
}

// definedProperty is an object's property, if it has one that is not undefined.
func definedProperty(object *sobek.Object, name string) Option[sobek.Value] {
	property := object.Get(name)
	if property != nil && !sobek.IsUndefined(property) {
		return Some(property)
	}
	return None[sobek.Value]()
}

// readTolerance reads a statistic's Tolerance object, whose absent properties are 0.
func readTolerance(statistic string, value sobek.Value) (Tolerance, error) {
	object, isObject := value.(*sobek.Object)
	if !isObject {
		return Tolerance{}, errors.Errorf("%s requires a tolerance", statistic)
	}
	properties := []string{"upper", "lower", "slack"}
	if key, unknown := unknownKey(object, properties); unknown {
		return Tolerance{}, errors.Errorf("%s does not take %q; it takes upper, lower and slack", statistic, key)
	}
	read := make(map[string]float64, len(properties))
	for _, property := range properties {
		bound, defined := definedProperty(object, property).Get()
		if !defined {
			continue
		}
		number, err := readBound(statistic, property, bound)
		if err != nil {
			return Tolerance{}, err
		}
		read[property] = number
	}
	return Tolerance{Upper: read["upper"], Lower: read["lower"], Slack: read["slack"]}, nil
}

// readBound reads one of a tolerance's numbers.
func readBound(statistic, property string, value sobek.Value) (float64, error) {
	number, isNumber := value.Export().(float64)
	if integer, isInteger := value.Export().(int64); isInteger {
		number, isNumber = float64(integer), true
	}
	if !isNumber || number < 0 {
		return 0, errors.Errorf("%s %s must be a number of at least 0", statistic, property)
	}
	return number, nil
}
