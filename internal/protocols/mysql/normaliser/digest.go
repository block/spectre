package normaliser

import (
	"slices"
	"strings"

	"github.com/pingcap/tidb/pkg/parser"
)

// markValues makes Normalize write each value as ‹value› instead of ?, so SPECTRE reduces values itself.
// Normalize's own reduction turns count(*) into count(?) and a bare list of values into ....
const markValues = "MARKER"

const (
	valueStart = "‹"
	valueEnd   = "›"
	// markedNull is NULL as Normalize marks it: it reads NULL as a name, so it also quotes it.
	markedNull   = "`‹null›`"
	charsetToken = "(_charset)"
	foldedList   = "..."
)

// Digest returns a statement's text without its values, comments, optimiser hints or spacing, in lower case.
// Values in parentheses fold into one ..., so the length of an IN list or of VALUES rows does not matter.
func Digest(sql string) string {
	if hasBacktickInName(sql) {
		return digestWithTiDBValues(sql)
	}
	tokens := normalisedTokens(sql)
	restoreJSONOperators(tokens, sql)
	return joinTokens(newValueReducer().reduce(tokens))
}

// hasBacktickInName reports whether a quoted name in the statement's code holds a backtick, written doubled.
func hasBacktickInName(sql string) bool {
	for _, fragment := range Fragments(sql, 0) {
		switch fragment.Kind {
		case Quoted:
			if strings.HasPrefix(fragment.Text, "`") && strings.Contains(fragment.Text, "``") {
				return true
			}
		case ExecutableComment:
			if hasBacktickInName(strings.TrimSuffix(strings.TrimPrefix(fragment.Text, "/*!"), "*/")) {
				return true
			}
		case Code, PlainComment, HintComment:
		}
	}
	return false
}

// digestWithTiDBValues leaves values to Normalize, for statements that may hold a backtick in a name. Normalize
// writes it undoubled, so where the name ends is unknown, and marked values after it could stay in the digest.
func digestWithTiDBValues(sql string) string {
	tokens := strings.Split(parser.Normalize(sql, "ON"), " ")
	restoreJSONOperators(tokens, sql)
	return joinTokens(tokens)
}

// normalisedTokens splits Normalize's output, which has one space between tokens, into its tokens.
// Normalize writes nothing for a JSON operator, so each one is an empty token.
func normalisedTokens(sql string) []string {
	normalised := parser.Normalize(sql, markValues)
	if normalised == "" {
		return nil
	}
	tokens := []string{}
	start := 0
	for index := 0; index < len(normalised); {
		switch {
		case normalised[index] == ' ':
			tokens = append(tokens, normalised[start:index])
			index++
			start = index
		case normalised[index] == '`':
			index = endOfName(normalised, index+1)
		case strings.HasPrefix(normalised[index:], valueStart):
			index = endOfValue(normalised, index+len(valueStart))
		default:
			index++
		}
	}
	return append(tokens, normalised[start:])
}

// endOfName returns the index after the backtick that closes a quoted name. Normalize does not escape
// a backtick inside a name, so the next backtick closes it.
func endOfName(normalised string, from int) int {
	length := strings.IndexByte(normalised[from:], '`')
	if length < 0 {
		return len(normalised)
	}
	return from + length + 1
}

// endOfValue returns the index after the › that closes a marked value. Normalize doubles ‹ and › inside it.
func endOfValue(normalised string, from int) int {
	for index := from; index < len(normalised); {
		rest := normalised[index:]
		switch {
		case strings.HasPrefix(rest, valueStart+valueStart), strings.HasPrefix(rest, valueEnd+valueEnd):
			index += 2 * len(valueEnd)
		case strings.HasPrefix(rest, valueEnd):
			return index + len(valueEnd)
		default:
			index++
		}
	}
	return len(normalised)
}

// restoreJSONOperators fills the empty tokens with the statement's -> and ->> operators, in order.
// When the counts differ, which is which is unknown, so the tokens stay empty.
func restoreJSONOperators(tokens []string, sql string) {
	operators := jsonOperators(sql)
	empty := []int{}
	for index, token := range tokens {
		if token == "" {
			empty = append(empty, index)
		}
	}
	if len(operators) != len(empty) {
		return
	}
	for operator, index := range empty {
		tokens[index] = operators[operator]
	}
}

// jsonOperators returns the -> and ->> operators in the statement's code, in order.
func jsonOperators(sql string) []string {
	operators := []string{}
	for _, fragment := range Fragments(sql, 0) {
		if fragment.Kind != Code && fragment.Kind != ExecutableComment {
			continue
		}
		for rest := fragment.Text; ; {
			index := strings.Index(rest, "->")
			if index < 0 {
				break
			}
			operator := "->"
			if strings.HasPrefix(rest[index:], "->>") {
				operator = "->>"
			}
			operators = append(operators, operator)
			rest = rest[index+len(operator):]
		}
	}
	return operators
}

// valueReducer builds a digest's tokens, replacing each value with ? as TiDB does, except where noted.
type valueReducer struct {
	reduced []string
	// depth is how many parentheses are open, as only values in parentheses fold into one.
	depth int
}

func newValueReducer() *valueReducer {
	return &valueReducer{}
}

