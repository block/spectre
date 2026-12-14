package session_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"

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
		"NamesDefault": {
			statements: []string{"SET NAMES latin1", "SET NAMES DEFAULT"},
			settings:   map[string]session.SettingValue{"collation_connection": session.Text("utf8mb4_0900_ai_ci")},
		},
		"CharacterSetDefault": {
			statements: []string{"SET CHARACTER SET latin1", "SET CHARACTER SET DEFAULT"},
			settings:   map[string]session.SettingValue{"collation_connection": session.Text("utf8mb4_0900_ai_ci")},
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
			statements: []string{"SET wait_timeout = 10, interactive_timeout = 10, max_execution_time = 5, optimizer_switch = UPPER('x')"},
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
		"IntegersWithinTheirBounds": {
			statements: []string{"SET group_concat_max_len = 1, max_heap_table_size = 20000, default_week_format = 9"},
			settings: map[string]session.SettingValue{
				"group_concat_max_len": session.Integer(4), "max_heap_table_size": session.Integer(19456), "default_week_format": session.Integer(7),
			},
		},
		"JoinSizeTurnsOffBigSelects": {
			statements: []string{"SET max_join_size = 100"},
			settings:   map[string]session.SettingValue{"max_join_size": session.Integer(100), "sql_big_selects": session.Flag(false)},
		},
		"JoinSizeSetBack": {statements: []string{"SET max_join_size = 100", "SET max_join_size = DEFAULT"}},
		"BigSelectsAfterJoinSize": {
			statements: []string{"SET max_join_size = 100", "SET sql_big_selects = ON"},
			settings:   map[string]session.SettingValue{"max_join_size": session.Integer(100)},
		},
		"OffsetBeyondTheLimits": {
			statements: []string{"SET time_zone = '+14:01'"},
			dropped:    []string{"time_zone"},
			unknown:    Some(session.UnknownSetting{Name: "time_zone", Reason: "time_zone: the time zone offset is beyond the server's limits"}),
		},
		"BooleanFromAString": {
			statements: []string{"SET foreign_key_checks = 'true'"},
			dropped:    []string{"foreign_key_checks"},
			unknown:    Some(session.UnknownSetting{Name: "foreign_key_checks", Reason: "foreign_key_checks: the value is not a boolean"}),
		},
		"SpacesAroundAName": {
			statements: []string{"SET sql_mode = 'ANSI, TRADITIONAL'"},
			dropped:    []string{"sql_mode"},
			unknown:    Some(session.UnknownSetting{Name: "sql_mode", Reason: "sql_mode: the value has spaces around a mode"}),
		},
		"MissingCharacterSet": {
			statements: []string{"SET character_set_server = 'klingon'"},
			dropped:    []string{"character_set_server", "collation_server"},
			unknown:    Some(session.UnknownSetting{Name: "character_set_server", Reason: "the server has no such character set"}),
		},
		"CollationOfAnotherCharacterSet": {
			statements: []string{"SET NAMES latin1 COLLATE utf8mb4_bin"},
			settings: map[string]session.SettingValue{
				"character_set_client": session.Text("latin1"), "character_set_results": session.Text("latin1"),
				"character_set_connection": session.Text("latin1"),
			},
			dropped: []string{"collation_connection"},
			unknown: Some(session.UnknownSetting{Name: "collation_connection", Reason: "the collation is not of the character set"}),
		},
		"WideClientCharacterSet": {
			statements: []string{"SET character_set_client = utf16"},
			dropped:    []string{"character_set_client"},
			unknown:    Some(session.UnknownSetting{Name: "character_set_client", Reason: "the server rejects the character set for clients"}),
		},
		"IntegerFromAString": {
			statements: []string{"SET sql_select_limit = '20'"},
			dropped:    []string{"sql_select_limit"},
			unknown:    Some(session.UnknownSetting{Name: "sql_select_limit", Reason: "sql_select_limit: the value is not an unsigned integer"}),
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
		"PinnedTimestamp": {
			statements: []string{"SET timestamp = 1700000000"},
			unknown: Some(session.UnknownSetting{
				Name: "timestamp", Reason: "statements use the value it was set to, which is not followed",
			}),
		},
		"TimestampSetBack": {statements: []string{"SET timestamp = 1700000000, insert_id = 5", "SET timestamp = DEFAULT, insert_id = DEFAULT"}},
		"CharacterSetWithoutADatabase": {
			statements: []string{"SET CHARACTER SET latin1"},
			settings: map[string]session.SettingValue{
				"character_set_client": session.Text("latin1"), "character_set_results": session.Text("latin1"),
				"character_set_connection": session.Text("utf8mb4"), "collation_connection": session.Text("utf8mb4_0900_ai_ci"),
			},
		},
		"CharacterSetOfTheDatabase": {
			statements: []string{"USE shop", "SET CHARACTER SET utf8mb4", "USE other"},
			settings: map[string]session.SettingValue{
				"character_set_client": session.Text("utf8mb4"), "character_set_results": session.Text("utf8mb4"),
				"character_set_connection": session.Text("latin1"), "collation_connection": session.Text("latin1_swedish_ci"),
			},
		},
		"CharacterSetOfAnUnknownDatabase": {
			statements: []string{"USE created_later", "SET CHARACTER SET latin1"},
			settings:   map[string]session.SettingValue{"character_set_client": session.Text("latin1"), "character_set_results": session.Text("latin1")},
			dropped:    []string{"character_set_connection", "collation_connection"},
			unknown: Some(session.UnknownSetting{
				Name: "character_set_connection", Reason: "the default database's character set is not known",
			}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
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
				Context: Some(session.Context{Settings: settings, Variables: map[string]session.Value{}, Characteristics: freshCharacteristics}),
				Unknown: test.unknown,
			}, ran)
		})
	}
}

