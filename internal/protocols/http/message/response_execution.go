package message

import (
	"net/http"

	"github.com/alecthomas/errors"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

// responseExecution supplies HTTP codecs and selectors to the shared execution plan.
type responseExecution struct {
	decoder   *Decoder
	request   script.Request
	callbacks rules.Callbacks
	header    http.Header
}

func newResponseExecution(decoder *Decoder, callbacks rules.Callbacks, request script.Request, header http.Header) responseExecution {
	return responseExecution{decoder: decoder, callbacks: callbacks, request: request, header: header}
}

func (e responseExecution) operations() rules.Execution[script.IngressSelector, script.Payload] {
	return rules.Execution[script.IngressSelector, script.Payload]{
		Selects: e.selects, Map: e.mapPayload, Prepare: Some(e.prepare), Normalise: Some(e.normalise),
	}
}

func (e responseExecution) selects(selector script.IngressSelector, payload script.Payload) (bool, error) {
	return errors.WithStack2(script.Selects(e.callbacks, selector, e.request, script.Response{Status: payload.Status, Header: e.header}))
}

func (e responseExecution) mapPayload(action rules.ActionMap, side model.Side, payload script.Payload) (script.Payload, error) {
	read := action.Types[0]
	if side == model.Candidate {
		read = action.Types[1]
	}
	checked, err := e.typed(payload, read)
	if err != nil {
		return script.Payload{}, err
	}
	body, err := e.decoder.bodyType(action.Types[1])
	if err != nil {
		return script.Payload{}, err
	}
	return errors.WithStack2(e.callbacks.Map(action.Callback, script.PayloadCodec(body), side, checked))
}

func (e responseExecution) prepare(action rules.Action, payload script.Payload) (script.Payload, error) {
	var types []schema.TypeRef
	switch action := action.(type) {
	case rules.ActionMatch:
		types = action.Types
	case rules.ActionCompare:
		types = action.Types
	case rules.ActionMap, rules.ActionIgnore, rules.ActionCombine, rules.ActionSplit:
	}
	if len(types) == 0 {
		return payload, nil
	}
	return e.typed(payload, types[0])
}

func (e responseExecution) normalise(action rules.ActionMatch, payload script.Payload) (script.Payload, error) {
	body, err := e.decoder.bodyType(action.Types[0])
	if err != nil {
		return script.Payload{}, err
	}
	index, _ := action.Normalise.Get()
	return errors.WithStack2(e.callbacks.Normalise(index, script.PayloadCodec(body), payload))
}

func (e responseExecution) typed(payload script.Payload, name schema.TypeRef) (script.Payload, error) {
	body, err := e.decoder.bodyType(name)
	if err != nil {
		return script.Payload{}, err
	}
	return errors.WithStack2(payload.Checked(body))
}
