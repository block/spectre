// Package configfile loads the TOML file of --config. Its string values may name
// environment variables as ${NAME}, which it replaces with their values, so one file
// serves every environment.
package configfile

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	kongtoml "github.com/alecthomas/kong-toml"
	"github.com/pelletier/go-toml/v2/unstable"
)

// reference matches ${NAME}, where NAME is an environment variable name.
var reference = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Lookup returns the value of the environment variable called name, and whether it is set.
type Lookup func(name string) (value string, set bool)

// Loader returns a Kong configuration loader that replaces each ${NAME} in the file's string
// values with the value of the environment variable NAME. A variable that is not set is an error.
func Loader(lookup Lookup) kong.ConfigurationLoader {
	return func(reader io.Reader) (kong.Resolver, error) {
		data, err := io.ReadAll(reader)
		if err != nil {
			return nil, errors.Wrap(err, "read config file")
		}
		expanded, err := expand(data, lookup)
		if err != nil {
			return nil, err
		}
		resolver, err := kongtoml.Loader(newNamed(bytes.NewReader(expanded), nameOf(reader)))
		return resolver, errors.WithStack(err)
	}
}

// expand rewrites each string value of the TOML document data that names environment
// variables as a basic string of its expanded value.
func expand(data []byte, lookup Lookup) ([]byte, error) {
	parser := unstable.Parser{}
	parser.Reset(data)
	values := []stringValue{}
	for parser.NextExpression() {
		values = appendStrings(values, parser.Expression())
	}
	if err := parser.Error(); err != nil {
		return nil, parseError(&parser, err)
	}
	expanded := bytes.Buffer{}
	written := 0
	for _, value := range values {
		if !reference.MatchString(value.text) {
			continue
		}
		text, err := expandString(value.text, lookup)
		if err != nil {
			return nil, err
		}
		expanded.Write(data[written:value.raw.Offset])
		expanded.WriteString(basicString(text))
		written = int(value.raw.Offset + value.raw.Length)
	}
	expanded.Write(data[written:])
	return expanded.Bytes(), nil
}

// parseError places a parser error at its line and column.
func parseError(parser *unstable.Parser, err error) error {
	parsed, ok := errors.AsType[*unstable.ParserError](err)
	if !ok {
		return errors.Wrap(err, "parse config file")
	}
	start := parser.Shape(parser.Range(parsed.Highlight)).Start
	return errors.Errorf("%d:%d: %s", start.Line, start.Column, parsed.Message)
}

// stringValue is a string value of the document: its decoded text, and where it is written.
type stringValue struct {
	text string
	raw  unstable.Range
}

// appendStrings appends the string values within node, through its arrays and inline tables,
// in document order. Keys are nodes of another kind.
func appendStrings(found []stringValue, node *unstable.Node) []stringValue {
	if node.Kind == unstable.String {
		return append(found, stringValue{text: string(node.Data), raw: node.Raw})
	}
	children := node.Children()
	for children.Next() {
		found = appendStrings(found, children.Node())
	}
	return found
}

// expandString replaces each ${NAME} in text with the value of NAME.
func expandString(text string, lookup Lookup) (string, error) {
	missing := []string{}
	expanded := reference.ReplaceAllStringFunc(text, func(match string) string {
		name := reference.FindStringSubmatch(match)[1]
		value, set := lookup(name)
		if !set {
			missing = append(missing, name)
		}
		return value
	})
	if len(missing) > 0 {
		return "", errors.Errorf("config file names environment variable %s, which is not set", missing[0])
	}
	return expanded, nil
}

// basicString encodes value as a TOML basic string, escaping quotes, backslashes and
// control characters.
func basicString(value string) string {
	encoded := strings.Builder{}
	encoded.WriteByte('"')
	for _, r := range value {
		switch {
		case r == '"' || r == '\\':
			encoded.WriteByte('\\')
			encoded.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&encoded, `\u%04X`, r)
		default:
			encoded.WriteRune(r)
		}
	}
	encoded.WriteByte('"')
	return encoded.String()
}

// named is the expanded file, under the name of the file it came from, which errors name.
type named struct {
	io.Reader
	name string
}

func newNamed(reader io.Reader, name string) named {
	return named{Reader: reader, name: name}
}

// Name is the name of the file it came from.
func (n named) Name() string {
	return n.name
}

// nameOf returns the name of the file reader reads, if it has one.
func nameOf(reader io.Reader) string {
	if file, ok := reader.(interface{ Name() string }); ok {
		return file.Name()
	}
	return ""
}
