package scripted

import (
	"maps"
	"math"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/statsd/metric"
)

// TagFunction is the kind of a tag selector's function.
const TagFunction rules.Kind = "tag"

// Mapped is a series as functions see it, and the factor for its values.
type Mapped struct {
	Series metric.Series
	Scale  float64
}

// Statistics are a series' values in one window, by the statistics its type has.
type Statistics map[metric.Statistic]float64

// Selects reports whether a tag function accepts the tag's value, which is absent when the series has no such tag.
func Selects(callbacks rules.Callbacks, index int, value Option[string]) (bool, error) {
	function, scope, err := callbacks.Function(TagFunction, index)
	if err != nil {
		return false, errors.WithStack(err)
	}
	argument := sobek.Undefined()
	if text, present := value.Get(); present {
		argument = scope.Runtime().ToValue(text)
	}
	read := func(result sobek.Value) (bool, error) {
		selected, isBoolean := result.Export().(bool)
		if !isBoolean {
			return false, errors.New("StatsD tag function returned a value that is not a boolean")
		}
		return selected, nil
	}
	selected, err := scope.Invoke(function, "StatsD tag function threw an exception", read, argument)
	return selected, errors.WithStack(err)
}

// MapCodec converts series to the Metric that map functions receive, and reads the MappedMetric
// they return, which keeps the original's type, and its tags unless it names its own.
func MapCodec(original metric.Series) rules.Codec[Mapped] {
	return codec(original, true)
}

// NormaliseCodec is MapCodec for normalise functions, whose MetricIdentity has no scale.
func NormaliseCodec(original metric.Series) rules.Codec[Mapped] {
	return codec(original, false)
}

// StatisticsCodec converts statistics to the MetricStatistics that compare functions receive.
func StatisticsCodec() rules.Codec[Statistics] {
	return rules.Codec[Statistics]{
		Value: func(scope *javascript.Scope, statistics Statistics) (sobek.Value, error) {
			object := scope.Runtime().NewObject()
			for statistic, value := range statistics {
				if err := object.Set(string(statistic), value); err != nil {
					return nil, errors.WithStack(err)
				}
			}
			return object, nil
		},
		Read: func(*javascript.Scope, sobek.Value) (Statistics, error) {
			return nil, errors.New("compare functions return no statistics")
		},
	}
}

func codec(original metric.Series, scaled bool) rules.Codec[Mapped] {
	return rules.Codec[Mapped]{
		Value: func(scope *javascript.Scope, payload Mapped) (sobek.Value, error) {
			return metricValue(scope.Runtime(), payload.Series), nil
		},
		Read: func(scope *javascript.Scope, result sobek.Value) (Mapped, error) {
			return readMapped(scope.Runtime(), original, result, scaled)
		},
	}
}

// metricValue is a series as a Metric.
func metricValue(js *sobek.Runtime, series metric.Series) sobek.Value {
	tags := js.NewObject()
	for name, value := range series.Tags {
		_ = tags.Set(name, value) //nolint:errcheck // Plain objects accept any property.
	}
	object := js.NewObject()
	for property, value := range map[string]sobek.Value{
		"name": js.ToValue(series.Name), "type": js.ToValue(string(series.Type)), "tags": tags,
	} {
		_ = object.Set(property, value) //nolint:errcheck // Plain objects accept any property.
	}
	return object
}

// readMapped reads the series a function returned in place of original, and its scale if scaled.
func readMapped(js *sobek.Runtime, original metric.Series, result sobek.Value, scaled bool) (Mapped, error) {
	if sobek.IsUndefined(result) || sobek.IsNull(result) {
		return Mapped{}, errors.New("must return a metric; ignore() drops series")
	}
	object := result.ToObject(js)
	name, isString := object.Get("name").Export().(string)
	if !isString || name == "" {
		return Mapped{}, errors.New("must return a non-empty name")
	}
	mapped := Mapped{Series: metric.Series{Name: name, Type: original.Type, Tags: maps.Clone(original.Tags)}, Scale: 1}
	if tags := object.Get("tags"); tags != nil && !sobek.IsUndefined(tags) {
		tagObject := tags.ToObject(js)
		mapped.Series.Tags = map[string]string{}
		for _, key := range tagObject.Keys() {
			mapped.Series.Tags[key] = tagObject.Get(key).String()
		}
	}
	if scale := object.Get("scale"); scale != nil && !sobek.IsUndefined(scale) {
		if !scaled {
			return Mapped{}, errors.New("must not return a scale")
		}
		mapped.Scale = scale.ToFloat()
		if math.IsNaN(mapped.Scale) || math.IsInf(mapped.Scale, 0) {
			return Mapped{}, errors.New("must return a finite scale")
		}
	}
	return mapped, nil
}