// reduce returns the tokens with their values reduced.
func (r *valueReducer) reduce(tokens []string) []string {
	for index, token := range tokens {
		next := ""
		if index+1 < len(tokens) {
			next = tokens[index+1]
		}
		r.add(token, next)
	}
	return r.reduced
}

func (r *valueReducer) add(token, next string) {
	if isValue(token) {
		r.addValue(markedLiteral(token), next)
		return
	}
	r.reduced = append(r.reduced, token)
	switch token {
	case "(":
		r.depth++
	case ")":
		r.depth--
	}
}

// addValue adds a value, given its literal text, which is empty for a placeholder or NULL.
func (r *valueReducer) addValue(literal, next string) {
	r.dropUnarySign(literal)
	switch {
	case r.isCountOne(literal, next):
		// The parse tree holds count(*) as count(1), and MySQL counts both alike.
		r.reduced = append(r.reduced, "*")
	case r.foldIntoList():
		r.reduced = append(r.reduced, foldedList)
	case r.isColumnPosition(literal):
		r.reduced = append(r.reduced, literal)
	default:
		r.reduced = append(r.reduced, "?")
	}
}

func (r *valueReducer) isCountOne(literal, next string) bool {
	return literal == "1" && next == ")" && r.endsWith("count", "(")
}

// dropUnarySign drops the sign before a number such as -1, so it is a value like any other.
func (r *valueReducer) dropUnarySign(literal string) {
	if !startsNumber(literal) || !r.endsWithSign() {
		return
	}
	count := len(r.reduced)
	if count == 1 || precedesUnarySign(r.reduced[count-2]) {
		r.reduced = r.reduced[:count-1]
	}
}

func (r *valueReducer) endsWithSign() bool {
	return r.endsWith("-") || r.endsWith("+")
}

func precedesUnarySign(token string) bool {
	switch token {
	case "(", ",", "+", "-", ">=", "is", "<=", "=", "<", ">", "select":
		return true
	}
	return false
}

// foldIntoList removes the value or list in parentheses before the next value, their separator, a comma
// or "), (", and the next value's character set, and reports whether there was one.
func (r *valueReducer) foldIntoList() bool {
	if r.depth == 0 {
		return false
	}
	end := r.beforeCharset(len(r.reduced))
	for _, separator := range [][]string{{","}, {")", ",", "("}} {
		if start, ok := r.listItemBefore(separator, end); ok {
			r.reduced = r.reduced[:r.beforeCharset(start)]
			return true
		}
	}
	return false
}

// beforeCharset returns index, moved back over a character set that comes just before it.
func (r *valueReducer) beforeCharset(index int) int {
	if index > 0 && r.reduced[index-1] == charsetToken {
		return index - 1
	}
	return index
}

// listItemBefore returns where the value or list starts that comes before separator, which ends at end.
func (r *valueReducer) listItemBefore(separator []string, end int) (start int, ok bool) {
	start = end - len(separator) - 1
	if start < 0 || !isReducedValue(r.reduced[start]) {
		return 0, false
	}
	return start, slices.Equal(r.reduced[start+1:end], separator)
}

// isColumnPosition reports whether a literal is a number in an ORDER BY or GROUP BY list, where it
// names a column.
func (r *valueReducer) isColumnPosition(literal string) bool {
	if !isDigits(literal) {
		return false
	}
	start := r.listStart()
	clause := r.reduced[max(start-2, 0):start]
	return slices.Equal(clause, []string{"order", "by"}) || slices.Equal(clause, []string{"group", "by"})
}

// listStart returns where the comma-separated list that the next item joins starts, including an
// opening parenthesis.
func (r *valueReducer) listStart() int {
	start := len(r.reduced)
	for start >= 2 && r.reduced[start-1] == "," {
		start -= 2
	}
	if start >= 1 && r.reduced[start-1] == "(" {
		start--
	}
	return start
}

func (r *valueReducer) endsWith(tokens ...string) bool {
	return len(r.reduced) >= len(tokens) && slices.Equal(r.reduced[len(r.reduced)-len(tokens):], tokens)
}

func isValue(token string) bool {
	return token == "?" || token == markedNull || strings.HasPrefix(token, valueStart)
}

func isReducedValue(token string) bool {
	return token == "?" || token == foldedList
}

// markedLiteral returns the text of a value Normalize marked, or "" for a placeholder or NULL.
func markedLiteral(token string) string {
	if !strings.HasPrefix(token, valueStart) {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(token, valueStart), valueEnd)
}

// startsNumber reports whether a literal is a number. A string that holds a number looks like one.
func startsNumber(literal string) bool {
	return literal != "" && (isDigits(literal[:1]) || literal[0] == '.')
}

func isDigits(literal string) bool {
	return literal != "" && strings.Trim(literal, "0123456789") == ""
}

// joinTokens puts one space between tokens, but none around dots, before commas or inside parentheses.
func joinTokens(tokens []string) string {
	var digest strings.Builder
	for index, token := range tokens {
		if index > 0 && !joinsWithoutSpace(tokens[index-1], token) {
			digest.WriteByte(' ')
		}
		digest.WriteString(token)
	}
	return digest.String()
}

func joinsWithoutSpace(previous, token string) bool {
	return previous == "." || previous == "(" || token == "." || token == "," || token == ")"
}
