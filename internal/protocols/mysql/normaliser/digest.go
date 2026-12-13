package normaliser

import (
	"slices"
	"strings"

	"github.com/pingcap/tidb/pkg/parser"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"
)

// digestFlags restore a tree in lower case, with every name quoted and no character set introducers.
const digestFlags = format.RestoreKeyWordLowercase | format.RestoreNameLowercase | format.RestoreNameBackQuotes |
	format.RestoreSpacesAroundBinaryOperation | format.RestoreStringSingleQuotes | format.RestoreStringWithoutCharset

// digestOf restores a statement's tree with each value as ?, without hints. It changes the tree, so the
// tree must be the digest's own. Other statements, and trees that cannot be restored, digest from their text.
func digestOf(statement ast.StmtNode, sql string) string {
	if !holdsValuesAsExpressions(statement) {
		return unparsedDigest(sql)
	}
	statement.Accept(valueMasker{})
	text, err := restored(statement)
	if err != nil {
		return unparsedDigest(sql)
	}
	return text
}

// unparsedDigest is the digest of a statement that has no tree: its words with each value as ?, as TiDB
// reads them, in lower case.
func unparsedDigest(sql string) string {
	return parser.Normalize(sql, "ON")
}

// holdsValuesAsExpressions reports whether every value of a statement is an expression that the digest
// masks. Others, such as SET PASSWORD, hold some as plain text that their tree restores.
func holdsValuesAsExpressions(statement ast.StmtNode) bool {
	switch statement := statement.(type) {
	case *ast.SelectStmt:
		return statement.SelectIntoOpt == nil
	case *ast.SetOprStmt, *ast.InsertStmt, *ast.UpdateStmt, *ast.DeleteStmt, *ast.SetStmt, *ast.UseStmt,
		*ast.BeginStmt, *ast.CommitStmt, *ast.RollbackStmt:
		return true
	}
	return false
}

func restored(node ast.Node) (string, error) {
	var text strings.Builder
	err := node.Restore(format.NewRestoreCtx(digestFlags, &text))
	return text.String(), err //nolint:wrapcheck // Callers only check that restoring failed.
}

// valueMasker replaces each value with ?, folds repeated items of IN lists and VALUES rows, so their
// length does not matter, and drops optimiser hints.
type valueMasker struct{}

func (valueMasker) Enter(node ast.Node) (ast.Node, bool) {
	// The parser reads count(*) as count(1), which is no value.
	return node, isCountStar(node)
}

func (valueMasker) Leave(node ast.Node) (ast.Node, bool) {
	switch node := node.(type) {
	case *test_driver.ValueExpr:
		return &test_driver.ParamMarkerExpr{}, true
	case *ast.UnaryOperationExpr:
		if isSignedValue(node) {
			return node.V, true
		}
	case *ast.PatternInExpr:
		node.List = slices.CompactFunc(node.List, sameDigest)
	case *ast.InsertStmt:
		node.Lists = slices.CompactFunc(node.Lists, sameRowDigest)
	}
	dropHints(node)
	return node, true
}

func dropHints(node ast.Node) {
	switch node := node.(type) {
	case *ast.SelectStmt:
		node.TableHints = nil
	case *ast.InsertStmt:
		node.TableHints = nil
	case *ast.UpdateStmt:
		node.TableHints = nil
	case *ast.DeleteStmt:
		node.TableHints = nil
	}
}

func isCountStar(node ast.Node) bool {
	count, ok := node.(*ast.AggregateFuncExpr)
	if !ok || count.Distinct {
		return false
	}
	if !strings.EqualFold(count.F, ast.AggFuncCount) || len(count.Args) != 1 {
		return false
	}
	one, ok := count.Args[0].(*test_driver.ValueExpr)
	return ok && one.GetValue() == int64(1)
}

// isSignedValue reports whether a sign comes before a value, such as -1, so both are one value.
func isSignedValue(sign *ast.UnaryOperationExpr) bool {
	_, value := sign.V.(*test_driver.ParamMarkerExpr)
	return value && (sign.Op == opcode.Minus || sign.Op == opcode.Plus)
}

// sameDigest reports whether two expressions restore alike. One that cannot be restored is like no other.
func sameDigest(first, second ast.ExprNode) bool {
	firstText, err := restored(first)
	if err != nil {
		return false
	}
	secondText, err := restored(second)
	return err == nil && firstText == secondText
}

func sameRowDigest(first, second []ast.ExprNode) bool {
	return sameDigest(&ast.RowExpr{Values: first}, &ast.RowExpr{Values: second})
}
