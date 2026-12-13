package normaliser_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
	"github.com/pingcap/tidb/pkg/parser/mysql"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

func TestStatementsParseIntoAQueryEach(t *testing.T) {
	for _, test := range []struct {
		name     string
		sql      string
		texts    []string
		restored []string
	}{
		{name: "One", sql: "SELECT 1", texts: []string{"SELECT 1"}, restored: []string{"SELECT 1"}},
		{name: "Several", sql: "SELECT 1; USE shop", texts: []string{"SELECT 1", "USE shop"}, restored: []string{"SELECT 1", "USE `shop`"}},
		{
			name: "Comments", sql: "/* srid_x */ SELECT 1;\n-- next\nBEGIN /* tail */",
			texts:    []string{"/* srid_x */ SELECT 1", "-- next\nBEGIN /* tail */"},
			restored: []string{"SELECT 1", "START TRANSACTION"},
		},
		{name: "TrailingSemicolon", sql: "SELECT 1;", texts: []string{"SELECT 1"}, restored: []string{"SELECT 1"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			texts, statements := []string{}, []ast.StmtNode{}
			for _, command := range normaliser.NewParser().Parse(test.sql) {
				query, ok := command.(normaliser.Query)
				assert.True(t, ok)
				texts, statements = append(texts, query.SQL), append(statements, query.Statement)
			}
			assert.Equal(t, test.texts, texts)
			assert.Equal(t, test.restored, restored(t, statements))
		})
	}
}

// The SQL mode changes how quotes, backslashes, || and NOT read, as on the server.
func TestStatementsReadUnderTheirSQLMode(t *testing.T) {
	for name, test := range map[string]struct {
		sql      string
		mode     mysql.SQLMode
		restored string
	}{
		"DoubleQuotesAreStrings": {sql: `SELECT "label" FROM orders`, restored: "SELECT _UTF8MB4'label' FROM `orders`"},
		"AnsiQuotesAreNames":     {sql: `SELECT "label" FROM orders`, mode: mysql.ModeANSIQuotes, restored: "SELECT `label` FROM `orders`"},
		"PipesAreOr":             {sql: "SELECT a || b FROM orders", restored: "SELECT `a` OR `b` FROM `orders`"},
		"PipesAsConcat":          {sql: "SELECT a || b FROM orders", mode: mysql.ModePipesAsConcat, restored: "SELECT CONCAT(`a`, `b`) FROM `orders`"},
		"BackslashEscapes":       {sql: `SELECT 'a\'b'`, restored: "SELECT _UTF8MB4'a''b'"},
		"NoBackslashEscapes":     {sql: `SELECT 'a\'`, mode: mysql.ModeNoBackslashEscapes, restored: "SELECT _UTF8MB4'a\\'"},
		"NotBindsLoosely":        {sql: "SELECT NOT 1 BETWEEN -5 AND 5", restored: "SELECT NOT 1 BETWEEN -5 AND 5"},
		"HighNotPrecedence":      {sql: "SELECT NOT 1 BETWEEN -5 AND 5", mode: mysql.ModeHighNotPrecedence, restored: "SELECT !1 BETWEEN -5 AND 5"},
	} {
		t.Run(name, func(t *testing.T) {
			commands := normaliser.NewParser().ParseInMode(test.sql, test.mode)
			assert.Equal(t, 1, len(commands))
			query, ok := commands[0].(normaliser.Query)
			assert.True(t, ok, "%v", commands[0])
			assert.Equal(t, []string{test.restored}, restored(t, []ast.StmtNode{query.Statement}))
		})
	}
}

