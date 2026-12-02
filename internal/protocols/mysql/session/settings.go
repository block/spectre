package session

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// Settings that the session keeps in step with others.
const (
	characterSetClient     = "character_set_client"
	characterSetConnection = "character_set_connection"
	characterSetResults    = "character_set_results"
	characterSetServer     = "character_set_server"
	collationConnection    = "collation_connection"
	collationServer        = "collation_server"
	sqlMode                = "sql_mode"
	maxJoinSize            = "max_join_size"
	sqlSelectLimit         = "sql_select_limit"
	sqlBigSelects          = "sql_big_selects"
)

// Combined SQL modes, which turn others on.
const (
	ansiMode        SQLMode = "ANSI"
	traditionalMode SQLMode = "TRADITIONAL"
)

// kind is the form of a setting's values, which decides the type of its SettingValue.
type kind int

const (
	// text keeps the string it was given.
	text kind = iota
	boolean
	integer
	enum
	characterSet
	collation
	modes
	timeZone
	locale
)

// setting is how the session follows one setting.
type setting struct {
	kind kind
	// values are an enum's values, as @@ reads them.
	values []string
	// nullable settings accept NULL.
	nullable bool
	// bounds are the values that an integer setting takes.
	bounds bounds
}

// bounds are the lowest and highest values of an integer setting, and the multiple that its values are rounded
// down to, if any. The server brings a value outside them within them, with a warning.
type bounds struct {
	lowest, highest, block uint64
}

// within returns the value that the server gives an integer setting: lowered to the highest, rounded down to
// the block, then raised to the lowest, in that order.
func (b bounds) within(value uint64) uint64 {
	value = min(value, b.highest)
	if b.block > 1 {
		value -= value % b.block
	}
	return max(value, b.lowest)
}

// integerSetting is an integer setting that takes values from lowest to highest.
func integerSetting(lowest, highest uint64) setting {
	return roundedSetting(lowest, highest, 1)
}

// roundedSetting is an integer setting that takes multiples of block from lowest to highest.
func roundedSetting(lowest, highest, block uint64) setting {
	return setting{kind: integer, bounds: bounds{lowest: lowest, highest: highest, block: block}}
}

// table is how the session follows each setting, from an audit of MySQL 8.4. It is built once and never
// changed, so sessions share it.
type table struct {
	// compared settings change what a statement does. Those missing are unknown when set, unless ignored.
	compared map[string]setting
	// transactional settings decide where transactions start and end, and what they run with.
	transactional map[string]setting
	// aliases are the names the parser gives transaction settings in SET TRANSACTION.
	aliases map[string]string
	// ignored settings change nothing a statement returns.
	ignored map[string]bool
	// volatile settings take their values from the statements run or the time, unless set, so reads of them are
	// not answered, and statements after a SET of one are unknown.
	volatile map[string]bool
	// handshake settings take the handshake collation's values, and DEFAULT gives them the global values.
	handshake []string
	// modes are the SQL modes in the order @@sql_mode lists them, and combined those that turn others on.
	modes    []SQLMode
	combined map[SQLMode][]SQLMode
}

