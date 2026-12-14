package normaliser

import (
	"strings"

	"github.com/alecthomas/errors"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
)

// digestFlags restore a tree as its digest: in lower case, with each value as ?, each list of values
// folded into (...), and without character set introducers or optimiser hints.
const digestFlags = format.RestoreKeyWordLowercase | format.RestoreNameLowercase | format.RestoreNameBackQuotes |
	format.RestoreSpacesAroundBinaryOperation | format.RestoreStringSingleQuotes | format.RestoreStringWithoutCharset |
	format.RestoreValuesAsMarkers | format.RestoreFoldValueLists | format.RestoreWithoutHints

// restored returns the text that a statement's tree restores to under flags.
func restored(statement ast.StmtNode, flags format.RestoreFlags) (string, error) {
	var text strings.Builder
	if err := statement.Restore(format.NewRestoreCtx(flags, &text)); err != nil {
		return "", errors.Wrap(err, "the statement cannot be restored")
	}
	return text.String(), nil
}
