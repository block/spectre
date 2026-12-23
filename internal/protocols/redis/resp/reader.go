package resp

import (
	"bufio"
	"bytes"
	"io"
	"strconv"

	"github.com/alecthomas/errors"
)

const (
	// maxBulk is Redis's own default limit on a bulk string.
	maxBulk = 512 << 20
	// maxElements bounds an aggregate, so a malformed length cannot exhaust memory.
	maxElements = 1 << 24
	// maxDepth bounds nesting, so a malformed reply cannot exhaust the stack.
	maxDepth = 64
	// maxLine bounds a line, such as an inline command or a simple string, as the reader buffers it whole.
	maxLine = 64 << 10
)

// Reader reads values from a connection, and keeps the bytes each was read from.
type Reader struct {
	r   *bufio.Reader
	raw []byte
}

// NewReader reads values from r.
func NewReader(r io.Reader) *Reader {
	return &Reader{r: bufio.NewReaderSize(r, maxLine)}
}

// Buffered reports whether bytes that are already read wait in the reader, such as
// the next commands of a pipeline.
func (r *Reader) Buffered() (pending bool) {
	return r.r.Buffered() > 0
}

// Remaining is what is left of the connection, including the bytes already buffered.
func (r *Reader) Remaining() io.Reader {
	return r.r
}

// Read returns the next value, skipping RESP3 attributes, and the bytes it was read from,
// which stay valid until the next read.
func (r *Reader) Read() (Value, []byte, error) {
	r.raw = r.raw[:0]
	for {
		value, err := r.value(0)
		if err != nil {
			return Value{}, nil, err
		}
		if value.Kind != Attribute {
			return value, r.raw, nil
		}
	}
}

// ReadCommand returns the arguments of the next command, sent as an array of bulk strings or
// inline as words, and the bytes it was read from. Empty inline lines are skipped.
func (r *Reader) ReadCommand() (arguments [][]byte, raw []byte, err error) {
	for {
		r.raw = r.raw[:0]
		first, err := r.r.Peek(1)
		if err != nil {
			return nil, nil, errors.WithStack(err)
		}
		if first[0] == byte(Array) {
			read, err := r.arrayCommand()
			return read, r.raw, err
		}
		words, err := r.inlineCommand()
		if err != nil || len(words) > 0 {
			return words, r.raw, err
		}
	}
}

// inlineCommand reads the words of a command sent inline, which are none for an empty line.
func (r *Reader) inlineCommand() (words [][]byte, err error) {
	line, err := r.line()
	if err != nil {
		return nil, err
	}
	return bytes.Fields(bytes.Clone(line)), nil
}

// arrayCommand reads the arguments of a command sent as an array of bulk strings.
func (r *Reader) arrayCommand() (arguments [][]byte, err error) {
	value, err := r.value(0)
	if err != nil {
		return nil, err
	}
	if value.Nil {
		return nil, errors.New("command is empty")
	}
	return commandArguments(value.Elements)
}

// commandArguments returns the bulk strings of a command array's elements.
func commandArguments(elements []Value) ([][]byte, error) {
	if len(elements) == 0 {
		return nil, errors.New("command is empty")
	}
	arguments := make([][]byte, len(elements))
	for index, element := range elements {
		if element.Kind != BulkString || element.Nil {
			return nil, errors.New("command arguments must be bulk strings")
		}
		arguments[index] = element.Text
	}
	return arguments, nil
}

// value reads one value at nesting depth.
func (r *Reader) value(depth int) (Value, error) {
	if depth >= maxDepth {
		return Value{}, errors.New("RESP value is nested too deeply")
	}
	kind, text, err := r.typeLine()
	if err != nil {
		return Value{}, err
	}
	switch kind {
	case SimpleString, Error, Double, BigNumber, Boolean:
		return Value{Kind: kind, Text: bytes.Clone(text)}, nil
	case Integer:
		integer, err := strconv.ParseInt(string(text), 10, 64)
		return Value{Kind: kind, Integer: integer}, errors.Wrap(err, "RESP integer")
	case Null:
		return Value{Kind: kind}, nil
	case BulkString, BulkError, Verbatim:
		return r.bulk(kind, text)
	case Array, Set, Push, Map, Attribute:
		return r.aggregate(kind, text, depth)
	}
	return Value{}, errors.Errorf("RESP type %q is unknown", byte(kind))
}

// typeLine reads the line that starts a value: its type, and the text after it.
func (r *Reader) typeLine() (kind Kind, text []byte, err error) {
	line, err := r.line()
	if err != nil {
		return 0, nil, err
	}
	if len(line) == 0 {
		return 0, nil, errors.New("RESP value has no type")
	}
	return Kind(line[0]), line[1:], nil
}

// bulk reads the content of a string whose length line said length.
func (r *Reader) bulk(kind Kind, length []byte) (Value, error) {
	size, err := r.length(length, maxBulk)
	if err != nil || size < 0 {
		return Value{Kind: kind, Nil: true}, err
	}
	data := make([]byte, size+2)
	if _, err := io.ReadFull(r.r, data); err != nil {
		return Value{}, errors.Wrap(err, "read RESP bulk string")
	}
	r.raw = append(r.raw, data...)
	if !bytes.HasSuffix(data, []byte("\r\n")) {
		return Value{}, errors.New("RESP bulk string does not end its line")
	}
	return Value{Kind: kind, Text: data[:size]}, nil
}

// aggregate reads the elements of an aggregate whose length line said count.
func (r *Reader) aggregate(kind Kind, count []byte, depth int) (Value, error) {
	size, err := r.length(count, maxElements)
	if err != nil || size < 0 {
		return Value{Kind: kind, Nil: true}, err
	}
	if kind == Map || kind == Attribute {
		size *= 2
	}
	elements := make([]Value, 0, min(size, 1024))
	for range size {
		element, err := r.value(depth + 1)
		if err != nil {
			return Value{}, err
		}
		elements = append(elements, element)
	}
	return Value{Kind: kind, Elements: elements}, nil
}

// length reads a length, which is -1 for RESP2's nulls.
func (r *Reader) length(text []byte, limit int) (int, error) {
	length, err := strconv.Atoi(string(text))
	switch {
	case err != nil:
		return 0, errors.Wrap(err, "RESP length")
	case length < -1 || length > limit:
		return 0, errors.Errorf("RESP length %d is out of range", length)
	}
	return length, nil
}

// line reads a line, without its CRLF.
func (r *Reader) line() ([]byte, error) {
	line, err := r.r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, errors.New("RESP line is too long")
	}
	if err != nil {
		return nil, errors.WithStack(err)
	}
	r.raw = append(r.raw, line...)
	return bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r")), nil
}