func newTable() *table {
	return &table{
		compared: comparedSettings(),
		transactional: map[string]setting{
			autocommit:     {kind: boolean},
			completionType: {kind: enum, values: []string{"NO_CHAIN", "CHAIN", "RELEASE"}},
			transactionIsolation: {kind: enum, values: []string{
				string(ReadUncommitted), string(ReadCommitted), string(RepeatableRead), string(Serializable),
			}},
			transactionReadOnly: {kind: boolean},
		},
		aliases: map[string]string{
			"tx_isolation": transactionIsolation, "tx_read_only": transactionReadOnly, "tx_isolation_one_shot": transactionIsolation,
		},
		ignored: ignoredSettings(),
		volatile: map[string]bool{
			"error_count": true, "external_user": true, "gtid_executed": true, "gtid_owned": true, "identity": true,
			"insert_id": true, "last_insert_id": true, "proxy_user": true, "pseudo_thread_id": true, "rand_seed1": true,
			"rand_seed2": true, "statement_id": true, "timestamp": true, "warning_count": true,
		},
		handshake: []string{characterSetClient, characterSetConnection, characterSetResults, collationConnection},
		modes: []SQLMode{
			"REAL_AS_FLOAT", "PIPES_AS_CONCAT", "ANSI_QUOTES", "IGNORE_SPACE", "NOT_USED", "ONLY_FULL_GROUP_BY",
			"NO_UNSIGNED_SUBTRACTION", "NO_DIR_IN_CREATE", ansiMode, "NO_AUTO_VALUE_ON_ZERO", "NO_BACKSLASH_ESCAPES",
			"STRICT_TRANS_TABLES", "STRICT_ALL_TABLES", "NO_ZERO_IN_DATE", "NO_ZERO_DATE", "ALLOW_INVALID_DATES",
			"ERROR_FOR_DIVISION_BY_ZERO", traditionalMode, "HIGH_NOT_PRECEDENCE", "NO_ENGINE_SUBSTITUTION",
			"PAD_CHAR_TO_FULL_LENGTH", "TIME_TRUNCATE_FRACTIONAL",
		},
		combined: map[SQLMode][]SQLMode{
			ansiMode: {"REAL_AS_FLOAT", "PIPES_AS_CONCAT", "ANSI_QUOTES", "IGNORE_SPACE", "ONLY_FULL_GROUP_BY"},
			traditionalMode: {
				"STRICT_TRANS_TABLES", "STRICT_ALL_TABLES", "NO_ZERO_IN_DATE", "NO_ZERO_DATE", "ERROR_FOR_DIVISION_BY_ZERO",
				"NO_ENGINE_SUBSTITUTION",
			},
		},
	}
}

func comparedSettings() map[string]setting {
	storageEngines := []string{
		"InnoDB", "MyISAM", "MEMORY", "CSV", "ARCHIVE", "BLACKHOLE", "MRG_MYISAM", "FEDERATED", "PERFORMANCE_SCHEMA", "ndbcluster",
	}
	return map[string]setting{
		"auto_increment_increment":         integerSetting(1, 65535),
		"auto_increment_offset":            integerSetting(1, 65535),
		"block_encryption_mode":            {kind: enum, values: blockEncryptionModes()},
		"character_set_client":             {kind: characterSet},
		"character_set_connection":         {kind: characterSet},
		"character_set_results":            {kind: characterSet, nullable: true},
		"character_set_server":             {kind: characterSet},
		"collation_connection":             {kind: collation},
		"collation_server":                 {kind: collation},
		"cte_max_recursion_depth":          integerSetting(0, math.MaxUint32),
		"default_collation_for_utf8mb4":    {kind: collation},
		"default_storage_engine":           {kind: enum, values: storageEngines},
		"default_table_encryption":         {kind: boolean},
		"default_tmp_storage_engine":       {kind: enum, values: storageEngines},
		"default_week_format":              integerSetting(0, 7),
		"div_precision_increment":          integerSetting(0, 30),
		"explicit_defaults_for_timestamp":  {kind: boolean},
		"foreign_key_checks":               {kind: boolean},
		"generated_random_password_length": integerSetting(5, 255),
		"group_concat_max_len":             integerSetting(4, math.MaxUint64),
		"innodb_ft_enable_stopword":        {kind: boolean},
		"innodb_ft_user_stopword_table":    {kind: text, nullable: true},
		"lc_messages":                      {kind: locale},
		"lc_time_names":                    {kind: locale},
		"max_heap_table_size":              roundedSetting(16384, math.MaxUint64, 1024),
		"max_join_size":                    integerSetting(1, math.MaxUint64),
		"max_points_in_geometry":           integerSetting(3, 1048576),
		"max_sort_length":                  integerSetting(4, 8388608),
		"max_sp_recursion_depth":           integerSetting(0, 255),
		"old_alter_table":                  {kind: boolean},
		"parser_max_mem_size":              integerSetting(10000000, math.MaxUint64),
		"require_row_format":               {kind: boolean},
		"restrict_fk_on_non_standard_key":  {kind: boolean},
		"resultset_metadata":               {kind: enum, values: []string{"NONE", "FULL"}},
		"sql_auto_is_null":                 {kind: boolean},
		"sql_big_selects":                  {kind: boolean},
		"sql_mode":                         {kind: modes},
		"sql_notes":                        {kind: boolean},
		"sql_safe_updates":                 {kind: boolean},
		"sql_select_limit":                 integerSetting(0, math.MaxUint64),
		"sql_warnings":                     {kind: boolean},
		"time_zone":                        {kind: timeZone},
		"unique_checks":                    {kind: boolean},
		"updatable_views_with_limit":       {kind: enum, values: []string{"NO", "YES"}},
		"use_secondary_engine":             {kind: enum, values: []string{"OFF", "ON", "FORCED"}},
		"windowing_use_high_precision":     {kind: boolean},
	}
}