// While the SQL mode is unknown, a statement that reads differently under the default mode and under the
// strictest is ambiguous. Statements that read alike stay as the default mode reads them.
func TestStatementsAreAmbiguousWhenTheyReadDifferentlyWhileTheSQLModeIsUnknown(t *testing.T) {
	type read struct {
		text      string
		ambiguous bool
	}
	for name, test := range map[string]struct {
		sql      string
		expected []read
	}{
		"Alike":          {sql: "SELECT 1, 'a'", expected: []read{{text: "SELECT 1, 'a'"}}},
		"DoubleQuotes":   {sql: `SELECT "a"`, expected: []read{{text: `SELECT "a"`, ambiguous: true}}},
		"Pipes":          {sql: "SELECT a || b", expected: []read{{text: "SELECT a || b", ambiguous: true}}},
		"Not":            {sql: "SELECT NOT 1 BETWEEN -5 AND 5", expected: []read{{text: "SELECT NOT 1 BETWEEN -5 AND 5", ambiguous: true}}},
		"Backslashes":    {sql: `SELECT 'a\'b'`, expected: []read{{text: `SELECT 'a\'b'`, ambiguous: true}}},
		"OnlyTheOneThat": {sql: `SELECT 1; SELECT "a"; COMMIT`, expected: []read{{text: "SELECT 1"}, {text: `SELECT "a"`, ambiguous: true}, {text: "COMMIT"}}},
		"UnparsedInNone": {sql: "SELEKT 1", expected: []read{{text: "unparsed SELEKT 1"}}},
		"ReadsApart":     {sql: `SELECT "a"; SELEKT 2`, expected: []read{{text: `SELECT "a"`, ambiguous: true}, {text: "unparsed SELEKT 2"}}},
		"UnparsedInTheDefaultOnly": {
			// Only the strictest mode ends the string at its backslash, so it alone reads two statements.
			sql: `SELECT 'a\'; SELECT 'b'`, expected: []read{{text: `unparsed SELECT 'a\'; SELECT 'b'`}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			actual := []read{}
			for _, command := range normaliser.NewParser().ParseInMode(test.sql, normaliser.UnknownMode) {
				switch command := command.(type) {
				case normaliser.Query:
					actual = append(actual, read{text: command.SQL, ambiguous: command.Ambiguous})
				case normaliser.UnparsedQuery:
					actual = append(actual, read{text: "unparsed " + command.SQL})
				case normaliser.UseDatabase:
				}
			}
			assert.Equal(t, test.expected, actual)
		})
	}
}

// The statements after one that ran read again under the mode it set, from where it ended.
func TestRemainingStatementsReadUnderTheNewMode(t *testing.T) {
	const sql = "SET sql_mode = 'ANSI_QUOTES';\nSELECT \"label\" FROM orders; SELECT 'x' /* end */ "
	parser := normaliser.NewParser()
	commands := parser.Parse(sql)
	assert.Equal(t, 3, len(commands))

	texts, statements := []string{}, []ast.StmtNode{}
	for _, command := range parser.Remaining(sql, commands, 1, mysql.ModeANSIQuotes) {
		query, ok := command.(normaliser.Query)
		assert.True(t, ok)
		texts, statements = append(texts, query.SQL), append(statements, query.Statement)
	}
	assert.Equal(t, []string{`SELECT "label" FROM orders`, "SELECT 'x' /* end */"}, texts)
	assert.Equal(t, []string{"SELECT `label` FROM `orders`", "SELECT _UTF8MB4'x'"}, restored(t, statements))
	assert.Equal(t, []normaliser.Command(nil), parser.Remaining(sql, commands, 3, mysql.ModeANSIQuotes))
}

// MySQL runs the statements before one that does not parse, so they are read apart from it.
func TestStatementsBeforeOneThatDoesNotParseReadApart(t *testing.T) {
	for name, test := range map[string]struct {
		sql      string
		expected []string
	}{
		"Second":                 {sql: "SELECT 1; SELEKT 2", expected: []string{"SELECT 1", "unparsed SELEKT 2"}},
		"Third":                  {sql: "SELECT 1; SELECT 2;SELEKT 3", expected: []string{"SELECT 1", "SELECT 2", "unparsed SELEKT 3"}},
		"SeparatorInAString":     {sql: "SELECT 'a;b'; SELEKT", expected: []string{"SELECT 'a;b'", "unparsed SELEKT"}},
		"SeparatorInAComment":    {sql: "SELECT 1 /* ; */; SELEKT", expected: []string{"SELECT 1 /* ; */", "unparsed SELEKT"}},
		"SeparatorInLineComment": {sql: "SELECT 1 -- ;\n+ 2; SELEKT", expected: []string{"SELECT 1 -- ;\n+ 2", "unparsed SELEKT"}},
		"SeparatorInQuotedName":  {sql: "SELECT 1 AS `a;b`; SELEKT", expected: []string{"SELECT 1 AS `a;b`", "unparsed SELEKT"}},
		"SeparatorInHashComment": {sql: "SELECT 1 # ;\n+ 2; SELEKT", expected: []string{"SELECT 1 # ;\n+ 2", "unparsed SELEKT"}},
		"FailingBetweenOthers":   {sql: "SELECT 1; SELEKT 2; SELECT 3", expected: []string{"SELECT 1", "unparsed SELEKT 2; SELECT 3"}},
		"First":                  {sql: "SELEKT 1; SELECT 2", expected: []string{"unparsed SELEKT 1; SELECT 2"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, commandTexts(normaliser.NewParser().Parse(test.sql)))
		})
	}
}

