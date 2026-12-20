package resp_test

import (
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/protocols/redis/resp"
)

func TestValuesReadAsWritten(t *testing.T) {
	for name, wire := range map[string]string{
		"Simple":       "+OK\r\n",
		"Error":        "-ERR nope\r\n",
		"Integer":      ":-7\r\n",
		"Bulk":         "$5\r\nhe\r\no\r\n",
		"NullBulk":     "$-1\r\n",
		"NullArray":    "*-1\r\n",
		"Array":        "*2\r\n$1\r\na\r\n:1\r\n",
		"Null":         "_\r\n",
		"Boolean":      "#t\r\n",
		"Double":       ",1.5\r\n",
		"BigNumber":    "(12345678901234567890\r\n",
		"BulkError":    "!3\r\nERR\r\n",
		"Verbatim":     "=7\r\ntxt:abc\r\n",
		"Map":          "%1\r\n+a\r\n:1\r\n",
		"Set":          "~1\r\n+a\r\n",
		"Push":         ">2\r\n+invalidate\r\n*1\r\n+k\r\n",
		"NestedArrays": "*1\r\n*1\r\n*0\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			value, raw, err := resp.NewReader(strings.NewReader(wire)).Read()
			assert.NoError(t, err)
			assert.Equal(t, wire, string(raw))
			assert.Equal(t, wire, string(value.Bytes()))
		})
	}
}

func TestAttributesAreSkipped(t *testing.T) {
	value, _, err := resp.NewReader(strings.NewReader("|1\r\n+ttl\r\n:3\r\n+OK\r\n")).Read()
	assert.NoError(t, err)
	assert.Equal(t, resp.OK(), value)
}

func TestMalformedValuesFail(t *testing.T) {
	for name, wire := range map[string]string{
		"UnknownType":    "?\r\n",
		"BadLength":      "$x\r\n",
		"NegativeLength": "*-2\r\n",
		"ShortBulk":      "$5\r\nab\r\n",
		"UnendedBulk":    "$2\r\nabcd",
		"TooDeep":        strings.Repeat("*1\r\n", 100) + ":1\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := resp.NewReader(strings.NewReader(wire)).Read()
			assert.Error(t, err)
		})
	}
}

func TestCommandsReadFromArraysAndInlineLines(t *testing.T) {
	reader := resp.NewReader(strings.NewReader("\r\nPING\r\n*2\r\n$3\r\nGET\r\n$1\r\nk\r\n"))
	inline, _, err := reader.ReadCommand()
	assert.NoError(t, err)
	assert.Equal(t, [][]byte{[]byte("PING")}, inline)
	assert.True(t, reader.Buffered())
	array, raw, err := reader.ReadCommand()
	assert.NoError(t, err)
	assert.Equal(t, [][]byte{[]byte("GET"), []byte("k")}, array)
	assert.Equal(t, string(resp.Command(array)), string(raw))
}

func TestCommandsNeedBulkStrings(t *testing.T) {
	_, _, err := resp.NewReader(strings.NewReader("*1\r\n:1\r\n")).ReadCommand()
	assert.EqualError(t, err, "command arguments must be bulk strings")
}

func TestRESP3ValuesReadAsRESP2(t *testing.T) {
	for name, test := range map[string]struct {
		value    resp.Value
		expected string
	}{
		"Null":      {value: resp.Value{Kind: resp.Null}, expected: "$-1\r\n"},
		"True":      {value: resp.Value{Kind: resp.Boolean, Text: []byte("t")}, expected: ":1\r\n"},
		"False":     {value: resp.Value{Kind: resp.Boolean, Text: []byte("f")}, expected: ":0\r\n"},
		"Double":    {value: resp.Value{Kind: resp.Double, Text: []byte("1.5")}, expected: "$3\r\n1.5\r\n"},
		"Verbatim":  {value: resp.Value{Kind: resp.Verbatim, Text: []byte("txt:abc")}, expected: "$3\r\nabc\r\n"},
		"BulkError": {value: resp.Value{Kind: resp.BulkError, Text: []byte("ERR x")}, expected: "-ERR x\r\n"},
		"Map": {
			value:    resp.Value{Kind: resp.Map, Elements: []resp.Value{resp.Bulk([]byte("a")), {Kind: resp.Double, Text: []byte("2")}}},
			expected: "*2\r\n$1\r\na\r\n$1\r\n2\r\n",
		},
		"Set": {value: resp.Value{Kind: resp.Set, Elements: []resp.Value{resp.Int(1)}}, expected: "*1\r\n:1\r\n"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, string(test.value.RESP2().Bytes()))
		})
	}
}
