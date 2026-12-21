package scripted

import (
	"strconv"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/rules"
)

func valuesValue(runtime *sobek.Runtime, values []Option[string]) sobek.Value {
	elements := make([]sobek.Value, 0, len(values))
	for _, value := range values {
		elements = append(elements, nullable(runtime, value))
	}
	return rules.Array(runtime, elements)
}

func rowsValue(runtime *sobek.Runtime, rows []Row) sobek.Value {
	elements := make([]sobek.Value, 0, len(rows))
	for _, row := range rows {
		object := runtime.NewObject()
		for label, value := range row {
			_ = object.Set(label, nullable(runtime, value)) //nolint:errcheck // Plain objects accept any property.
		}
		elements = append(elements, object)
	}
	return rules.Array(runtime, elements)
}

func nullable(runtime *sobek.Runtime, value Option[string]) sobek.Value {
	if text, ok := value.Get(); ok {
		return runtime.ToValue(text)
	}
	return sobek.Null()
}

// statementValues reads the statement values a script passes as arguments.
func statementValues(arguments []sobek.Value) ([]Option[string], error) {
	values := make([]Option[string], 0, len(arguments))
	for _, argument := range arguments {
		text, err := sqlText(argument)
		if err != nil {
			return nil, err
		}
		values = append(values, text)
	}
	return values, nil
}

// arrayElements reads a script array's elements. What names them in the error for a value that is not an array.
func arrayElements(value sobek.Value, what string) ([]sobek.Value, error) {
	array, ok := value.(*sobek.Object)
	if !ok || array.ClassName() != "Array" {
		return nil, errors.Errorf("%s must be an array", what)
	}
	length := array.Get("length").ToInteger()
	elements := make([]sobek.Value, 0, length)
	for index := range length {
		elements = append(elements, array.Get(strconv.FormatInt(index, 10)))
	}
	return elements, nil
}

// readValues reads a script's array of statement values.
func readValues(value sobek.Value) ([]Option[string], error) {
	elements, err := arrayElements(value, "values")
	if err != nil {
		return nil, err
	}
	return statementValues(elements)
}

// readRows reads a script's array of row objects.
func readRows(value sobek.Value) ([]Row, error) {
	elements, err := arrayElements(value, "rows")
	if err != nil {
		return nil, err
	}
	rows := make([]Row, 0, len(elements))
	for _, element := range elements {
		row, err := readRow(element)
		if err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// readRow reads a script's row object.
func readRow(value sobek.Value) (Row, error) {
	object, isObject := value.(*sobek.Object)
	if !isObject || object.ClassName() != "Object" {
		return nil, errors.New("each row must be an object")
	}
	row := Row{}
	for _, label := range object.Keys() {
		text, err := sqlText(object.Get(label))
		if err != nil {
			return nil, errors.Wrapf(err, "row field %q", label)
		}
		row[label] = text
	}
	return row, nil
}

// sqlText is a script value as MySQL's text protocol sends it, with null as NULL.
func sqlText(value sobek.Value) (Option[string], error) {
	switch value := value.Export().(type) {
	case nil:
		return None[string](), nil
	case string:
		return Some(value), nil
	case int64:
		return Some(strconv.FormatInt(value, 10)), nil
	case float64:
		return Some(strconv.FormatFloat(value, 'f', -1, 64)), nil
	case bool:
		if value {
			return Some("1"), nil
		}
		return Some("0"), nil
	}
	return None[string](), errors.Errorf("value of type %T is not a string, number, boolean or null", value.Export())
}