// A script of many statements is read in one pass over its text, whatever it ends with.
func TestManyStatementsBeforeOneThatDoesNotParseReadApart(t *testing.T) {
	const count = 5000
	commands := normaliser.NewParser().Parse(strings.Repeat("SELECT 1;\n", count) + "SELEKT 1; SELECT 2")
	assert.Equal(t, count+1, len(commands))
	assert.Equal(t, "unparsed SELEKT 1; SELECT 2", commandTexts(commands)[count])
}

func TestFragmentsSplitTextByWhatMySQLReadsItAs(t *testing.T) {
	type fragments = []normaliser.Fragment
	for name, test := range map[string]struct {
		sql      string
		mode     mysql.SQLMode
		expected fragments
	}{
		"Code": {sql: "SELECT 1", expected: fragments{{Kind: normaliser.Code, Text: "SELECT 1"}}},
		"StringsAndNames": {
			sql: "a 'b;' \"c\" `d`", expected: fragments{
				{Kind: normaliser.Code, Text: "a "}, {Kind: normaliser.Quoted, Text: "'b;'"}, {Kind: normaliser.Code, Text: " "},
				{Kind: normaliser.Quoted, Text: `"c"`}, {Kind: normaliser.Code, Text: " "}, {Kind: normaliser.Quoted, Text: "`d`"},
			},
		},
		"EscapedQuote": {sql: `'a\'b'`, expected: fragments{{Kind: normaliser.Quoted, Text: `'a\'b'`}}},
		"NoBackslashEscapes": {
			sql: `'a\'b'`, mode: mysql.ModeNoBackslashEscapes,
			expected: fragments{{Kind: normaliser.Quoted, Text: `'a\'`}, {Kind: normaliser.Code, Text: "b"}, {Kind: normaliser.Quoted, Text: "'"}},
		},
		"AnsiQuotes": {
			sql: `"a\"b"`, mode: mysql.ModeANSIQuotes,
			expected: fragments{{Kind: normaliser.Quoted, Text: `"a\"`}, {Kind: normaliser.Code, Text: "b"}, {Kind: normaliser.Quoted, Text: `"`}},
		},
		"DoubledQuote": {sql: "'a''b'", expected: fragments{{Kind: normaliser.Quoted, Text: "'a''b'"}}},
		"LineComments": {
			sql: "1 # a\n2 -- b\n3 --c", expected: fragments{
				{Kind: normaliser.Code, Text: "1 "}, {Kind: normaliser.PlainComment, Text: "# a"}, {Kind: normaliser.Code, Text: "\n2 "},
				{Kind: normaliser.PlainComment, Text: "-- b"}, {Kind: normaliser.Code, Text: "\n3 --c"},
			},
		},
		"BlockComments": {
			sql: "/* a */ /*! b */ /*+ c */ /* d", expected: fragments{
				{Kind: normaliser.PlainComment, Text: "/* a */"}, {Kind: normaliser.Code, Text: " "},
				{Kind: normaliser.ExecutableComment, Text: "/*! b */"}, {Kind: normaliser.Code, Text: " "},
				{Kind: normaliser.HintComment, Text: "/*+ c */"}, {Kind: normaliser.Code, Text: " "},
				{Kind: normaliser.PlainComment, Text: "/* d"},
			},
		},
		"QuoteInComment": {
			sql: "/* ' */ 1", expected: fragments{{Kind: normaliser.PlainComment, Text: "/* ' */"}, {Kind: normaliser.Code, Text: " 1"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, normaliser.Fragments(test.sql, test.mode))
		})
	}
}

