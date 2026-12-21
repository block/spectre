package statsd

import (
	"context"
	"regexp"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/statsd/metric"
	"github.com/block/spectre/internal/protocols/statsd/scripted"
)

// outcome is what the rules decide for a series.
type outcome string

const (
	// compared series are expected from both sides and compared.
	compared outcome = "compared"
	// ignored series are dropped.
	ignored outcome = "ignored"
)

// resolution is what the rules make of one side's series: the series it is compared as,
// the factor for its values, and how it is compared.
type resolution struct {
	outcome outcome
	series  metric.Series
	scale   float64
	// optional lets the candidate leave the series out.
	optional bool
	// comparison is the statistics checked when function is absent.
	comparison scripted.Comparison
	// function is the compare function that checks the sides' statistics.
	function Option[int]
}

// tagValue is a series' tag, absent when the series has no such tag.
func tagValue(series metric.Series, name string) Option[string] {
	value, present := series.Tags[name]
	if !present {
		return None[string]()
	}
	return Some(value)
}

// resolver applies the scripts' StatsD rules, once for each distinct series of each side.
type resolver struct {
	scripts  *comparison.Scripts
	handle   scripted.Handle
	declared scripted.Declared
	names    map[string]*regexp.Regexp
	resolved map[string]resolution
}

func newResolver(scripts *comparison.Scripts, handle scripted.Handle) (*resolver, error) {
	declared := handle.Declared(scripts.Program())
	names := map[string]*regexp.Regexp{}
	for _, rule := range declared.Rules {
		name, err := scripted.PatternExpression(rule.Selector.Pattern)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		names[rule.Selector.Pattern] = name
	}
	return &resolver{scripts: scripts, handle: handle, declared: declared, names: names, resolved: map[string]resolution{}}, nil
}

// hasRules reports whether scripts declared any StatsD rule.
func (r *resolver) hasRules() bool {
	return len(r.declared.Rules) > 0
}

// size is how many distinct series the resolver remembers.
func (r *resolver) size() int {
	return len(r.resolved)
}

// resolve returns the resolution of each of side's series, running the rules' functions
// in one evaluator for those not seen before. fresh lists the series seen for the first time.
func (r *resolver) resolve(ctx context.Context, side model.Side, series []metric.Series) (resolutions []resolution, fresh []int, err error) {
	resolutions = make([]resolution, len(series))
	for index, one := range series {
		known, ok := r.resolved[resolutionKey(side, one)]
		if !ok {
			fresh = append(fresh, index)
		}
		resolutions[index] = known
	}
	if len(fresh) == 0 {
		return resolutions, nil, nil
	}
	err = r.run(ctx, func(callbacks rules.Callbacks) error {
		for _, index := range fresh {
			resolved, err := r.apply(callbacks, side, series[index])
			if err != nil {
				return errors.Wrapf(err, "StatsD rules for %s", series[index])
			}
			r.resolved[resolutionKey(side, series[index])] = resolved
			resolutions[index] = resolved
		}
		return nil
	})
	return resolutions, fresh, errors.WithStack(err)
}

// run calls run with the rules' functions in a fresh evaluator.
func (r *resolver) run(ctx context.Context, run func(callbacks rules.Callbacks) error) error {
	return errors.WithStack(rules.Run(ctx, r.scripts, r.handle, run))
}

// selects reports whether the selector selects a series, running its tag functions. The first
// failure is left in failure, and selects nothing after it.
func (r *resolver) selects(callbacks rules.Callbacks, failure *error) func(selector scripted.Selector, payload scripted.Mapped) bool {
	return func(selector scripted.Selector, payload scripted.Mapped) bool {
		if *failure != nil || !r.names[selector.Pattern].MatchString(payload.Series.Name) {
			return false
		}
		for _, tag := range selector.Tags {
			selected, err := selectsTag(callbacks, tag, payload.Series)
			if err != nil {
				*failure = err
			}
			if err != nil || !selected {
				return false
			}
		}
		return true
	}
}

// selectsTag reports whether a series' tag satisfies a tag selector, running its function if it has one.
func selectsTag(callbacks rules.Callbacks, tag scripted.TagSelector, series metric.Series) (bool, error) {
	switch tag := tag.(type) {
	case scripted.TagValue:
		return tag.Selects(tagValue(series, tag.Name)), nil
	case scripted.TagScript:
		return errors.WithStack2(scripted.Selects(callbacks, tag.Callback, tagValue(series, tag.Name)))
	}
	return true, nil
}

// apply resolves a series by the rules in order: a map rule passes its series on, and the first
// other rule that selects it decides. A series that no rule decides is matched.
func (r *resolver) apply(callbacks rules.Callbacks, side model.Side, raw metric.Series) (resolution, error) {
	var failure error
	mapping := func(action rules.ActionMap, side model.Side, payload scripted.Mapped) (scripted.Mapped, error) {
		mapped, err := callbacks.Map(action.Callback, scripted.MapCodec(payload.Series), side, payload)
		mapped.Scale *= payload.Scale
		return mapped, errors.WithStack(err)
	}
	resolved, err := rules.Resolver[scripted.Selector, scripted.Mapped]{Selects: r.selects(callbacks, &failure), Mapping: mapping}.Resolve(r.declared.Rules, side, scripted.Mapped{Series: raw, Scale: 1})
	if err != nil || failure != nil {
		return resolution{}, errors.WithStack(errors.Join(err, failure))
	}
	payload := resolved.Payload
	current := resolution{outcome: compared, series: payload.Series, scale: payload.Scale, optional: resolved.Optional(), comparison: scripted.Exact()}
	switch action := resolved.Action().(type) {
	case rules.ActionIgnore:
		current.outcome = ignored
	case rules.ActionMatch:
		if normalise, normalises := action.Normalise.Get(); normalises {
			normalised, err := callbacks.Normalise(normalise, scripted.NormaliseCodec(payload.Series), payload)
			if err != nil {
				return resolution{}, errors.WithStack(err)
			}
			current.series = normalised.Series
		}
	case rules.ActionCompare:
		if tolerance, tolerates := action.Tolerance.Get(); tolerates {
			current.comparison = r.declared.Tolerances[tolerance]
		}
		current.function = action.Callback
	case rules.ActionMap, rules.ActionCombine, rules.ActionSplit:
		return resolution{}, errors.New("StatsD rule has an action that StatsD does not support")
	}
	return current, nil
}

// resolutionKey identifies a side's series, with its exact type, since a mapping may read it.
func resolutionKey(side model.Side, series metric.Series) string {
	return string(side) + "|" + string(series.Type) + "|" + series.Key()
}
