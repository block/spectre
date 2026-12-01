package session

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// Value is an SQL value, as MySQL holds one in a user variable or works one out from an expression.
// Its JSON is the spectre.mysql.Value union, or null.
//
//sumtype:decl
type Value interface {
	json.Marshaler
	// Text returns the value as MySQL converts it to a string, with NULL as None.
	Text() Option[string]
	sqlValue()
}

// NullValue is SQL NULL.
type NullValue struct{}

// SignedValue is a signed integer.
type SignedValue int64

// UnsignedValue is an unsigned integer, as MySQL holds literals beyond the signed range.
type UnsignedValue uint64

// DecimalValue is an exact decimal number, written as MySQL writes it.
type DecimalValue string

// DoubleValue is a floating-point number.
type DoubleValue float64

// StringValue is a string.
type StringValue string

func (NullValue) sqlValue()     {}
func (SignedValue) sqlValue()   {}
func (UnsignedValue) sqlValue() {}
func (DecimalValue) sqlValue()  {}
func (DoubleValue) sqlValue()   {}
func (StringValue) sqlValue()   {}

// Text returns None.
func (NullValue) Text() Option[string] { return None[string]() }

// Text returns the integer's digits.
func (v SignedValue) Text() Option[string] { return Some(strconv.FormatInt(int64(v), 10)) }

// Text returns the integer's digits.
func (v UnsignedValue) Text() Option[string] { return Some(strconv.FormatUint(uint64(v), 10)) }

// Text returns the number as written.
func (v DecimalValue) Text() Option[string] { return Some(string(v)) }

// Text returns the shortest digits that read back as the number, with MySQL's unsigned exponent.
func (v DoubleValue) Text() Option[string] {
	return Some(strings.Replace(strconv.FormatFloat(float64(v), 'g', -1, 64), "e+", "e", 1))
}

// Text returns the string.
func (v StringValue) Text() Option[string] { return Some(string(v)) }

// MarshalJSON encodes null.
func (NullValue) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// MarshalJSON encodes an IntegerValue.
func (v SignedValue) MarshalJSON() ([]byte, error) {
	return typedNumber("integer", strconv.FormatInt(int64(v), 10))
}

// MarshalJSON encodes an IntegerValue.
func (v UnsignedValue) MarshalJSON() ([]byte, error) {
	return typedNumber("integer", strconv.FormatUint(uint64(v), 10))
}

// MarshalJSON encodes a DecimalValue, whose digits stay exact as a string.
func (v DecimalValue) MarshalJSON() ([]byte, error) {
	return errors.WithStack2(json.Marshal(typedString{Type: "decimal", Value: string(v)}))
}

// MarshalJSON encodes a DoubleValue.
func (v DoubleValue) MarshalJSON() ([]byte, error) {
	return typedNumber("double", strconv.FormatFloat(float64(v), 'g', -1, 64))
}

// MarshalJSON encodes a StringValue.
func (v StringValue) MarshalJSON() ([]byte, error) {
	return errors.WithStack2(json.Marshal(typedString{Type: "string", Value: string(v)}))
}

type typedString struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

func typedNumber(kind, digits string) ([]byte, error) {
	return errors.WithStack2(json.Marshal(struct {
		Type  string      `json:"type"`
		Value json.Number `json:"value"`
	}{Type: kind, Value: json.Number(digits)}))
}