// A hint that the parser leaves out of a statement's tree stays part of the statement, as MySQL may follow
// it. Statements whose trees hold every hint have none.
func TestStatementsKeepHintsThatTheParserLeavesOut(t *testing.T) {
	type read struct {
		text  string
		hints []string
	}
	for name, test := range map[string]struct {
		sql      string
		mode     mysql.SQLMode
		expected []read
	}{
		"Unknown": {
			sql:      "SELECT /*+ NO_INDEX(orders) */ id FROM orders",
			expected: []read{{text: "SELECT /*+ NO_INDEX(orders) */ id FROM orders", hints: []string{"/*+ NO_INDEX(orders) */"}}},
		},
		"Malformed": {
			sql:      "SELECT /*+ MAX_EXECUTION_TIME(1.5) */ id FROM orders",
			expected: []read{{text: "SELECT /*+ MAX_EXECUTION_TIME(1.5) */ id FROM orders", hints: []string{"/*+ MAX_EXECUTION_TIME(1.5) */"}}},
		},
		"Spacing": {
			sql:      "SELECT /*+\n  INDEX(orders   by_user)\t*/ 1",
			expected: []read{{text: "SELECT /*+\n  INDEX(orders   by_user)\t*/ 1", hints: []string{"/*+ INDEX(orders by_user) */"}}},
		},
		"SpacingInStrings": {
			sql:      "SELECT /*+ NO_INDEX(t   'a  b') */ 1",
			expected: []read{{text: "SELECT /*+ NO_INDEX(t   'a  b') */ 1", hints: []string{"/*+ NO_INDEX(t 'a  b') */"}}},
		},
		"SeveralHints": {
			sql:      "SELECT /*+ NO_ICP(t) */ /* x */ /*+ BKA(t) */ 1",
			expected: []read{{text: "SELECT /*+ NO_ICP(t) */ /* x */ /*+ BKA(t) */ 1", hints: []string{"/*+ NO_ICP(t) */", "/*+ BKA(t) */"}}},
		},
		"OnlyTheStatementsWithHints": {
			sql: "SELECT 1; SELECT /*+ NO_INDEX(t) */ 2; COMMIT",
			expected: []read{
				{text: "SELECT 1"}, {text: "SELECT /*+ NO_INDEX(t) */ 2", hints: []string{"/*+ NO_INDEX(t) */"}}, {text: "COMMIT"},
			},
		},
		"HintLookalikeInAString": {sql: "SELECT '/*+ x */', /*+ NO_INDEX(t) */ 1", expected: []read{
			{text: "SELECT '/*+ x */', /*+ NO_INDEX(t) */ 1", hints: []string{"/*+ NO_INDEX(t) */"}},
		}},
		"KnownHint": {
			sql: "SELECT /*+ MAX_EXECUTION_TIME(1000) */ 1", expected: []read{{text: "SELECT /*+ MAX_EXECUTION_TIME(1000) */ 1"}},
		},
		"NoHint": {sql: "SELECT /* x */ 1", expected: []read{{text: "SELECT /* x */ 1"}}},
		"AfterAStatementThatDoesNotParse": {
			sql: "SELECT /*+ NO_INDEX(t) */ 1; SELEKT 2", expected: []read{
				{text: "SELECT /*+ NO_INDEX(t) */ 1", hints: []string{"/*+ NO_INDEX(t) */"}}, {text: "unparsed SELEKT 2"},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			actual := []read{}
			for _, command := range normaliser.NewParser().ParseInMode(test.sql, test.mode) {
				switch command := command.(type) {
				case normaliser.Query:
					actual = append(actual, read{text: command.SQL, hints: command.Hints})
				case normaliser.UnparsedQuery:
					actual = append(actual, read{text: "unparsed " + command.SQL})
				case normaliser.UseDatabase:
				}
			}
			assert.Equal(t, test.expected, actual)
		})
	}
}

// A statement that sets the SQL mode lets those after it parse once read again.
func TestStatementsThatParseOnlyUnderTheNewModeReadAgain(t *testing.T) {
	const sql = `SET sql_mode = 'ANSI_QUOTES'; SELECT "id" FROM "orders"`
	parser := normaliser.NewParser()
	commands := parser.Parse(sql)
	assert.Equal(t, []string{"SET sql_mode = 'ANSI_QUOTES'", `unparsed SELECT "id" FROM "orders"`}, commandTexts(commands))
	assert.Equal(t, []string{`SELECT "id" FROM "orders"`}, commandTexts(parser.Remaining(sql, commands, 1, mysql.ModeANSIQuotes)))
}

