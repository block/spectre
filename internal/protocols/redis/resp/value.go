// Package resp reads and writes the Redis serialisation protocol, in versions 2 and 3.
//
// Values keep RESP3's types, so a reply read in version 3 can be written again in version 2
// for a client that negotiated it.
package resp

import (
	"strconv"
)

// Kind is a value's type, named by the byte that starts it on the wire.
type Kind byte

// The kinds of RESP2, then those RESP3 added.
const (
	SimpleString Kind = '+'
	Error        Kind = '-'
	Integer      Kind = ':'
	BulkString   Kind = '$'
	Array        Kind = '*'
	Null         Kind = '_'
	Boolean      Kind = '#'
	Double       Kind = ','
	BigNumber    Kind = '('
	BulkError    Kind = '!'
	Verbatim     Kind = '='
	Map          Kind = '%'
	Attribute    Kind = '|'
	Set          Kind = '~'
	Push         Kind = '>'
)

// Value is one RESP value. A map's elements alternate keys and values.
type Value struct {
	Kind Kind
	// Text is the content of strings, errors, doubles, big numbers and booleans ("t" or "f").
	// A verbatim string keeps its three-letter format and colon.
	Text    []byte
	Integer int64
	// Elements are those of arrays, sets, pushes and maps.
	Elements []Value
	// Nil marks RESP2's null bulk string or null array, as Kind says.
	Nil bool
}

// SimpleText returns a simple string reply.
func SimpleText(text string) Value {
	return Value{Kind: SimpleString, Text: []byte(text)}
}

// OK is the reply of a command that succeeded with nothing to return.
func OK() Value {
	return SimpleText("OK")
}

// Failure returns an error reply. The text starts with an error code, such as "ERR".
func Failure(text string) Value {
	return Value{Kind: Error, Text: []byte(text)}
}

// Int returns an integer reply.
func Int(value int64) Value {
	return Value{Kind: Integer, Integer: value}
}

// Bulk returns a bulk string.
func Bulk(data []byte) Value {
	return Value{Kind: BulkString, Text: data}
}

// NilBulk is RESP2's null bulk string, which RESP3 clients also read as null.
func NilBulk() Value {
	return Value{Kind: BulkString, Nil: true}
}

// List returns an array of elements.
func List(elements ...Value) Value {
	return Value{Kind: Array, Elements: elements}
}

// IsNull reports whether the value is null in either version.
func (v Value) IsNull() bool {
	return v.Nil || v.Kind == Null
}

// IsError reports whether the value is an error reply.
func (v Value) IsError() bool {
	return v.Kind == Error || v.Kind == BulkError
}

// Append writes the value onto dst as the wire has it.
func (v Value) Append(dst []byte) []byte {
	dst = append(dst, byte(v.Kind))
	switch v.Kind {
	case SimpleString, Error, Double, BigNumber, Boolean:
		dst = append(dst, v.Text...)
	case Integer:
		dst = strconv.AppendInt(dst, v.Integer, 10)
	case BulkString, BulkError, Verbatim:
		if v.Nil {
			return append(dst, "-1\r\n"...)
		}
		dst = strconv.AppendInt(dst, int64(len(v.Text)), 10)
		dst = append(dst, "\r\n"...)
		dst = append(dst, v.Text...)
	case Array, Set, Push, Map, Attribute:
		return v.appendAggregate(dst)
	case Null:
	}
	return append(dst, "\r\n"...)
}

// appendAggregate writes an aggregate's length and elements. Maps count pairs.
func (v Value) appendAggregate(dst []byte) []byte {
	if v.Nil {
		return append(dst, "-1\r\n"...)
	}
	count := len(v.Elements)
	if v.Kind == Map || v.Kind == Attribute {
		count /= 2
	}
	dst = strconv.AppendInt(dst, int64(count), 10)
	dst = append(dst, "\r\n"...)
	for _, element := range v.Elements {
		dst = element.Append(dst)
	}
	return dst
}

// Bytes returns the value as the wire has it.
func (v Value) Bytes() []byte {
	return v.Append(nil)
}

// RESP2 returns the value as a RESP2 client reads it, as Redis itself writes RESP3
// types to such clients.
func (v Value) RESP2() Value {
	switch v.Kind {
	case Null:
		return NilBulk()
	case Boolean:
		return v.booleanRESP2()
	case Double, BigNumber:
		return Bulk(v.Text)
	case BulkError:
		return Value{Kind: Error, Text: v.Text}
	case Verbatim:
		return v.verbatimRESP2()
	case Map, Set, Push, Array:
		return v.arrayRESP2()
	case SimpleString, Error, Integer, BulkString, Attribute:
	}
	return v
}

// booleanRESP2 is a boolean as the integer RESP2 clients read.
func (v Value) booleanRESP2() Value {
	if string(v.Text) == "t" {
		return Int(1)
	}
	return Int(0)
}

// verbatimRESP2 is a verbatim string as the bulk string RESP2 clients read, without its format.
func (v Value) verbatimRESP2() Value {
	// The format and its colon take four bytes.
	if len(v.Text) >= 4 {
		return Bulk(v.Text[4:])
	}
	return Bulk(v.Text)
}

// arrayRESP2 is an aggregate as the array RESP2 clients read, with a map's keys and values in turn.
func (v Value) arrayRESP2() Value {
	elements := make([]Value, len(v.Elements))
	for index, element := range v.Elements {
		elements[index] = element.RESP2()
	}
	return Value{Kind: Array, Elements: elements, Nil: v.Nil}
}

// Size estimates the memory the value holds, for budgets.
func (v Value) Size() int {
	size := len(v.Text) + 32
	for _, element := range v.Elements {
		size += element.Size()
	}
	return size
}

// Command writes a command's arguments as an array of bulk strings, as clients send it.
func Command(arguments [][]byte) []byte {
	elements := make([]Value, len(arguments))
	for index, argument := range arguments {
		elements[index] = Bulk(argument)
	}
	return List(elements...).Bytes()
}
