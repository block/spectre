package normaliser_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"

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