// commandTexts returns each query's text, and each unparsed statement's after "unparsed ".
func commandTexts(commands []normaliser.Command) []string {
	texts := []string{}
	for _, command := range commands {
		switch command := command.(type) {
		case normaliser.Query:
			texts = append(texts, command.SQL)
		case normaliser.UnparsedQuery:
			texts = append(texts, "unparsed "+command.SQL)
		default:
			texts = append(texts, fmt.Sprintf("%T", command))
		}
	}
	return texts
}

func TestStatementsThatDoNotParseAreUnparsed(t *testing.T) {
	for _, test := range []struct {
		name   string
		sql    string
		reason string
	}{
		{name: "Syntax", sql: "SELEKT 1", reason: "line 1 column 6 near \"SELEKT 1\" "},
		{name: "Empty", sql: " ", reason: "no statement"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, []normaliser.Command{normaliser.UnparsedQuery{SQL: test.sql, Reason: test.reason}}, normaliser.NewParser().Parse(test.sql))
		})
	}
}

// A command's route is its statement's digest, without values, comments or quoting, so a selection by ID is routed as USE.
// A savepoint's name is the client's choice, so a statement that names one is routed by what it does.
func TestCommandsAreRoutedByTheirDigest(t *testing.T) {
	for name, test := range map[string]struct {
		command  normaliser.Command
		expected model.Route
	}{
		"Select":       {command: normaliser.NewParser().Parse("/* tag */ select id FROM orders WHERE id = 7")[0], expected: "select `id` from `orders` where `id` = ?"},
		"QuotedNames":  {command: normaliser.NewParser().Parse("SELECT `data` FROM `users`")[0], expected: "select `data` from `users`"},
		"KeywordNames": {command: normaliser.NewParser().Parse("SELECT data FROM users")[0], expected: "select `data` from `users`"},
		"Parenthesis":  {command: normaliser.NewParser().Parse("(SELECT 1)")[0], expected: "(select ?)"},
		"Use":          {command: normaliser.NewParser().Parse("use shop /* tag */")[0], expected: "use `shop`"},
		"SelectedByID": {command: normaliser.UseDatabase{Name: "shop"}, expected: "USE"},
		"Unparsed":     {command: normaliser.NewParser().Parse("SELEKT 1 /* tag */")[0], expected: "`selekt` ?"},
		"OnlyComment":  {command: normaliser.UnparsedQuery{SQL: "/* tag */"}, expected: "statement"},
		"Savepoint":    {command: normaliser.NewParser().Parse("SAVEPOINT sa_1")[0], expected: "SAVEPOINT"},
		"Release":      {command: normaliser.NewParser().Parse("RELEASE SAVEPOINT sa_1")[0], expected: "RELEASE SAVEPOINT"},
		"RollbackTo":   {command: normaliser.NewParser().Parse("ROLLBACK TO sa_1")[0], expected: "ROLLBACK TO SAVEPOINT"},
		"Rollback":     {command: normaliser.NewParser().Parse("ROLLBACK")[0], expected: "rollback"},
		"CountStar":    {command: normaliser.NewParser().Parse("SELECT COUNT(*) FROM t")[0], expected: "select count (*) from `t`"},
		"SelectList":   {command: normaliser.NewParser().Parse("SELECT 1, 2")[0], expected: "select ?, ?"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, normaliser.CommandRoute(test.command))
		})
	}
}

// A digest keeps one space between words, but none around dots, before commas or inside parentheses.
// Spaces and punctuation inside a quoted name are part of the name.
func TestDigestCompactsPunctuation(t *testing.T) {
	for name, test := range map[string]struct {
		sql      string
		expected string
	}{
		"QualifiedNames": {
			sql:      "SELECT u.id, u.name FROM users AS u WHERE u.id = 7",
			expected: "select `u`.`id`, `u`.`name` from `users` as `u` where `u`.`id` = ?",
		},
		"Functions": {sql: "SELECT MAX( t.id ), t.* FROM t", expected: "select max (`t`.`id`), `t`.* from `t`"},
		"Lists":     {sql: "SELECT id FROM t WHERE id IN (1, 2, 3)", expected: "select `id` from `t` where `id` in (...)"},
		"Nested":    {sql: "INSERT INTO t (a, b) VALUES ((1), 2)", expected: "insert into `t` (`a`, `b`) values ((?), ?)"},
		"QuotedNamesKeepTheirSpacing": {
			sql:      "SELECT `a . b`, `c , d`, `( e )` FROM `t`",
			expected: "select `a . b`, `c , d`, `( e )` from `t`",
		},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, normaliser.Digest(test.sql))
		})
	}
}