// ignoredSettings are the operational settings. Transaction settings are followed by the
// transaction model, not as settings.
func ignoredSettings() map[string]bool {
	return map[string]bool{
		// Operational: how the server plans, runs or times out a statement, and what SHOW and EXPLAIN print.
		"end_markers_in_json": true, "eq_range_index_dive_limit": true, "explain_format": true,
		"explain_json_format_version": true, "information_schema_stats_expiry": true, "innodb_lock_wait_timeout": true,
		"join_buffer_size": true, "keep_files_on_create": true, "lock_wait_timeout": true, "max_execution_time": true,
		"max_length_for_sort_data": true, "max_seeks_for_key": true, "myisam_stats_method": true,
		"optimizer_max_subgraph_pairs": true, "optimizer_prune_level": true, "optimizer_search_depth": true,
		"optimizer_switch": true, "print_identified_with_as_hex": true, "range_optimizer_max_mem_size": true,
		"rbr_exec_mode": true, "secondary_engine_cost_threshold": true, "show_create_table_skip_secondary_engine": true,
		"show_create_table_verbosity": true, "show_gipk_in_create_table_and_information_schema": true,
		"sort_buffer_size": true, "sql_quote_show_create": true, "terminology_use_previous": true,
		"big_tables": true, "innodb_ddl_buffer_size": true, "innodb_ddl_threads": true, "innodb_parallel_read_threads": true,
		"interactive_timeout": true, "long_query_time": true, "myisam_sort_buffer_size": true, "mysqlx_read_timeout": true,
		"mysqlx_wait_timeout": true, "mysqlx_write_timeout": true, "net_read_timeout": true, "net_retry_count": true,
		"net_write_timeout": true, "optimizer_trace": true, "optimizer_trace_features": true, "optimizer_trace_limit": true,
		"optimizer_trace_max_mem_size": true, "optimizer_trace_offset": true, "profiling": true, "profiling_history_size": true,
		"query_alloc_block_size": true, "query_prealloc_size": true, "range_alloc_block_size": true, "read_buffer_size": true,
		"read_rnd_buffer_size": true, "select_into_disk_sync": true, "session_track_gtids": true, "session_track_schema": true,
		"session_track_state_change": true, "session_track_system_variables": true, "session_track_transaction_info": true,
		"set_operations_buffer_size": true, "sql_buffer_result": true, "tmp_table_size": true,
		"transaction_alloc_block_size": true, "transaction_prealloc_size": true, "wait_timeout": true,
		// The database's collation follows the default database, which is part of every statement's key.
		"character_set_database": true, "collation_database": true,
		// Transaction settings that change neither where transactions start and end nor what they run with.
		"group_replication_consistency": true, "innodb_table_locks": true, "transaction_allow_batching": true,
	}
}

// comparedNames returns the names of the compared settings.
func (t *table) comparedNames() []string {
	return slices.Collect(maps.Keys(t.compared))
}

// followedNames returns the names of the settings that the session keeps the values of.
func (t *table) followedNames() []string {
	return append(t.comparedNames(), slices.Collect(maps.Keys(t.transactional))...)
}

