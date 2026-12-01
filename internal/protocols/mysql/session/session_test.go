package session_test

import (
	"maps"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/session"
)

// utf8mb4GeneralCI is the collation that the Go driver's handshake names.
const utf8mb4GeneralCI = 45

func TestStatementsRunUnderTheSettingsThatSucceededBeforeThem(t *testing.T) {
	for name, test := range map[string]struct {
		statements []string
		// failed statements are rejected by the server.
		failed   []string
		settings map[string]session.SettingValue
		// dropped are the settings that are unknown, so missing from the context.
		dropped []string
		unknown Option[session.UnknownSetting]
	}{
		"Handshake": {},
		"Literals": {
			statements: []string{"SET time_zone = '+1:00', foreign_key_checks = OFF, sql_select_limit = 10"},
			settings:   map[string]session.SettingValue{"time_zone": session.TimeZoneOffset{Minutes: 60}, "foreign_key_checks": session.Flag(false), "sql_select_limit": session.Integer(10)},
		},
		"BareWordsAndKeywords": {
			statements: []string{"SET time_zone = system, foreign_key_checks = ON, sql_safe_updates = TRUE"},
			settings:   map[string]session.SettingValue{"time_zone": session.SystemTimeZone{}, "foreign_key_checks": session.Flag(true), "sql_safe_updates": session.Flag(true)},
		},
		"Default": {
			statements: []string{"SET time_zone = '+01:00'", "SET @@SESSION.time_zone = DEFAULT"},
		},
		"Later": {
			statements: []string{"SET time_zone = '+01:00'", "SET time_zone = '+02:00'"},
			settings:   map[string]session.SettingValue{"time_zone": session.TimeZoneOffset{Minutes: 120}},
		},
		"Rails": {
			statements: []string{"SET @@SESSION.sql_mode = CONCAT(CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), ',NO_AUTO_VALUE_ON_ZERO')"},
			settings: map[string]session.SettingValue{
				"sql_mode": session.Modes{
					"ONLY_FULL_GROUP_BY", "NO_AUTO_VALUE_ON_ZERO", "STRICT_TRANS_TABLES", "STRICT_ALL_TABLES", "NO_ZERO_IN_DATE",
					"NO_ZERO_DATE", "ERROR_FOR_DIVISION_BY_ZERO", "NO_ENGINE_SUBSTITUTION",
				},
			},
		},
		"CombinedMode": {
			statements: []string{"SET sql_mode = 'ansi'"},
			settings: map[string]session.SettingValue{
				"sql_mode": session.Modes{"REAL_AS_FLOAT", "PIPES_AS_CONCAT", "ANSI_QUOTES", "IGNORE_SPACE", "ONLY_FULL_GROUP_BY", "ANSI"},
			},
		},
		"Names": {
			statements: []string{"SET NAMES utf8 COLLATE utf8_bin"},
			settings: map[string]session.SettingValue{
				"character_set_client": session.Text("utf8mb3"), "character_set_results": session.Text("utf8mb3"),
				"character_set_connection": session.Text("utf8mb3"), "collation_connection": session.Text("utf8mb3_bin"),
			},
		},
		"NamesWithTheDefaultCollation": {
			statements: []string{"SET default_collation_for_utf8mb4 = utf8mb4_general_ci", "SET NAMES 'utf8mb4'"},
			settings: map[string]session.SettingValue{
				"default_collation_for_utf8mb4": session.Text("utf8mb4_general_ci"), "collation_connection": session.Text("utf8mb4_general_ci"),
			},
		},
		"CharacterSetKeepsItsCollationInStep": {
			statements: []string{"SET character_set_connection = latin1, collation_server = utf8mb3_bin"},
			settings: map[string]session.SettingValue{
				"character_set_connection": session.Text("latin1"), "collation_connection": session.Text("latin1_swedish_ci"),
				"collation_server": session.Text("utf8mb3_bin"), "character_set_server": session.Text("utf8mb3"),
			},
		},
		"HandshakeSettingsDefaultToTheGlobalValues": {
			statements: []string{"SET collation_connection = DEFAULT, character_set_results = NULL"},
			settings:   map[string]session.SettingValue{"collation_connection": session.Text("utf8mb4_0900_ai_ci"), "character_set_results": session.NullSetting{}},
		},
		"Ignored": {
			statements: []string{"SET wait_timeout = 10, autocommit = 0, timestamp = 1, max_execution_time = 5, optimizer_switch = UPPER('x')"},
		},
		"NotInTheTable": {
			statements: []string{"SET plugin_mode = 'Fast'"},
			unknown:    Some(session.UnknownSetting{Name: "plugin_mode", Reason: "plugin_mode is not a setting SPECTRE compares"}),
		},
		"NumberForAName": {
			statements: []string{"SET character_set_server = 8"},
			dropped:    []string{"character_set_server", "collation_server"},
			unknown:    Some(session.UnknownSetting{Name: "character_set_server", Reason: "character_set_server: the value is not a string"}),
		},
		"IntegerFromDigits": {
			statements: []string{"SET sql_select_limit = '20'"},
			settings:   map[string]session.SettingValue{"sql_select_limit": session.Integer(20)},
		},
		"NamedZone": {
			statements: []string{"SET time_zone = 'Australia/Sydney'"},
			settings:   map[string]session.SettingValue{"time_zone": session.NamedTimeZone("Australia/Sydney")},
		},
		"NegativeOffset": {
			statements: []string{"SET time_zone = '-9:30'"},
			settings:   map[string]session.SettingValue{"time_zone": session.TimeZoneOffset{Minutes: -570}},
		},
		"Global": {
			statements: []string{"SET GLOBAL time_zone = '+01:00'"},
		},
		"Failed": {
			failed: []string{"SET time_zone = '+01:00'"},
		},
		"UnknownFunction": {
			statements: []string{"SET time_zone = UPPER('+01:00')"},
			dropped:    []string{"time_zone"},
			unknown:    Some(session.UnknownSetting{Name: "time_zone", Reason: "UPPER is not evaluated"}),
		},
		"UnknownValue": {
			statements: []string{"SET foreign_key_checks = 'sometimes'"},
			dropped:    []string{"foreign_key_checks"},
			unknown:    Some(session.UnknownSetting{Name: "foreign_key_checks", Reason: "foreign_key_checks: the value is not a boolean"}),
		},
		"UnknownRead": {
			statements: []string{"SET time_zone = UPPER('+01:00')", "SET @zone = @@time_zone"},
			dropped:    []string{"time_zone"},
			unknown:    Some(session.UnknownSetting{Name: "@zone", Reason: "@@time_zone is unknown: UPPER is not evaluated"}),
		},
		"CharacterSetOfTheDatabase": {
			statements: []string{"SET CHARACTER SET latin1"},
			settings:   map[string]session.SettingValue{"character_set_client": session.Text("latin1"), "character_set_results": session.Text("latin1")},
			dropped:    []string{"character_set_connection", "collation_connection"},
			unknown: Some(session.UnknownSetting{
				Name: "character_set_connection", Reason: "SET CHARACTER SET uses the default database's character set",
			}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI)
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}
			for _, statement := range test.failed {
				execute(t, state, statement, normaliser.Error{Code: 1231, State: "42000", Message: "rejected"})
			}

			ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

			settings := handshake()
			maps.Copy(settings, test.settings)
			for _, name := range test.dropped {
				delete(settings, name)
			}
			assert.Equal(t, session.Statement{
				Kind:    session.Data,
				Context: Some(session.Context{Settings: settings, Variables: map[string]session.Value{}}),
				Unknown: test.unknown,
			}, ran)
		})
	}
}

