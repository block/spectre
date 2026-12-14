package session

import (
	"strconv"
	"strings"
	"unicode/utf8"

	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

const (
	binaryCollation    = 63
	binaryCharacterSet = "binary"
	// textDecimals is what MySQL gives as the decimals of a text column.
	textDecimals = 31
	// settingsCollation is the collation that settings hold their text in.
	settingsCollation = "utf8mb3_general_ci"
	// The database's character set and collation, which follow the default database.
	databaseCharacterSet = "character_set_database"
	databaseCollation    = "collation_database"
	errorUnknownSetting  = 1193
)

// textCollation is a collation's ID, the most bytes that a character of its character set takes, and whether
// it compares bytes, which MySQL flags on constants' columns.
type textCollation struct {
	id     uint16
	width  uint32
	binary bool
}

// textColumns are how a connection's results describe text: in the character set of the results, or, while
// character_set_results is NULL, in the text's own. Settings hold their text in settings.
type textColumns struct {
	results    Option[textCollation]
	connection textCollation
	settings   textCollation
}

func newTextColumns(connection, settings textCollation, results Option[textCollation]) textColumns {
	return textColumns{results: results, connection: connection, settings: settings}
}

// constant returns the collation and length of a string constant's column. Constants are in the connection's
// collation.
func (t textColumns) constant(characters uint32) (collation uint16, length uint32, flags uint16) {
	encoded := t.results.Default(t.connection)
	flags = mysql.NOT_NULL_FLAG
	if encoded.binary {
		flags |= mysql.BINARY_FLAG
	}
	return encoded.id, characters * encoded.width, flags
}

// setting returns the collation and length of a text setting's column, whose values take up to characters.
func (t textColumns) setting(characters uint32) (collation uint16, length uint32) {
	encoded := t.results.Default(t.settings)
	return encoded.id, characters * encoded.width
}

// answersConstant reports whether a settings read can answer a constant as the server describes it: an
// integer, a plain ASCII string or NULL. ASCII reads the same in every character set the results may be in.
func answersConstant(constant *test_driver.ValueExpr) bool {
	switch constant.Kind() {
	case test_driver.KindNull, test_driver.KindInt64:
		return true
	case test_driver.KindString:
		// A character set introducer, such as _latin1, changes the constant's collation.
		return constant.Type.GetFlag()&parsermysql.UnderScoreCharsetFlag == 0 && isASCII(constant.GetString())
	}
	return false
}

// longestColumnName is the most bytes of a column name that the server keeps.
const longestColumnName = 256

// answersText reports whether an answer can give a column's name and value as the server does. Only ASCII
// reads the same in every character set the results may be in, and the server shortens long names.
func answersText(name string, value Option[string]) (reason string, answers bool) {
	text, _ := value.Get()
	switch {
	case !isASCII(name) || !isASCII(text):
		return "the column's name or value is not ASCII", false
	case len(name) > longestColumnName:
		return "the column's name is longer than the server keeps", false
	}
	return "", true
}

func isASCII(text string) bool {
	for index := range len(text) {
		if text[index] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// constantColumn returns the column and value of a constant that a settings read selects, as MySQL gives them.
func constantColumn(constant *test_driver.ValueExpr, text string, columns textColumns) (normaliser.Column, normaliser.Value) {
	switch constant.Kind() {
	case test_driver.KindNull:
		return normaliser.Column{
			Name: "NULL", Charset: binaryCollation, Type: mysql.MYSQL_TYPE_NULL, Flags: mysql.BINARY_FLAG,
		}, None[string]()
	case test_driver.KindInt64:
		// MySQL makes room for a sign, except for TRUE and FALSE.
		length := uint32(len(text)) + 1 //nolint:gosec // Statements are far shorter than 4GB.
		if strings.EqualFold(text, "TRUE") || strings.EqualFold(text, "FALSE") {
			length = 1
		}
		return normaliser.Column{
			Name: text, Charset: binaryCollation, Length: length, Type: mysql.MYSQL_TYPE_LONGLONG,
			Flags: mysql.NOT_NULL_FLAG | mysql.BINARY_FLAG,
		}, Some(strconv.FormatInt(constant.GetInt64(), 10))
	}
	value := constant.GetString()
	collation, length, flags := columns.constant(uint32(utf8.RuneCountInString(value))) //nolint:gosec // As above.
	// A string constant's column is named by its value.
	return normaliser.Column{
		Name: value, Charset: collation, Length: length, Type: mysql.MYSQL_TYPE_VAR_STRING, Flags: flags,
		Decimals: textDecimals,
	}, Some(value)
}

// fieldText returns the name that MySQL gives a field's column without an alias: the field as written, without
// the comments after it, read under the session's SQL mode.
func fieldText(field *ast.SelectField, mode parsermysql.SQLMode) string {
	text := field.Text()
	tokens, err := parser.Tokenize(text, mode)
	if err != nil {
		return text
	}
	last := len(tokens)
	for last > 0 && tokens[last-1].Kind == parser.TokenComment {
		last--
	}
	if last == 0 {
		return text
	}
	return text[:tokens[last-1].End]
}

// unknownSettingError is MySQL's error for a setting that it does not have.
func unknownSettingError(name string) normaliser.Error {
	return normaliser.Error{Code: errorUnknownSetting, State: "HY000", Message: "Unknown system variable '" + name + "'"}
}