func TestUserVariablesAreInTheContext(t *testing.T) {
	state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
	execute(t, state, "SET @a = 1, @n = NULL", normaliser.OK{})
	// MySQL evaluates every value of a statement before it assigns any, so @c reads the earlier @a.
	execute(t, state, "SET @a = 2, @B = CONCAT(@a, 'x', 2.50), @c = @a, @d = @n, @e = -5, @f = NULL, "+
		"@g = 2.50, @h = -1.5e0, @i = 18446744073709551615, @j = -9223372036854775808, @k = @@sql_safe_updates, @l = @@time_zone", normaliser.OK{})

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

	assert.Equal(t, session.Statement{
		Kind: session.Data,
		Context: Some(session.Context{
			Settings: handshake(),
			Variables: map[string]session.Value{
				"a": session.SignedValue(2), "b": session.StringValue{Value: "1x2.50", Collation: "utf8mb4_general_ci"}, "c": session.SignedValue(1), "d": session.NullValue{},
				"e": session.SignedValue(-5), "f": session.NullValue{}, "g": session.DecimalValue("2.50"), "h": session.DoubleValue(-1.5),
				"i": session.UnsignedValue(18446744073709551615), "j": session.SignedValue(-9223372036854775808),
				"k": session.SignedValue(0), "l": session.StringValue{Value: "SYSTEM", Collation: "utf8mb3_general_ci"}, "n": session.NullValue{},
			},
			Characteristics: freshCharacteristics,
		}),
	}, ran)
}

// MySQL compares a user variable's string in the collation it was assigned in, whatever the connection's is now.
func TestUserVariablesKeepTheirCollation(t *testing.T) {
	assignedInBinary := []string{"SET collation_connection = utf8mb4_bin", "SET @a = 'A'", "SET collation_connection = utf8mb4_general_ci"}
	inBinary := session.StringValue{Value: "A", Collation: "utf8mb4_bin"}
	for name, test := range map[string]struct {
		statements []string
		variables  map[string]session.Value
		unknown    Option[session.UnknownSetting]
	}{
		"Literal": {statements: assignedInBinary, variables: map[string]session.Value{"a": inBinary}},
		"Introduced": {
			statements: []string{"SET @a = _latin1'A'"},
			variables:  map[string]session.Value{"a": session.StringValue{Value: "A", Collation: "latin1_swedish_ci"}},
		},
		"Copied": {
			statements: append(slices.Clone(assignedInBinary), "SET @b = @a"),
			variables:  map[string]session.Value{"a": inBinary, "b": inBinary},
		},
		"ConcatenatedWithANumber": {
			statements: append(slices.Clone(assignedInBinary), "SET @b = CONCAT(@a, 1)"),
			variables:  map[string]session.Value{"a": inBinary, "b": session.StringValue{Value: "A1", Collation: "utf8mb4_bin"}},
		},
		"ConcatenatedWithALiteral": {
			statements: append(slices.Clone(assignedInBinary), "SET @b = CONCAT(@a, 'x')"),
			variables:  map[string]session.Value{"a": inBinary, "b": session.StringValue{Value: "Ax", Collation: "utf8mb4_bin"}},
		},
		"ConcatenatedSettingWithALiteral": {
			statements: []string{"SET @a = CONCAT(CONCAT(@@time_zone, 'x'), 'y')"},
			variables:  map[string]session.Value{"a": session.StringValue{Value: "SYSTEMxy", Collation: "utf8mb3_general_ci"}},
		},
		"NullLiteral": {statements: []string{"SET @a = NULL", "SET @b = @a"}, variables: map[string]session.Value{"a": session.NullValue{}, "b": session.NullValue{}}},
		"UnsetVariable": {
			statements: []string{"SET @a = @unset"},
			variables:  map[string]session.Value{},
			unknown:    Some(session.UnknownSetting{Name: "@a", Reason: "@unset is unset: a NULL string's collation is not followed"}),
		},
		"NullSetting": {
			statements: []string{"SET character_set_results = NULL", "SET @a = @@character_set_results", "SET character_set_results = utf8mb4"},
			variables:  map[string]session.Value{},
			unknown:    Some(session.UnknownSetting{Name: "@a", Reason: "@@character_set_results is NULL: a NULL string's collation is not followed"}),
		},
		"ConcatenatedNull": {
			statements: []string{"SET @a = NULL", "SET @b = CONCAT(@a, 'x')"},
			variables:  map[string]session.Value{"a": session.NullValue{}},
			unknown:    Some(session.UnknownSetting{Name: "@b", Reason: "CONCAT is NULL: a NULL string's collation is not followed"}),
		},
		"ConcatenatedVariablesInDifferentCollations": {
			statements: append(slices.Clone(assignedInBinary), "SET @b = 'B'", "SET @c = CONCAT(@a, @b)"),
			variables:  map[string]session.Value{"a": inBinary, "b": session.StringValue{Value: "B", Collation: "utf8mb4_general_ci"}},
			unknown:    Some(session.UnknownSetting{Name: "@c", Reason: "CONCAT of strings in different collations is not evaluated"}),
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}
			assert.Equal(t, session.Statement{
				Kind:    session.Data,
				Context: Some(session.Context{Settings: handshake(), Variables: test.variables, Characteristics: freshCharacteristics}),
				Unknown: test.unknown,
			}, execute(t, state, "SELECT id FROM orders", normaliser.Rows{}))
		})
	}
}

