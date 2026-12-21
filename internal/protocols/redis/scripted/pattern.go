package scripted

import (
	"regexp"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/redis/command"
)

// pattern is "<COMMAND> [<key pattern>]", read.
type pattern struct {
	command string
	key     Option[*regexp.Regexp]
}

// matches reports whether the pattern selects a command by its name and first key.
func (p pattern) matches(read command.Command) bool {
	if p.command != read.CommandName() {
		return false
	}
	expression, constrained := p.key.Get()
	if !constrained {
		return true
	}
	first, ok := read.FirstKey().Get()
	return ok && expression.MatchString(first)
}

// arguments are a command of the pattern's name with arguments after it.
func (p pattern) arguments(arguments []string) [][]byte {
	built := [][]byte{[]byte(p.command)}
	for _, argument := range arguments {
		built = append(built, []byte(argument))
	}
	return built
}

// name is the pattern's command name.
func (p pattern) name() string {
	return p.command
}

// segmentPattern matches a pattern's wildcards: "**", "*" and "{name}".
var segmentPattern = regexp.MustCompile(`\*\*|\*|\{[A-Za-z_][A-Za-z0-9_]*\}`)

// compile reads "<COMMAND> [<key pattern>]".
func compile(text string) (pattern, error) {
	name, key, constrained := strings.Cut(strings.TrimSpace(text), " ")
	if name == "" || strings.ContainsAny(name, "*{}") {
		return pattern{}, errors.Errorf("Redis pattern %q must start with a command name", text)
	}
	read := pattern{command: strings.ToUpper(name)}
	if !constrained {
		return read, nil
	}
	key = strings.TrimSpace(key)
	if key == "" || strings.ContainsAny(key, " \t") {
		return pattern{}, errors.Errorf("Redis pattern %q must have one key pattern after the command", text)
	}
	compiledKey, err := keyExpression(key)
	if err != nil {
		return pattern{}, errors.Wrapf(err, "Redis pattern %q", text)
	}
	read.key = Some(compiledKey)
	return read, nil
}

// keyExpression matches the keys a key pattern selects.
func keyExpression(key string) (*regexp.Regexp, error) {
	var expression strings.Builder
	expression.WriteString("^")
	last := 0
	for _, match := range segmentPattern.FindAllStringIndex(key, -1) {
		expression.WriteString(regexp.QuoteMeta(key[last:match[0]]))
		if key[match[0]:match[1]] == "**" {
			expression.WriteString(".*")
		} else {
			expression.WriteString("[^:]*")
		}
		last = match[1]
	}
	expression.WriteString(regexp.QuoteMeta(key[last:]))
	expression.WriteString("$")
	compiledKey, err := regexp.Compile(expression.String())
	return compiledKey, errors.WithStack(err)
}
