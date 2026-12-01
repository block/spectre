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
		"UnknownHint": {
			sql: "SELECT 1; SELECT /*+ NO_INDEX(t) */ 2", expected: []string{"SELECT 1", "unparsed SELECT /*+ NO_INDEX(t) */ 2"},
		},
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
		{name: "UnknownHint", sql: "SELECT /*+ NO_INDEX(orders) */ id FROM orders", reason: "the parser leaves out an optimiser hint"},
		{name: "MalformedHint", sql: "SELECT /*+ MAX_EXECUTION_TIME(1.5) */ id FROM orders", reason: "the parser leaves out an optimiser hint"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, []normaliser.Command{normaliser.UnparsedQuery{SQL: test.sql, Reason: test.reason}}, normaliser.NewParser().Parse(test.sql))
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