// A SET of a setting that the server lacks fails as a whole, with the name as written. SET TRANSACTION's
// assignments are named by the parser, so they never fail this way.
func TestSetsOfMissingSettingsFail(t *testing.T) {
	missing := func(name string) Option[normaliser.Error] {
		return Some(normaliser.Error{Code: 1193, State: "HY000", Message: "Unknown system variable '" + name + "'"})
	}
	for name, test := range map[string]struct {
		statement string
		fails     Option[normaliser.Error]
	}{
		"Missing":            {statement: "SET time_zone = '+01:00', No_Such_Setting = 1", fails: missing("No_Such_Setting")},
		"Scoped":             {statement: "SET @@SESSION.no_such_setting = 1", fails: missing("no_such_setting")},
		"RemovedAlias":       {statement: "SET tx_isolation = 'READ-COMMITTED'", fails: missing("tx_isolation")},
		"Present":            {statement: "SET time_zone = '+01:00'"},
		"Transaction":        {statement: "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"},
		"SessionTransaction": {statement: "SET SESSION TRANSACTION READ ONLY"},
		"Names":              {statement: "SET NAMES latin1"},
		"UserVariable":       {statement: "SET @no_such_setting = 1"},
		"ComponentSetting":   {statement: "SET @@validate_password.length = 10"},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			ran := execute(t, state, test.statement, normaliser.OK{})
			assert.Equal(t, test.fails, ran.Fails)
		})
	}
}

// A reset returns the session to the server's defaults, so the character sets are the server's global ones
// rather than the handshake's.
func TestResetReturnsToTheServersDefaults(t *testing.T) {
	state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
	execute(t, state, "SET time_zone = '+01:00', @a = 1, NAMES latin1", normaliser.OK{})
	execute(t, state, "SET TRANSACTION READ ONLY", normaliser.OK{})
	execute(t, state, "BEGIN", normaliser.OK{})

	state.Reset()

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})
	settings := handshake()
	settings["collation_connection"] = session.Text("utf8mb4_0900_ai_ci")
	assert.Equal(t, session.Statement{
		Kind:    session.Data,
		Context: Some(session.Context{Settings: settings, Variables: map[string]session.Value{}, Characteristics: freshCharacteristics}),
	}, ran)
}

func TestUnreadDefaultsLeaveEverySettingUnknown(t *testing.T) {
	state := session.New(session.UnreadDefaults(), utf8mb4GeneralCI, None[string]())

	ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

	assert.Equal(t, Some(session.UnknownSetting{Name: "auto_increment_increment", Reason: "the server's settings could not be read"}), ran.Unknown)
}

func TestOnlyDataStatementsHaveAContext(t *testing.T) {
	for statement, expected := range map[string]session.Statement{
		"SET time_zone = '+01:00'": {Kind: session.Setting},
		"BEGIN":                    {Kind: session.Begin, After: Some(session.Transaction(1))},
		"SHOW VARIABLES":           {Kind: session.Unanswerable, Unsupported: "SHOW VARIABLES is not supported"},
	} {
		state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
		assert.Equal(t, expected, execute(t, state, statement, normaliser.OK{}), statement)
	}
}

// While sql_mode is unknown, a statement that reads differently under other modes cannot be followed.
func TestStatementsThatReadDifferentlyWhileSQLModeIsUnknownAreUnsupported(t *testing.T) {
	const reason = "the statement reads differently under SQL modes, and sql_mode is unknown"
	for name, test := range map[string]struct {
		statement string
		expected  session.Statement
	}{
		"SameInEveryMode":         {statement: "SET @mark = 'a'", expected: session.Statement{Kind: session.Setting}},
		"DoubleQuoted":            {statement: `SET @mark = "a"`, expected: session.Statement{Kind: session.Unsupported, Unsupported: reason}},
		"Concatenation":           {statement: "SET @mark = 'a' || 'b'", expected: session.Statement{Kind: session.Unsupported, Unsupported: reason}},
		"SettingsRead":            {statement: "SELECT @@time_zone", expected: session.Statement{Kind: session.SettingsRead}},
		"SettingsReadWithAString": {statement: `SELECT @@time_zone, "a"`, expected: session.Statement{Kind: session.Unsupported, Unsupported: reason}},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			execute(t, state, "SET sql_mode = UPPER('ansi_quotes')", normaliser.OK{})
			assert.Equal(t, normaliser.UnknownMode, state.ParserMode())
			commands := normaliser.NewParser().ParseInMode(test.statement, state.ParserMode())
			assert.Equal(t, 1, len(commands))

			var ran session.Statement
			_, err := state.Execute(commands[0], func(statement session.Statement) (normaliser.Reply, error) {
				ran = statement
				return normaliser.OK{}, nil
			})
			assert.NoError(t, err)
			assert.Equal(t, test.expected, session.Statement{Kind: ran.Kind, Unsupported: ran.Unsupported})
		})
	}
}

// Statements read under the session's SQL mode, as far as it changes parsing.
func TestStatementsReadUnderTheSessionsSQLMode(t *testing.T) {
	for name, test := range map[string]struct {
		statements []string
		expected   parsermysql.SQLMode
	}{
		"ServerDefault": {
			expected: parsermysql.ModeOnlyFullGroupBy | parsermysql.ModeStrictTransTables | parsermysql.ModeNoZeroInDate |
				parsermysql.ModeNoZeroDate | parsermysql.ModeErrorForDivisionByZero | parsermysql.ModeNoEngineSubstitution,
		},
		"Set": {
			statements: []string{"SET sql_mode = 'ANSI_QUOTES,NO_BACKSLASH_ESCAPES'"},
			expected:   parsermysql.ModeANSIQuotes | parsermysql.ModeNoBackslashEscapes,
		},
		"Combined": {
			statements: []string{"SET sql_mode = 'ANSI'"},
			expected: parsermysql.ModeANSI | parsermysql.ModeRealAsFloat | parsermysql.ModePipesAsConcat | parsermysql.ModeANSIQuotes |
				parsermysql.ModeIgnoreSpace | parsermysql.ModeOnlyFullGroupBy,
		},
		"Unknown": {statements: []string{"SET sql_mode = UPPER('ansi_quotes')"}, expected: normaliser.UnknownMode},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}
			assert.Equal(t, test.expected, state.ParserMode())
		})
	}
}