func TestUserVariablesAreInTheContext(t *testing.T) {
	state := session.New(serverDefaults(), utf8mb4GeneralCI)
	execute(t, state, "SET @a = 1", normaliser.OK{})
	// MySQL evaluates every value of a statement before it assigns any, so @c reads the earlier @a.
	execute(t, state, "SET @a = 2, @B = CONCAT(@a, 'x', 2.50), @c = @a, @d = CONCAT(@unset, 'x'), @e = -5, @f = NULL, "+
		"@g = 2.50, @h = -1.5e0, @i = 18446744073709551615, @j = -9223372036854775808, @k = @@sql_safe_updates, @l = @@time_zone", normaliser.OK{})

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

	assert.Equal(t, session.Statement{
		Kind: session.Data,
		Context: Some(session.Context{
			Settings: handshake(),
			Variables: map[string]session.Value{
				"a": session.SignedValue(2), "b": session.StringValue("1x2.50"), "c": session.SignedValue(1), "d": session.NullValue{},
				"e": session.SignedValue(-5), "f": session.NullValue{}, "g": session.DecimalValue("2.50"), "h": session.DoubleValue(-1.5),
				"i": session.UnsignedValue(18446744073709551615), "j": session.SignedValue(-9223372036854775808),
				"k": session.SignedValue(0), "l": session.StringValue("SYSTEM"),
			},
		}),
	}, ran)
}

