package configfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/kong"

	"github.com/block/spectre/internal/configfile"
)

// command has a plain flag, a list, and a map of tables like the sockets.
type command struct {
	Target  string            `help:"Target."`
	Hosts   []string          `help:"Hosts."`
	Retries int               `help:"Retries."`
	Socket  map[string]socket `help:"Sockets."`
}

type socket struct {
	Target string `json:"target"`
}

// environment is a Lookup over vars.
func environment(vars map[string]string) configfile.Lookup {
	return func(name string) (string, bool) {
		value, set := vars[name]
		return value, set
	}
}

func TestLoaderExpandsEnvironmentVariables(t *testing.T) {
	vars := map[string]string{"DB": "db.example:3306", "REGION": "us-west-2", "EMPTY": "", "QUOTED": `a "b" \c`, "PRICE": "$DB"}
	for name, test := range map[string]struct {
		config   string
		expected command
		err      string
	}{
		"Plain": {
			config:   `target = "${DB}"`,
			expected: command{Target: "db.example:3306"},
		},
		"WithinText": {
			config:   `target = "db-${REGION}.example:${EMPTY}3306"`,
			expected: command{Target: "db-us-west-2.example:3306"},
		},
		"ValueWithADollar": {
			config:   "target = \"${PRICE}\"\n[socket.db]\ntarget = \"${PRICE}\"",
			expected: command{Target: "$DB", Socket: map[string]socket{"db": {Target: "$DB"}}},
		},
		"Quoted": {
			config:   `target = "${QUOTED}"`,
			expected: command{Target: `a "b" \c`},
		},
		"ListAndTables": {
			config:   "hosts = [\"${REGION}\", \"other\"]\nretries = 3\n[socket.db]\ntarget = \"${DB}\"",
			expected: command{Hosts: []string{"us-west-2", "other"}, Retries: 3, Socket: map[string]socket{"db": {Target: "db.example:3306"}}},
		},
		"WithoutBraces": {
			config:   `target = "$DB"`,
			expected: command{Target: "db.example:3306"},
		},
		"MultilineAndLiteral": {
			config:   "hosts = ['${REGION}', \"\"\"\n${DB}\"\"\"]\n",
			expected: command{Hosts: []string{"us-west-2", "db.example:3306"}},
		},
		"InlineTable": {
			config:   "socket = { db = { target = \"${DB}\" } }",
			expected: command{Socket: map[string]socket{"db": {Target: "db.example:3306"}}},
		},
		"Invalid": {
			config: "target = \"${DB}\"\nhosts = [",
			err:    "spectre.toml: 2:9: toml: array is incomplete",
		},
		"Unset": {
			config: `target = "${MISSING}"`,
			err:    "config file names environment variable MISSING, which is not set",
		},
	} {
		t.Run(name, func(t *testing.T) {
			parsed, err := parse(t, test.config, vars)
			if test.err != "" {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), test.err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, test.expected, parsed)
		})
	}
}

func TestLoaderNamesTheFileOfUnknownKeys(t *testing.T) {
	_, err := parse(t, `taget = "${DB}"`, map[string]string{"DB": "db"})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "spectre.toml: unknown configuration keys: taget")
}

// parse parses no arguments, with config as the configuration file.
func parse(t *testing.T, config string, vars map[string]string) (command, error) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "spectre.toml")
	assert.NoError(t, os.WriteFile(file, []byte(config), 0o600))
	var parsed command
	parser, err := kong.New(&parsed, kong.Configuration(configfile.Loader(environment(vars)), file))
	if err != nil {
		return command{}, err
	}
	_, err = parser.Parse(nil)
	return parsed, err
}