// A settings read is answered from the session's settings, with the columns that the server gives it.
func TestSettingsReadsAreAnsweredFromTheSession(t *testing.T) {
	type ran = session.Statement
	text := func(name, value string, collation uint16, length uint32) normaliser.Rows {
		return normaliser.Rows{
			Columns: []normaliser.Column{{Name: name, Charset: collation, Length: length, Type: mysql.MYSQL_TYPE_VAR_STRING, Decimals: 31}},
			Rows:    [][]Option[string]{{Some(value)}},
		}
	}
	unknownAs := func(name, reason string) ran {
		return ran{Kind: session.SettingsRead, Unknown: Some(session.UnknownSetting{Name: name, Reason: reason})}
	}
	for name, test := range map[string]struct {
		database   Option[string]
		statements []string
		read       string
		expected   ran
	}{
		"Constants": {
			read: "SELECT 1, TRUE, 'abc' AS label, NULL /* why */",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: []normaliser.Column{
					{Name: "1", Charset: 63, Length: 2, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG},
					{Name: "TRUE", Charset: 63, Length: 1, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG},
					{Name: "label", Charset: utf8mb4GeneralCI, Length: 12, Type: mysql.MYSQL_TYPE_VAR_STRING, Flags: mysql.NOT_NULL_FLAG, Decimals: 31},
					{Name: "NULL", Charset: 63, Type: mysql.MYSQL_TYPE_NULL, Flags: mysql.BINARY_FLAG},
				},
				Rows: [][]Option[string]{{Some("1"), Some("1"), Some("abc"), None[string]()}},
			})},
		},
		"BooleanConstants": {
			read: "SELECT false, true /* c */",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: []normaliser.Column{
					{Name: "false", Charset: 63, Length: 1, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG},
					{Name: "true", Charset: 63, Length: 1, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG},
				},
				Rows: [][]Option[string]{{Some("0"), Some("1")}},
			})},
		},
		"ServerValue": {
			read:     "SELECT @@wait_timeout",
			expected: ran{Kind: session.SettingsRead, Answer: Some(answerOf("@@wait_timeout", integerVariable("28800", 8, mysql.UNSIGNED_FLAG)))},
		},
		"SessionValue": {
			statements: []string{"SET time_zone = '+01:00', foreign_key_checks = OFF"},
			read:       "SELECT @@SESSION.time_zone, @@foreign_key_checks AS checks",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: []normaliser.Column{
					text("@@SESSION.time_zone", "", utf8mb4GeneralCI, 87380).Columns[0],
					{Name: "checks", Charset: 63, Length: 1, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: mysql.BINARY_FLAG},
				},
				Rows: [][]Option[string]{{Some("+01:00"), Some("0")}},
			})},
		},
		"ResultsInAnotherCharacterSet": {
			statements: []string{"SET NAMES latin1"},
			read:       "SELECT @@time_zone",
			expected:   ran{Kind: session.SettingsRead, Answer: Some(text("@@time_zone", "SYSTEM", 8, 21845))},
		},
		"NullResults": {
			statements: []string{"SET character_set_results = NULL"},
			read:       "SELECT @@time_zone, 'a'",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: []normaliser.Column{
					text("@@time_zone", "", 33, 65535).Columns[0],
					{Name: "a", Charset: utf8mb4GeneralCI, Length: 4, Type: mysql.MYSQL_TYPE_VAR_STRING, Flags: mysql.NOT_NULL_FLAG, Decimals: 31},
				},
				Rows: [][]Option[string]{{Some("SYSTEM"), Some("a")}},
			})},
		},
		"BinaryCollation": {
			statements: []string{"SET NAMES utf8mb4 COLLATE utf8mb4_bin"},
			read:       "SELECT 'a'",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: []normaliser.Column{{
					Name: "a", Charset: 46, Length: 4, Type: mysql.MYSQL_TYPE_VAR_STRING, Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG, Decimals: 31,
				}},
				Rows: [][]Option[string]{{Some("a")}},
			})},
		},
		"ServerCharacterSetWithoutADatabase": {
			read:     "SELECT @@character_set_database",
			expected: ran{Kind: session.SettingsRead, Answer: Some(text("@@character_set_database", "utf8mb4", utf8mb4GeneralCI, 87380))},
		},
		"LoginDatabasesCharacterSet": {
			database: Some("shop"),
			read:     "SELECT @@collation_database",
			expected: ran{Kind: session.SettingsRead, Answer: Some(text("@@collation_database", "latin1_swedish_ci", utf8mb4GeneralCI, 87380))},
		},
		"UsedDatabasesCharacterSet": {
			statements: []string{"USE shop"},
			read:       "SELECT @@character_set_database",
			expected:   ran{Kind: session.SettingsRead, Answer: Some(text("@@character_set_database", "latin1", utf8mb4GeneralCI, 87380))},
		},
		"UnknownDatabase": {
			statements: []string{"USE warehouse"},
			read:       "SELECT @@character_set_database",
			expected:   unknownAs("character_set_database", "the default database's character set is not known"),
		},
		"WideResults": {
			statements: []string{"SET character_set_results = utf16"},
			read:       "SELECT @@time_zone",
			expected:   unknownAs("character_set_results", "answers are not given in the results' character set"),
		},
		"NonASCIIName": {
			read:     "SELECT @@time_zone AS `zoné`",
			expected: unknownAs("zoné", "the column's name or value is not ASCII"),
		},
		"LongName": {
			read:     "SELECT @@time_zone AS `" + strings.Repeat("z", 257) + "`",
			expected: unknownAs(strings.Repeat("z", 257), "the column's name is longer than the server keeps"),
		},
		"NamedZone": {
			statements: []string{"SET time_zone = 'Australia/Sydney'"},
			read:       "SELECT @@time_zone",
			expected:   unknownAs("time_zone", "the server spells a named time zone as it first loaded it"),
		},
		"SetDatabaseCharacterSet": {
			statements: []string{"SET character_set_database = latin1"},
			read:       "SELECT @@collation_database",
			expected:   unknownAs("collation_database", "the value it was set to is not evaluated"),
		},
		"DatabaseSelectedAfterSettingItsCharacterSet": {
			statements: []string{"SET collation_database = latin1_bin", "USE shop"},
			read:       "SELECT @@collation_database",
			expected:   ran{Kind: session.SettingsRead, Answer: Some(text("@@collation_database", "latin1_swedish_ci", utf8mb4GeneralCI, 87380))},
		},
		"MissingSettingFails": {
			read: "SELECT @@time_zone, @@No_Such_Setting",
			expected: ran{Kind: session.SettingsRead, Fails: Some(normaliser.Error{
				Code: 1193, State: "HY000", Message: "Unknown system variable 'No_Such_Setting'",
			})},
		},
		"ComponentSetting": {
			read:     "SELECT @@validate_password.length",
			expected: unknownAs("validate_password.length", "a component's settings are not read"),
		},
		"ZeroLimit": {
			statements: []string{"SET sql_select_limit = 0"},
			read:       "SELECT @@wait_timeout",
			expected: ran{Kind: session.SettingsRead, Answer: Some(normaliser.Rows{
				Columns: answerOf("@@wait_timeout", integerVariable("28800", 8, mysql.UNSIGNED_FLAG)).Columns,
			})},
		},
		"UnknownLimit": {
			statements: []string{"SET sql_select_limit = '20'"},
			read:       "SELECT 1",
			expected:   unknownAs("sql_select_limit", "sql_select_limit: the value is not an unsigned integer"),
		},
		"Global":   {read: "SELECT @@GLOBAL.time_zone", expected: unknownAs("time_zone", "global values are not read")},
		"Volatile": {read: "SELECT @@timestamp", expected: unknownAs("timestamp", "its value depends on the statements run or the time")},
		"IgnoredSettingThatWasSet": {
			statements: []string{"SET wait_timeout = 10"},
			read:       "SELECT @@wait_timeout",
			expected:   unknownAs("wait_timeout", "the value it was set to is not evaluated"),
		},
		"UnknownSetting": {
			statements: []string{"SET time_zone = UPPER('+01:00')"},
			read:       "SELECT @@time_zone",
			expected:   unknownAs("time_zone", "UPPER is not evaluated"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, test.database)
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}
			assert.Equal(t, test.expected, execute(t, state, test.read, normaliser.OK{}))
		})
	}
}