func TestResetReturnsToAFreshSession(t *testing.T) {
	state := session.New(serverDefaults(), utf8mb4GeneralCI)
	execute(t, state, "SET time_zone = '+01:00', @a = 1, NAMES latin1", normaliser.OK{})

	state.Reset()

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})
	assert.Equal(t, session.Statement{
		Kind:    session.Data,
		Context: Some(session.Context{Settings: handshake(), Variables: map[string]session.Value{}}),
	}, ran)
}

func TestUnreadDefaultsLeaveEverySettingUnknown(t *testing.T) {
	state := session.New(session.UnreadDefaults(), utf8mb4GeneralCI)

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

	assert.Equal(t, Some(session.UnknownSetting{Name: "auto_increment_increment", Reason: "the server's settings could not be read"}), ran.Unknown)
}

func TestOnlyDataStatementsHaveAContext(t *testing.T) {
	state := session.New(serverDefaults(), utf8mb4GeneralCI)
	for statement, expected := range map[string]session.Statement{
		"SET time_zone = '+01:00'": {Kind: session.Setting},
		"BEGIN":                    {Kind: session.Begin},
		"SHOW VARIABLES":           {Kind: session.Unsupported, Unsupported: "SHOW VARIABLES is not supported"},
	} {
		assert.Equal(t, expected, execute(t, state, statement, normaliser.OK{}), statement)
	}
}

// execute runs a statement on a session with a result, and returns what the session told run.
func execute(t *testing.T, state *session.Session, statement string, result normaliser.Reply) session.Statement {
	t.Helper()
	commands := normaliser.NewParser().Parse(statement)
	assert.Equal(t, 1, len(commands), statement)
	var ran session.Statement
	reply, err := state.Execute(commands[0], func(statement session.Statement) (normaliser.Reply, error) {
		ran = statement
		return result, nil
	})
	assert.NoError(t, err)
	assert.Equal(t, result, reply)
	return ran
}

// serverDefaults are the defaults of a server with a few of the compared settings, as SHOW VARIABLES lists them.
func serverDefaults() session.Defaults {
	return session.NewDefaults(map[string]Option[string]{
		"time_zone": Some("SYSTEM"), "foreign_key_checks": Some("ON"), "sql_safe_updates": Some("OFF"),
		"sql_select_limit": Some("18446744073709551615"), "optimizer_switch": Some("index_merge=on"),
		"sql_mode": Some("ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO," +
			"NO_ENGINE_SUBSTITUTION"),
		"character_set_server": Some("utf8mb4"), "collation_server": Some("utf8mb4_0900_ai_ci"),
		"default_collation_for_utf8mb4": Some("utf8mb4_0900_ai_ci"),
		"character_set_client":          Some("latin1"), "collation_connection": Some("latin1_swedish_ci"),
		"wait_timeout": Some("28800"),
	}, map[string]Option[string]{
		"character_set_client": Some("utf8mb4"), "character_set_connection": Some("utf8mb4"),
		"character_set_results": Some("utf8mb4"), "collation_connection": Some("utf8mb4_0900_ai_ci"),
	})
}

// handshake is the context of a fresh session on the serverDefaults server, after a utf8mb4_general_ci handshake.
func handshake() map[string]session.SettingValue {
	return map[string]session.SettingValue{
		"time_zone": session.SystemTimeZone{}, "foreign_key_checks": session.Flag(true), "sql_safe_updates": session.Flag(false),
		"sql_select_limit": session.Integer(18446744073709551615),
		"sql_mode": session.Modes{
			"ONLY_FULL_GROUP_BY", "STRICT_TRANS_TABLES", "NO_ZERO_IN_DATE", "NO_ZERO_DATE", "ERROR_FOR_DIVISION_BY_ZERO", "NO_ENGINE_SUBSTITUTION",
		},
		"character_set_server": session.Text("utf8mb4"), "collation_server": session.Text("utf8mb4_0900_ai_ci"),
		"default_collation_for_utf8mb4": session.Text("utf8mb4_0900_ai_ci"),
		"character_set_client":          session.Text("utf8mb4"), "character_set_connection": session.Text("utf8mb4"),
		"character_set_results": session.Text("utf8mb4"), "collation_connection": session.Text("utf8mb4_general_ci"),
	}
}