// canonical returns the name of a setting that the parser may name otherwise.
func (t *table) canonical(name string) string {
	if canonical, ok := t.aliases[name]; ok {
		return canonical
	}
	return name
}

func (t *table) isTransactional(name string) bool {
	_, ok := t.transactional[name]
	return ok
}

// rule returns how the session follows a setting whose value it keeps.
func (t *table) rule(name string) (setting, bool) {
	if how, ok := t.compared[name]; ok {
		return how, true
	}
	how, ok := t.transactional[name]
	return how, ok
}

// handshakeSettings returns the settings that a handshake sets.
func (t *table) handshakeSettings() []string {
	return t.handshake
}

// listed reports whether the session keeps a setting's value.
func (t *table) listed(name string) (listed bool) {
	_, listed = t.rule(name)
	return listed
}

// followed reports whether the session follows a setting.
func (t *table) followed(name string) bool {
	return !t.ignored[name] && !t.volatile[name]
}

// isVolatile reports whether a setting's value depends on the statements run or the time, unless it is set.
func (t *table) isVolatile(name string) bool {
	return t.volatile[name]
}

// shown returns the value of a setting that SHOW VARIABLES lists as text. SHOW lists NULL as empty, and
// integers as digits, which a SET of the setting would reject.
func (t *table) shown(name string, value Option[string]) (SettingValue, error) {
	how, _ := t.rule(name)
	listed, present := value.Get()
	switch {
	case how.nullable && listed == "":
		return NullSetting{}, nil
	case !present:
		return t.setting(name, NullValue{})
	case how.kind == integer:
		number, err := strconv.ParseUint(listed, 10, 64)
		if err != nil {
			return nil, errors.Errorf("%s: the value is not an unsigned integer", name)
		}
		return t.setting(name, UnsignedValue(number))
	}
	return t.setting(name, settingText(listed))
}

// setting returns the value that a compared setting takes from an SQL value, as the server converts it.
// Errors never quote the value.
func (t *table) setting(name string, value Value) (SettingValue, error) {
	how, listed := t.rule(name)
	if !listed {
		return nil, errors.Errorf("%s is not a setting SPECTRE compares", name)
	}
	if _, null := value.(NullValue); null {
		if how.nullable {
			return NullSetting{}, nil
		}
		return nil, errors.Errorf("%s cannot be NULL", name)
	}
	converted, err := t.converted(how, value)
	if err != nil {
		return nil, errors.Wrap(err, name)
	}
	return converted, nil
}

func (t *table) converted(how setting, value Value) (SettingValue, error) {
	switch how.kind {
	case boolean:
		return flagOf(value)
	case integer:
		return integerOf(value, how.bounds)
	case text, enum, characterSet, collation, modes, timeZone, locale:
	}
	given, ok := value.(StringValue)
	if !ok {
		return nil, errors.New("the value is not a string")
	}
	name := given.Value
	if how.kind != text && strings.TrimSpace(name) != name {
		// The server rejects names with spaces around them.
		return nil, errors.New("the value has spaces around it")
	}
	switch how.kind {
	case enum:
		return enumOf(name, how.values)
	case characterSet:
		return Text(writtenCharacterSet(name)), nil
	case collation:
		return Text(writtenCollation(name)), nil
	case modes:
		return t.modesOf(name)
	case timeZone:
		return timeZoneOf(name)
	case locale:
		return localeOf(name)
	case text, boolean, integer:
	}
	return Text(given.Value), nil
}

func flagOf(value Value) (SettingValue, error) {
	switch value := value.(type) {
	case SignedValue:
		if value == 0 || value == 1 {
			return Flag(value == 1), nil
		}
	case UnsignedValue:
		if value == 0 || value == 1 {
			return Flag(value == 1), nil
		}
	case StringValue:
		// The server reads only the names of the two values from a string.
		switch strings.ToUpper(value.Value) {
		case "ON":
			return Flag(true), nil
		case "OFF":
			return Flag(false), nil
		}
	case NullValue, DecimalValue, DoubleValue:
	}
	return nil, errors.New("the value is not a boolean")
}