// answerOf is the answer to a read of one setting, as the server describes it.
func answerOf(name string, variable session.Variable) normaliser.Rows {
	variable.Column.Name = name
	return normaliser.Rows{Columns: []normaliser.Column{variable.Column}, Rows: [][]Option[string]{{variable.Value}}}
}

// A connection's statements start and end transactions as MySQL does, so each statement is told the
// transaction it runs in, and how it ends it.
func TestTransactionsFollowTheConnectionsStatements(t *testing.T) {
	type ran = session.Statement
	first, second := Some(session.Transaction(1)), Some(session.Transaction(2))
	commit := Some(session.Commit)
	savepoint := func(action session.SavepointAction, depth int) Option[session.SavepointChange] {
		return Some(session.SavepointChange{Action: action, Depth: depth})
	}
	noSavepoint := Some(normaliser.Error{Code: 1305, State: "42000", Message: "SAVEPOINT b does not exist"})
	for name, test := range map[string]struct {
		statements []string
		// failed are the indexes of statements that the server rejects.
		failed   []int
		expected []ran
	}{
		"Autocommit": {
			statements: []string{"SELECT id FROM orders", "UPDATE orders SET label = 'A' WHERE id = 7"},
			expected:   []ran{{Kind: session.Data}, {Kind: session.Data}},
		},
		"BeginAndCommit": {
			statements: []string{"START TRANSACTION", "SELECT id FROM orders", "COMMIT", "SELECT id FROM orders", "BEGIN", "ROLLBACK"},
			expected: []ran{
				{Kind: session.Begin, After: first}, {Kind: session.Data, Transaction: first, After: first},
				{Kind: session.End, Transaction: first, Ends: commit}, {Kind: session.Data},
				{Kind: session.Begin, After: second}, {Kind: session.End, Transaction: second, Ends: Some(session.Rollback)},
			},
		},
		"BeginCommitsTheOpenTransaction": {
			statements: []string{"BEGIN WORK", "BEGIN", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Begin, After: first}, {Kind: session.Begin, Transaction: first, After: second, Ends: commit},
				{Kind: session.Data, Transaction: second, After: second},
			},
		},
		"EndOutsideATransaction": {
			statements: []string{"COMMIT", "ROLLBACK"},
			expected:   []ran{{Kind: session.End}, {Kind: session.End}},
		},
		// Connector/J turns autocommit off, and every statement on a table after a commit starts the next transaction.
		"AutocommitOff": {
			statements: []string{
				"SET autocommit=0", "SELECT 1", "SELECT NOW()", "SELECT id FROM orders", "COMMIT", "SELECT id FROM orders",
				"SET autocommit=1", "SELECT id FROM orders",
			},
			expected: []ran{
				{Kind: session.Setting}, {Kind: session.SettingsRead}, {Kind: session.Data},
				{Kind: session.Data, Transaction: first, After: first}, {Kind: session.End, Transaction: first, Ends: commit},
				{Kind: session.Data, Transaction: second, After: second}, {Kind: session.Setting, Transaction: second, Ends: commit},
				{Kind: session.Data},
			},
		},
		"AutocommitSpelledOtherwise": {
			statements: []string{"SET SESSION autocommit = OFF", "SELECT id FROM orders", "SET @@autocommit = ON", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Setting}, {Kind: session.Data, Transaction: first, After: first},
				{Kind: session.Setting, Transaction: first, Ends: commit}, {Kind: session.Data},
			},
		},
		"AutocommitOnInsideBegin": {
			statements: []string{"BEGIN", "SET autocommit = 1", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Begin, After: first}, {Kind: session.Setting, Transaction: first, After: first},
				{Kind: session.Data, Transaction: first, After: first},
			},
		},
		"GlobalAndUserVariablesAreNotTheSessions": {
			statements: []string{"SET GLOBAL autocommit = 0", "SET @autocommit = 0", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Unsupported, Unsupported: "SET GLOBAL is not supported", ChangesDefaults: true},
				{Kind: session.Setting}, {Kind: session.Data},
			},
		},
		"PersistedIsNotTheSessions": {
			statements: []string{"SET PERSIST autocommit = 0", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Unsupported, Unsupported: "SET GLOBAL is not supported", ChangesDefaults: true}, {Kind: session.Data},
			},
		},
		"FailedStatementStartsATransaction": {
			statements: []string{"SET autocommit = 0", "INSERT INTO orders VALUES (1)", "SELECT id FROM orders"},
			failed:     []int{1},
			expected: []ran{
				{Kind: session.Setting}, {Kind: session.Data, Transaction: first, After: first},
				{Kind: session.Data, Transaction: first, After: first},
			},
		},
		"DDLIsUnsupported": {
			statements: []string{"SET autocommit = 0", "CREATE TABLE items (id INT)", "SELECT id FROM orders"},
			expected: []ran{
				{Kind: session.Setting}, {Kind: session.Unsupported, Unsupported: "DDL and administrative statements are not supported"},
				{Kind: session.Data, Transaction: first, After: first},
			},
		},
		"Savepoints": {
			statements: []string{
				"BEGIN", "SAVEPOINT a", "SAVEPOINT b", "SAVEPOINT a", "ROLLBACK TO SAVEPOINT b", "RELEASE SAVEPOINT b",
				"RELEASE SAVEPOINT b", "COMMIT",
			},
			expected: []ran{
				{Kind: session.Begin, After: first},
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.SetSavepoint, 1)},
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.SetSavepoint, 2)},
				// A savepoint of the same name replaces the earlier one.
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.SetSavepoint, 2)},
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.RollbackToSavepoint, 1)},
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.ReleaseSavepoint, 1)},
				{Kind: session.Savepoint, Transaction: first, After: first, Fails: noSavepoint},
				{Kind: session.End, Transaction: first, Ends: commit},
			},
		},
		"SavepointsEndWithTheirTransaction": {
			statements: []string{"BEGIN", "SAVEPOINT b", "COMMIT", "BEGIN", "ROLLBACK TO b"},
			failed:     []int{4},
			expected: []ran{
				{Kind: session.Begin, After: first},
				{Kind: session.Savepoint, Transaction: first, After: first, Savepoint: savepoint(session.SetSavepoint, 1)},
				{Kind: session.End, Transaction: first, Ends: commit}, {Kind: session.Begin, After: second},
				{Kind: session.Savepoint, Transaction: second, After: second, Fails: noSavepoint},
			},
		},
		"SavepointOutsideATransaction": {
			statements: []string{"SAVEPOINT b", "ROLLBACK TO SAVEPOINT b"},
			failed:     []int{1},
			expected:   []ran{{Kind: session.Savepoint}, {Kind: session.Savepoint, Fails: noSavepoint}},
		},
		"SavepointBeforeATransactionsFirstStatement": {
			statements: []string{"SET autocommit = 0", "SAVEPOINT b"},
			expected: []ran{
				{Kind: session.Setting},
				{Kind: session.Unsupported, Unsupported: "savepoints before a transaction's first statement are not supported"},
			},
		},
		"ChainedCompletion": {
			statements: []string{"SET completion_type = 'CHAIN'", "BEGIN", "COMMIT"},
			expected: []ran{
				{Kind: session.Setting}, {Kind: session.Begin, After: first},
				{Kind: session.Unsupported, Unsupported: "completion_type other than NO_CHAIN is not supported", Transaction: first, After: first},
			},
		},
		"NextTransactionsCharacteristicsInsideOne": {
			statements: []string{"BEGIN", "SET TRANSACTION READ ONLY", "SET SESSION TRANSACTION READ ONLY"},
			failed:     []int{1},
			expected: []ran{
				{Kind: session.Begin, After: first},
				{Kind: session.Setting, Transaction: first, After: first, Fails: Some(normaliser.Error{
					Code: 1568, State: "25001", Message: "Transaction characteristics can't be changed while a transaction is in progress",
				})},
				{Kind: session.Setting, Transaction: first, After: first},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			statements := []ran{}
			for index, statement := range test.statements {
				result := normaliser.Reply(normaliser.OK{})
				if slices.Contains(test.failed, index) {
					result = normaliser.Error{Code: 1064, State: "42000", Message: "rejected"}
				}
				statements = append(statements, execute(t, state, statement, result))
			}
			assert.Equal(t, test.expected, statements, assert.Exclude[Option[session.Context]](), assert.Exclude[Option[session.UnknownSetting]](),
				assert.Exclude[Option[normaliser.Rows]]())
		})
	}
}

