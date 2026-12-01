package session

import (
	"maps"
	"strings"

	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// Defaults are the values that DEFAULT gives each setting, which are also a fresh session's values except
// for those its handshake sets. Sessions that start from the same read of the server share them.
type Defaults struct {
	table  *table
	values map[string]settingState
	// variables are every setting that the server has, as reads of it give them.
	variables map[string]Variable
	schemas   map[string]Schema
	catalog   catalog
	// unread is why the server's settings are not known, if they are not.
	unread Option[string]
}

// Read is what the proxy reads from the server for the defaults.
type Read struct {
	// Session and Global are the rows of name and value of the statements from DefaultsQueries.
	Session, Global map[string]Option[string]
	// Variables are the result of the statement from VariablesQuery, by setting.
	Variables map[string]Variable
	// Schemas are the rows of the statement from SchemasQuery, by database.
	Schemas map[string]Schema
	// Collations are the rows of the statement from CollationsQuery, by collation.
	Collations map[string]Collation
}

// Variable is a setting's column and value, as a read of it with @@ gives them.
type Variable struct {
	Column normaliser.Column
	Value  Option[string]
}

// Schema is a database's default character set and collation.
type Schema struct {
	CharacterSet, Collation string
}

// DefaultsQueries returns the statements whose rows of name and value are a fresh session's settings, and
// the global values of the settings a handshake sets.
func DefaultsQueries() (session, global string) {
	return "SHOW SESSION VARIABLES", showVariables("GLOBAL", newTable().handshakeSettings())
}

func showVariables(scope string, names []string) string {
	return "SHOW " + scope + " VARIABLES WHERE Variable_name IN ('" + strings.Join(names, "', '") + "')"
}

// VariablesQuery returns the statement whose one row reads each of the named settings, in order, as
// a client does. Names that are not settings' are left out.
func VariablesQuery(names []string) (query string, read []string) {
	reads := []string{}
	for _, name := range names {
		name = strings.ToLower(name)
		if isSettingName(name) {
			read = append(read, name)
			reads = append(reads, "@@"+name)
		}
	}
	return "SELECT " + strings.Join(reads, ", "), read
}

// isSettingName reports whether a name has the form of every setting's, which a read writes without quotes.
func isSettingName(name string) bool {
	return name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789_") == ""
}

// SchemasQuery returns the statement whose rows are each database's name, character set and collation.
func SchemasQuery() string {
	return "SELECT SCHEMA_NAME, DEFAULT_CHARACTER_SET_NAME, DEFAULT_COLLATION_NAME FROM information_schema.SCHEMATA"
}

// NewDefaults returns the defaults that the server's settings give.
func NewDefaults(read Read) Defaults {
	defaults := Defaults{
		table: newTable(), values: map[string]settingState{}, variables: maps.Clone(read.Variables), schemas: maps.Clone(read.Schemas),
		catalog: newCatalog(read.Collations),
	}
	for _, rows := range []map[string]Option[string]{read.Session, read.Global} {
		for name, value := range rows {
			name = strings.ToLower(name)
			if !defaults.table.listed(name) {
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

// UnreadDefaults returns defaults that leave every followed setting unknown, because the server's
// could not be read.
func UnreadDefaults() Defaults {
	const reason = "the server's settings could not be read"
	defaults := Defaults{table: newTable(), values: map[string]settingState{}, catalog: newCatalog(nil), unread: Some(reason)}
	for _, name := range defaults.table.followedNames() {
		defaults.values[name] = unknown{Reason: reason}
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

// variable returns how a read of a setting gives it, if the server has the setting.
func (d Defaults) variable(name string) (Variable, bool) {
	variable, ok := d.variables[name]
	return variable, ok
}

// schema returns a database's character set and collation, if the server has the database.
func (d Defaults) schema(name string) (Schema, bool) {
	schema, ok := d.schemas[name]
	return schema, ok
}

// characterSets returns the server's character sets and collations.
func (d Defaults) characterSets() catalog {
	return d.catalog
}

// unknownReads returns why no setting's value is known, if none is.
func (d Defaults) unknownReads() Option[string] {
	return d.unread
}

// rules returns how the session follows each setting.
func (d Defaults) rules() *table {
	return d.table
}