// integerOf rejects strings, as the server does, and brings the value within the setting's bounds.
func integerOf(value Value, limits bounds) (SettingValue, error) {
	switch value := value.(type) {
	case SignedValue:
		if value >= 0 {
			return Integer(limits.within(uint64(value))), nil
		}
	case UnsignedValue:
		return Integer(limits.within(uint64(value))), nil
	case StringValue, NullValue, DecimalValue, DoubleValue:
	}
	return nil, errors.New("the value is not an unsigned integer")
}

// blockEncryptionModes are the modes that block_encryption_mode accepts, as MySQL writes them.
func blockEncryptionModes() []string {
	modes := []string{}
	for _, size := range []string{"128", "192", "256"} {
		for _, mode := range []string{"ecb", "cbc", "cfb1", "cfb8", "cfb128", "ofb"} {
			modes = append(modes, "aes-"+size+"-"+mode)
		}
	}
	return modes
}

func enumOf(name string, values []string) (SettingValue, error) {
	for _, candidate := range values {
		if strings.EqualFold(candidate, name) {
			return Text(candidate), nil
		}
	}
	return nil, errors.New("the value is not one of the setting's names")
}

func writtenCharacterSet(name string) string {
	name = strings.ToLower(name)
	if name == "utf8" {
		return "utf8mb3"
	}
	return name
}

func writtenCollation(name string) string {
	name = strings.ToLower(name)
	if rest, ok := strings.CutPrefix(name, "utf8_"); ok {
		return "utf8mb3_" + rest
	}
	return name
}

func (t *table) modesOf(value string) (SettingValue, error) {
	set := map[SQLMode]bool{}
	for name := range strings.SplitSeq(value, ",") {
		if strings.TrimSpace(name) != name {
			return nil, errors.New("the value has spaces around a mode")
		}
		mode := SQLMode(strings.ToUpper(name))
		if mode == "" {
			continue
		}
		if !slices.Contains(t.modes, mode) || mode == "NOT_USED" {
			return nil, errors.New("the value names an unknown SQL mode")
		}
		set[mode] = true
		for _, implied := range t.combined[mode] {
			set[implied] = true
		}
	}
	listed := Modes{}
	for _, mode := range t.modes {
		if set[mode] {
			listed = append(listed, mode)
		}
	}
	return listed, nil
}

// lowestOffset and highestOffset are the limits, in minutes, of the offsets that the server accepts: -13:59 and +14:00.
const (
	lowestOffset  = -(13*60 + 59)
	highestOffset = 14 * 60
)

// timeZoneOf reads an offset, which may have one-digit hours and lies between the server's limits, SYSTEM, or
// the name of a zone.
func timeZoneOf(zone string) (SettingValue, error) {
	switch {
	case strings.EqualFold(zone, "SYSTEM"):
		return SystemTimeZone{}, nil
	case zone == "":
		return nil, errors.New("the value is not a time zone")
	case zone[0] != '+' && zone[0] != '-':
		return NamedTimeZone(zone), nil
	}
	hours, minutes, ok := strings.Cut(zone[1:], ":")
	hour, hourErr := strconv.Atoi(hours)
	minute, minuteErr := strconv.Atoi(minutes)
	if !ok || hourErr != nil || minuteErr != nil || len(hours) > 2 || len(minutes) != 2 || hour < 0 || minute < 0 || minute > 59 {
		return nil, errors.New("the value is not a time zone offset")
	}
	offset := hour*60 + minute
	if zone[0] == '-' {
		offset = -offset
	}
	if offset < lowestOffset || offset > highestOffset {
		return nil, errors.New("the time zone offset is beyond the server's limits")
	}
	return TimeZoneOffset{Minutes: offset}, nil
}

// localeOf writes a locale's language in lower case and its region in upper case, as MySQL names them.
func localeOf(value string) (SettingValue, error) {
	language, region, ok := strings.Cut(value, "_")
	if !ok || language == "" || region == "" {
		return nil, errors.New("the value is not a locale")
	}
	return Text(strings.ToLower(language) + "_" + strings.ToUpper(region)), nil
}