// Every value is ?, but count(*) and the JSON operators keep their text. Only values in parentheses
// fold into one ..., so a select list or LIMIT keeps one ? for each value.
func TestDigestReplacesValues(t *testing.T) {
	for name, test := range map[string]struct {
		sql      string
		expected string
	}{
		"CountStar":       {sql: "SELECT COUNT(*) FROM t", expected: "select count (*) from `t`"},
		"CountOne":        {sql: "SELECT COUNT(1), COUNT(2) FROM t", expected: "select count (*), count (?) from `t`"},
		"JSONOperators":   {sql: "SELECT doc->'$.a', doc->>'$.b' FROM t", expected: "select `doc` -> ?, `doc` ->> ? from `t`"},
		"JSONInAString":   {sql: "SELECT '->', doc->>'$.b' FROM t", expected: "select ?, `doc` ->> ? from `t`"},
		"SelectList":      {sql: "SELECT 1, 'a', NULL", expected: "select ?, ?, ?"},
		"Limit":           {sql: "SELECT id FROM t LIMIT 10, 20", expected: "select `id` from `t` limit ?, ?"},
		"Arguments":       {sql: "SELECT f(1, 'a b', ?)", expected: "select `f` (...)"},
		"Rows":            {sql: "INSERT INTO t (a, b) VALUES (1, 2), (3, 4)", expected: "insert into `t` (`a`, `b`) values (...)"},
		"Charsets":        {sql: "SELECT id FROM t WHERE c IN (_utf8mb4'a', _utf8mb4'b')", expected: "select `id` from `t` where `c` in (...)"},
		"OneValue":        {sql: "SELECT id FROM t WHERE id IN (1)", expected: "select `id` from `t` where `id` in (?)"},
		"Signs":           {sql: "SELECT a - 1, -2 FROM t WHERE b = -3", expected: "select `a` - ?, ? from `t` where `b` = ?"},
		"Positions":       {sql: "SELECT a FROM t GROUP BY (1, 2) ORDER BY 1 LIMIT 3", expected: "select `a` from `t` group by (1, 2) order by 1 limit ?"},
		"MarkersInValues": {sql: "SELECT 'a‹b› c', `n‹m`", expected: "select ?, `n‹m`"},
		"BacktickInAName": {
			// Normalize reduces the values, so the select list folds too. The name loses a space, as it always will.
			sql:      "SELECT `x`` , y`, doc->'$.a', 1, 2 FROM t WHERE c IN (1, 2)",
			expected: "select `x`, y`, `doc` -> ... from `t` where `c` in (...)",
		},
		"BacktickInANameInCode": {sql: "SELECT /*! `a``b`, */ 1, 2", expected: "select `a`b`, ..."},
		"BackticksInAString":    {sql: "SELECT 1, '``' /* `` */", expected: "select ?, ?"},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, test.expected, normaliser.Digest(test.sql))
		})
	}
}

func TestConcurrentStatementsKeepTheirOwnParts(t *testing.T) {
	parser := normaliser.NewParser()
	parsed := make([]ast.StmtNode, 64)
	var wait sync.WaitGroup
	for index := range parsed {
		wait.Go(func() {
			commands := parser.Parse(fmt.Sprintf("SELECT %d", index))
			assert.Equal(t, 1, len(commands))
			query, ok := commands[0].(normaliser.Query)
			assert.True(t, ok)
			parsed[index] = query.Statement
		})
	}
	wait.Wait()
	for index, statement := range parsed {
		assert.Equal(t, []string{fmt.Sprintf("SELECT %d", index)}, restored(t, []ast.StmtNode{statement}))
	}
}

// restored is each statement printed back from its parse tree.
func restored(t *testing.T, statements []ast.StmtNode) []string {
	t.Helper()
	texts := []string{}
	for _, statement := range statements {
		var text strings.Builder
		assert.NoError(t, statement.Restore(format.NewRestoreCtx(format.DefaultRestoreFlags, &text)))
		texts = append(texts, text.String())
	}
	return texts
}
