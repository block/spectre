package scripted

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/alecthomas/errors"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/protocols/redis/command"
	"github.com/block/spectre/internal/protocols/redis/resp"
)

// commandValue is a command as scripts read it: its payload.
func commandValue(runtime *sobek.Runtime, read command.Command) (sobek.Value, error) {
	data, err := json.Marshal(read)
	if err != nil {
		return nil, errors.Wrap(err, "encode Redis command")
	}
	parse, err := jsonFunction(runtime, "parse")
	if err != nil {
		return nil, err
	}
	value, err := parse(sobek.Undefined(), runtime.ToValue(string(data)))
	return value, errors.WithStack(err)
}

// readCommand reads a command that a script returned.
func readCommand(runtime *sobek.Runtime, value sobek.Value) (command.Command, error) {
	if sobek.IsUndefined(value) || sobek.IsNull(value) {
		return nil, errors.New("must return a Redis command")
	}
	stringify, err := jsonFunction(runtime, "stringify")
	if err != nil {
		return nil, err
	}
	data, err := stringify(sobek.Undefined(), value)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return errors.WithStack2(command.Decode([]byte(data.String())))
}

// jsonFunction is one of the runtime's JSON functions.
func jsonFunction(runtime *sobek.Runtime, name string) (sobek.Callable, error) {
	function, ok := sobek.AssertFunction(runtime.Get("JSON").ToObject(runtime).Get(name))
	if !ok {
		return nil, errors.Errorf("JSON.%s is not a function", name)
	}
	return function, nil
}

// replyValue is a reply as scripts read it, in RESP2.
func replyValue(runtime *sobek.Runtime, reply resp.Value) sobek.Value {
	reply = reply.RESP2()
	if reply.Nil {
		return sobek.Null()
	}
	switch reply.Kind {
	case resp.BulkString:
		return runtime.ToValue(string(reply.Text))
	case resp.Integer:
		return runtime.ToValue(reply.Integer)
	case resp.Array:
		return arrayReplyValue(runtime, reply.Elements)
	case resp.SimpleString:
		return textObject(runtime, "status", reply.Text)
	case resp.Error:
		return textObject(runtime, "error", reply.Text)
	case resp.Null, resp.Boolean, resp.Double, resp.BigNumber, resp.BulkError, resp.Verbatim, resp.Map,
		resp.Attribute, resp.Set, resp.Push:
	}
	return sobek.Null()
}

// arrayReplyValue is an array reply's elements, as scripts read them.
func arrayReplyValue(runtime *sobek.Runtime, replies []resp.Value) sobek.Value {
	elements := make([]sobek.Value, 0, len(replies))
	for _, element := range replies {
		elements = append(elements, replyValue(runtime, element))
	}
	return arrayValue(runtime, elements)
}

func textObject(runtime *sobek.Runtime, property string, text []byte) sobek.Value {
	object := runtime.NewObject()
	_ = object.Set(property, string(text)) //nolint:errcheck // Plain objects accept any property.
	return object
}

// readReply reads a reply that a script built, as replyValue writes it.
func readReply(value sobek.Value) (resp.Value, error) {
	if sobek.IsUndefined(value) || sobek.IsNull(value) {
		return resp.NilBulk(), nil
	}
	if object, isObject := value.(*sobek.Object); isObject {
		return readReplyObject(object)
	}
	switch exported := value.Export().(type) {
	case string:
		return resp.Bulk([]byte(exported)), nil
	case int64:
		return resp.Int(exported), nil
	case float64:
		return integerReply(exported)
	}
	return resp.Value{}, errors.New("a Redis reply must be a string, number, null, array, { status } or { error }")
}

// readArrayReply reads an array reply's elements.
func readArrayReply(array *sobek.Object) (resp.Value, error) {
	length := int(array.Get("length").ToInteger())
	elements := make([]resp.Value, 0, length)
	for index := range length {
		element, err := readReply(array.Get(strconv.Itoa(index)))
		if err != nil {
			return resp.Value{}, err
		}
		elements = append(elements, element)
	}
	return resp.List(elements...), nil
}

// integerReply is an integer reply of a number, which must be whole.
func integerReply(number float64) (resp.Value, error) {
	if number != math.Trunc(number) || math.IsInf(number, 0) {
		return resp.Value{}, errors.Errorf("a Redis reply number must be an integer, not %s", strconv.FormatFloat(number, 'g', -1, 64))
	}
	return resp.Int(int64(number)), nil
}

// readReplyObject reads an array, or a status or error reply.
func readReplyObject(object *sobek.Object) (resp.Value, error) {
	if object.ClassName() == "Array" {
		return readArrayReply(object)
	}
	keys := object.Keys()
	if len(keys) == 1 && keys[0] == "status" {
		return resp.SimpleText(object.Get("status").String()), nil
	}
	if len(keys) == 1 && keys[0] == "error" {
		return resp.Failure(object.Get("error").String()), nil
	}
	return resp.Value{}, errors.New("a Redis reply object must be an array, { status } or { error }")
}

// arrayValue is an array of elements.
func arrayValue(runtime *sobek.Runtime, elements []sobek.Value) sobek.Value {
	array := runtime.NewArray()
	for index, element := range elements {
		_ = array.Set(strconv.Itoa(index), element) //nolint:errcheck // Arrays accept any index.
	}
	return array
}
