package mysql

import (
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/pingcap/tidb/pkg/parser"
	parsermysql "github.com/pingcap/tidb/pkg/parser/mysql"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
)

// statementRequestID returns the request ID a command's comments carry, read under the connection's SQL mode,
// which its statements share as one client call. Errors never quote the value, as quarantine reasons leave the mirror.
func statementRequestID(sql string, mode parsermysql.SQLMode) (Option[engine.RequestID], error) {
	values := []string{}
	for _, comment := range comments(sql, mode) {
		values = append(values, commentRequestIDs(comment)...)
	}
	if len(values) == 0 {
		return None[engine.RequestID](), nil
	}
	for _, value := range values[1:] {
		if value != values[0] {
			return None[engine.RequestID](), errors.New("statement carries conflicting SPECTRE request IDs")
		}
	}
	id, err := typeid.Parse[engine.RequestID](values[0])
	if err != nil {
		return None[engine.RequestID](), errors.New("statement carries a malformed SPECTRE request ID")
	}
	return Some(id), nil
}

// comments returns the text of a statement's comments, as the parser reads them under mode, so a value never
// poses as a comment. Executable comments and optimiser hints are SQL, not comments.
func comments(sql string, mode parsermysql.SQLMode) []string {
	tokens, _ := parser.Tokenize(sql, mode) //nolint:errcheck // Comments after an unreadable token are not read.
	found := []string{}
	for _, token := range tokens {
		if token.Kind == parser.TokenComment {
			found = append(found, sql[token.Offset:token.End])
		}
	}
	return found
}

// commentRequestIDs returns the words of a comment that start with the request ID prefix, written
// alone, in a tag such as key=srid_…, or quoted as sqlcommenter quotes values.
func commentRequestIDs(comment string) []string {
	values := []string{}
	marker := engine.RequestID{}.Prefix() + "_"
	for rest := comment; ; {
		at := strings.Index(rest, marker)
		if at < 0 {
			return values
		}
		end := at + len(marker)
		for end < len(rest) && isWordByte(rest[end]) {
			end++
		}
		// A word that only contains the prefix, such as other_srid_…, is not one.
		if at == 0 || !isWordByte(rest[at-1]) {
			values = append(values, rest[at:end])
		}
		rest = rest[end:]
	}
}

func isWordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
