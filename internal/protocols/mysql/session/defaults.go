package session

import (
	"maps"
	"strings"

	. "github.com/alecthomas/types/optional"
)

// Defaults are the values that DEFAULT gives each setting, which are also a fresh session's values except
// for those its handshake sets. The server's are read once, and every session of the server shares them.
type Defaults struct {
	table  *table
	values map[string]settingState
}

// DefaultsQueries returns the statements whose rows of name and value are a fresh session's settings, and
// the global values of the settings a handshake sets. A setting the server lacks has no row.
func DefaultsQueries() (session, global string) {
	table := newTable()
	return showVariables("SESSION", table.comparedNames()), showVariables("GLOBAL", table.handshakeSettings())
}

func showVariables(scope string, names []string) string {
	return "SHOW " + scope + " VARIABLES WHERE Variable_name IN ('" + strings.Join(names, "', '") + "')"
}

// NewDefaults returns the defaults that the rows of the statements from DefaultsQueries give.
func NewDefaults(session, global map[string]Option[string]) Defaults {
	defaults := Defaults{table: newTable(), values: map[string]settingState{}}
	for _, rows := range []map[string]Option[string]{session, global} {
		for name, value := range rows {
			name = strings.ToLower(name)
			if !defaults.table.followed(name) {
				continue
			}
			shown, err := defaults.table.shown(name, value)
			if err != nil {
				defaults.values[name] = unknown{Reason: err.Error()}
				continue
			}
			defaults.values[name] = knownSetting{Value: shown}
		}
	}
	return defaults
}

// UnreadDefaults returns defaults that leave every compared setting unknown, because the server's
// could not be read.
func UnreadDefaults() Defaults {
	defaults := Defaults{table: newTable(), values: map[string]settingState{}}
	for _, name := range defaults.table.comparedNames() {
		defaults.values[name] = unknown{Reason: "the server's settings could not be read"}
	}
	return defaults
}

// fresh returns a copy of the defaults, as a fresh session's settings.
func (d Defaults) fresh() map[string]settingState {
	return maps.Clone(d.values)
}

// value returns the value that DEFAULT gives a setting, if the server has it.
func (d Defaults) value(name string) (settingState, bool) {
	value, ok := d.values[name]
	return value, ok
}

// rules returns how the session follows each setting.
func (d Defaults) rules() *table {
	return d.table
}
