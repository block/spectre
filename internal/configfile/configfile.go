// Package configfile loads the TOML file of --config. Its string values may name
// environment variables as $NAME or ${NAME}, which it replaces with their values, so one
// file serves every environment.
package configfile

import (
	"io"
	"os"

	"github.com/alecthomas/errors"
	"github.com/alecthomas/kong"
	kongtoml "github.com/alecthomas/kong-toml"
)

// Lookup returns the value of the environment variable called name, and whether it is set.
type Lookup func(name string) (value string, set bool)

// Loader returns a Kong configuration loader that loads the file as kong-toml does, and
// expands the environment variables its string values name. A variable that is not set is an error.
func Loader(lookup Lookup) kong.ConfigurationLoader {
	return func(reader io.Reader) (kong.Resolver, error) {
		loaded, err := kongtoml.Loader(reader)
		if err != nil {
			return nil, errors.WithStack(err)
		}
		return newResolver(loaded, lookup), nil
	}
}

// resolver resolves flags from the file, with the environment variables expanded.
type resolver struct {
	kong.Resolver
	lookup Lookup
}

func newResolver(loaded kong.Resolver, lookup Lookup) resolver {
	return resolver{Resolver: loaded, lookup: lookup}
}

// Resolve returns the file's value of flag, with every string in it expanded.
func (r resolver) Resolve(kctx *kong.Context, parent *kong.Path, flag *kong.Flag) (any, error) { //nolint:noany // kong.Resolver's signature.
	value, err := r.Resolver.Resolve(kctx, parent, flag)
	if err != nil {
		return nil, errors.WithStack(err)
	}
	return expand(value, r.lookup)
}

// expand returns a decoded TOML value with its strings expanded, through its tables and
// arrays. It copies them, so the file's own tree is expanded only once.
func expand(value any, lookup Lookup) (any, error) { //nolint:noany // TOML decodes to an untyped tree.
	var err error
	switch typed := value.(type) {
	case string:
		return expandString(typed, lookup)
	case map[string]any: //nolint:noany // A TOML table.
		expanded := make(map[string]any, len(typed)) //nolint:noany // A TOML table.
		for key, item := range typed {
			if expanded[key], err = expand(item, lookup); err != nil {
				return nil, err
			}
		}
		return expanded, nil
	case []any: //nolint:noany // A TOML array.
		expanded := make([]any, len(typed)) //nolint:noany // A TOML array.
		for i, item := range typed {
			if expanded[i], err = expand(item, lookup); err != nil {
				return nil, err
			}
		}
		return expanded, nil
	default:
		return value, nil
	}
}

// expandString replaces each $NAME and ${NAME} in text with the value of NAME.
func expandString(text string, lookup Lookup) (string, error) {
	missing := []string{}
	expanded := os.Expand(text, func(name string) string {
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