// A statement's transaction runs with the characteristics that START TRANSACTION gives it, else those that
// SET TRANSACTION gives the next transaction, else the session's.
func TestStatementsRunWithTheirTransactionsCharacteristics(t *testing.T) {
	readOnly := session.Characteristics{Isolation: session.RepeatableRead, ReadOnly: true}
	for name, test := range map[string]struct {
		statements []string
		expected   session.Characteristics
	}{
		"Fresh":           {expected: freshCharacteristics},
		"Session":         {statements: []string{"SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED"}, expected: session.Characteristics{Isolation: session.ReadCommitted}},
		"SessionVariable": {statements: []string{"SET transaction_isolation = 'SERIALIZABLE'", "SELECT id FROM orders"}, expected: session.Characteristics{Isolation: session.Serializable}},
		"NextTransaction": {
			statements: []string{"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY"},
			expected:   session.Characteristics{Isolation: session.Serializable, ReadOnly: true},
		},
		"UsedUpByAnAutocommittedStatement": {statements: []string{"SET TRANSACTION READ ONLY", "SELECT id FROM orders"}, expected: freshCharacteristics},
		"KeptByAStatementOnNoTable":        {statements: []string{"SET TRANSACTION READ ONLY", "SELECT NOW()"}, expected: readOnly},
		"NextTransactionVariable": {
			statements: []string{"SET @@transaction_isolation = 'SERIALIZABLE', @@transaction_read_only = 1"},
			expected:   session.Characteristics{Isolation: session.Serializable, ReadOnly: true},
		},
		"SessionReplacesNextTransactions": {
			statements: []string{"SET TRANSACTION READ ONLY", "SET SESSION TRANSACTION READ WRITE"},
			expected:   freshCharacteristics,
		},
		"StartTransaction": {
			statements: []string{"START TRANSACTION READ ONLY, WITH CONSISTENT SNAPSHOT"},
			expected:   session.Characteristics{Isolation: session.RepeatableRead, ReadOnly: true, ConsistentSnapshot: true},
		},
		"SnapshotIgnoredByOtherIsolation": {
			statements: []string{"SET TRANSACTION ISOLATION LEVEL READ COMMITTED", "START TRANSACTION WITH CONSISTENT SNAPSHOT"},
			expected:   session.Characteristics{Isolation: session.ReadCommitted},
		},
		"StartTransactionOverridesTheSession": {
			statements: []string{"SET SESSION TRANSACTION READ ONLY", "START TRANSACTION READ WRITE"},
			expected:   freshCharacteristics,
		},
		"BeginUsesTheNextTransactions": {
			statements: []string{"SET TRANSACTION ISOLATION LEVEL READ COMMITTED", "BEGIN"},
			expected:   session.Characteristics{Isolation: session.ReadCommitted},
		},
		"UsedUpByATransaction": {
			statements: []string{"SET TRANSACTION ISOLATION LEVEL READ COMMITTED", "BEGIN", "COMMIT"},
			expected:   freshCharacteristics,
		},
		"TransactionKeepsItsOwn": {
			statements: []string{"BEGIN", "SET SESSION TRANSACTION READ ONLY"},
			expected:   freshCharacteristics,
		},
		// Spring marks a transaction read-only, then turns autocommit off.
		"AutocommitOff": {
			statements: []string{"SET SESSION TRANSACTION READ ONLY", "SET autocommit = 0"},
			expected:   readOnly,
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}

			ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

			context, ok := ran.Context.Get()
			assert.True(t, ok)
			assert.Equal(t, test.expected, context.Characteristics)
			assert.Equal(t, None[session.UnknownSetting](), ran.Unknown)
		})
	}
}

func TestCharacteristicsTheSessionCannotEvaluateAreUnknown(t *testing.T) {
	for name, test := range map[string]struct {
		statement string
		expected  session.UnknownSetting
	}{
		"Value": {
			statement: "SET @@SESSION.transaction_isolation = UPPER('serializable')",
			expected:  session.UnknownSetting{Name: "transaction_isolation", Reason: "UPPER is not evaluated"},
		},
		"Autocommit": {
			statement: "SET autocommit = UPPER('on')",
			expected:  session.UnknownSetting{Name: "autocommit", Reason: "UPPER is not evaluated"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			execute(t, state, test.statement, normaliser.OK{})

			ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})

			assert.Equal(t, Some(test.expected), ran.Unknown)
		})
	}
}

// The server's status flags report its transaction state, which the session takes when they disagree.
func TestSessionsTakeTheServersTransactionState(t *testing.T) {
	const (
		inTransaction = mysql.SERVER_STATUS_IN_TRANS
		autocommit    = mysql.SERVER_STATUS_AUTOCOMMIT
		readOnly      = mysql.SERVER_STATUS_IN_TRANS_READONLY
	)
	first := Some(session.Transaction(1))
	for name, test := range map[string]struct {
		statements []string
		status     uint16
		agrees     bool
		// after is what the next statement on a table runs in.
		after Option[session.Transaction]
	}{
		"Fresh":                     {status: autocommit, agrees: true},
		"Begin":                     {statements: []string{"BEGIN"}, status: autocommit | inTransaction, agrees: true, after: first},
		"ReadOnly":                  {statements: []string{"START TRANSACTION READ ONLY"}, status: autocommit | inTransaction | readOnly, agrees: true, after: first},
		"ReadOnlyUnseen":            {statements: []string{"BEGIN"}, status: autocommit | inTransaction | readOnly, after: first},
		"StartedUnseen":             {statements: []string{"LOCK TABLES orders WRITE"}, status: autocommit | inTransaction, after: first},
		"CommittedUnseen":           {statements: []string{"BEGIN", "CREATE TABLE items (id INT)"}, status: autocommit},
		"AutocommitOffUnseen":       {statements: []string{"CALL set_up()"}, status: 0, after: first},
		"UnknownAutocommitIsLearnt": {statements: []string{"SET autocommit = UPPER('on')"}, status: autocommit, agrees: true},
	} {
		t.Run(name, func(t *testing.T) {
			state := session.New(serverDefaults(), utf8mb4GeneralCI, None[string]())
			for _, statement := range test.statements {
				execute(t, state, statement, normaliser.OK{})
			}

			assert.Equal(t, test.agrees, state.Agrees(test.status))

			ran := execute(t, state, "SELECT id FROM orders", normaliser.Rows{})
			assert.Equal(t, test.after, ran.Transaction)
			assert.Equal(t, None[session.UnknownSetting](), ran.Unknown)
		})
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
// Reads of the settings without a typed description here give them as text.
func serverDefaults() session.Defaults {
	read := session.Read{Session: map[string]Option[string]{
		"time_zone": Some("SYSTEM"), "foreign_key_checks": Some("ON"), "sql_safe_updates": Some("OFF"),
		"sql_select_limit": Some("18446744073709551615"), "optimizer_switch": Some("index_merge=on"),
		"sql_mode": Some("ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES,NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO," +
			"NO_ENGINE_SUBSTITUTION"),
		"character_set_server": Some("utf8mb4"), "collation_server": Some("utf8mb4_0900_ai_ci"),
		"default_collation_for_utf8mb4": Some("utf8mb4_0900_ai_ci"),
		"character_set_client":          Some("latin1"), "collation_connection": Some("latin1_swedish_ci"),
		"wait_timeout": Some("28800"), "autocommit": Some("ON"), "completion_type": Some("NO_CHAIN"),
		"transaction_isolation": Some("REPEATABLE-READ"), "transaction_read_only": Some("OFF"),
		"max_join_size": Some("18446744073709551615"), "sql_big_selects": Some("ON"), "group_concat_max_len": Some("1024"),
		"max_heap_table_size": Some("16777216"), "default_week_format": Some("0"),
	}, Global: map[string]Option[string]{
		"character_set_client": Some("utf8mb4"), "character_set_connection": Some("utf8mb4"),
		"character_set_results": Some("utf8mb4"), "collation_connection": Some("utf8mb4_0900_ai_ci"),
	}, Variables: map[string]session.Variable{
		"time_zone": textVariable("SYSTEM"), "foreign_key_checks": integerVariable("1", 1, 0),
		"sql_select_limit": integerVariable("18446744073709551615", 21, mysql.UNSIGNED_FLAG), "wait_timeout": integerVariable("28800", 8, mysql.UNSIGNED_FLAG),
		"timestamp":              {Column: normaliser.Column{Charset: 63, Length: 24, Type: mysql.MYSQL_TYPE_DOUBLE, Flags: mysql.BINARY_FLAG, Decimals: 6}, Value: Some("1700000000.000000")},
		"character_set_database": textVariable("utf8mb4"), "collation_database": textVariable("utf8mb4_0900_ai_ci"),
		"character_set_server": textVariable("utf8mb4"), "collation_server": textVariable("utf8mb4_0900_ai_ci"),
	}, Schemas: map[string]session.Schema{"shop": {CharacterSet: "latin1", Collation: "latin1_swedish_ci"}}, Collations: map[string]session.Collation{
		"utf8mb4_0900_ai_ci": {ID: 255, CharacterSet: "utf8mb4", Default: true, Width: 4},
		"utf8mb4_general_ci": {ID: utf8mb4GeneralCI, CharacterSet: "utf8mb4", Width: 4},
		"utf8mb4_bin":        {ID: 46, CharacterSet: "utf8mb4", Width: 4},
		"utf8mb3_general_ci": {ID: 33, CharacterSet: "utf8mb3", Default: true, Width: 3},
		"utf8mb3_bin":        {ID: 83, CharacterSet: "utf8mb3", Width: 3},
		"latin1_swedish_ci":  {ID: 8, CharacterSet: "latin1", Default: true, Width: 1},
		"latin1_bin":         {ID: 47, CharacterSet: "latin1", Width: 1},
		"ascii_general_ci":   {ID: 11, CharacterSet: "ascii", Default: true, Width: 1},
		"binary":             {ID: 63, CharacterSet: "binary", Default: true, Width: 1},
		"utf16_general_ci":   {ID: 54, CharacterSet: "utf16", Default: true, Width: 4},
	}}
	for _, name := range []string{
		"character_set_connection", "character_set_results", "interactive_timeout", "max_execution_time", "insert_id",
		"plugin_mode", "max_connections",
	} {
		read.Session[name] = Some("")
	}
	for name, value := range read.Session {
		if _, typed := read.Variables[name]; !typed {
			read.Variables[name] = textVariable(value.Default(""))
		}
	}
	return session.NewDefaults(read)
}

// textVariable is how a read of a text setting describes it to the proxy, whose results are utf8mb4_general_ci.
func textVariable(value string) session.Variable {
	return session.Variable{
		Column: normaliser.Column{Charset: utf8mb4GeneralCI, Length: 87380, Type: mysql.MYSQL_TYPE_VAR_STRING, Decimals: 31}, Value: Some(value),
	}
}

// integerVariable is how a read of an integer setting describes it.
func integerVariable(value string, length uint32, flags uint16) session.Variable {
	return session.Variable{
		Column: normaliser.Column{Charset: 63, Length: length, Type: mysql.MYSQL_TYPE_LONGLONG, Flags: flags | mysql.BINARY_FLAG},
		Value:  Some(value),
	}
}

// freshCharacteristics are what a transaction of a fresh session on the serverDefaults server runs with.
var freshCharacteristics = session.Characteristics{Isolation: session.RepeatableRead} //nolint:gochecknoglobals // A constant of a struct type.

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
		"max_join_size": session.Integer(18446744073709551615), "sql_big_selects": session.Flag(true),
		"group_concat_max_len": session.Integer(1024), "max_heap_table_size": session.Integer(16777216),
		"default_week_format": session.Integer(0),
	}
}
