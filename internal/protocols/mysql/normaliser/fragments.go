package normaliser

import (
	"strings"

	"github.com/pingcap/tidb/pkg/parser/mysql"
)

// FragmentKind is what a run of a statement's text is.
type FragmentKind int

const (
	// Code is text outside strings, quoted names and comments.
	Code FragmentKind = iota
	// Quoted is a string or quoted name, with its quotes.
	Quoted
	// PlainComment is a comment that MySQL ignores. One that starts with # or -- ends before its line break.
	PlainComment
	// ExecutableComment is a /*! ... */ comment, whose text MySQL runs as SQL.
	ExecutableComment
	// HintComment is a /*+ ... */ comment, which holds optimiser hints.
	HintComment
)

// Fragment is a run of a statement's text of one kind.
type Fragment struct {
	Kind FragmentKind
	Text string
}

// Body returns the text of a PlainComment without its delimiters.
func (f Fragment) Body() string {
	switch {
	case strings.HasPrefix(f.Text, "#"):
		return f.Text[1:]
	case strings.HasPrefix(f.Text, "--"):
		return f.Text[2:]
	}
	return strings.TrimSuffix(strings.TrimPrefix(f.Text, "/*"), "*/")
}

// Fragments splits sql into runs of code, strings and quoted names, and comments, read as MySQL reads
// them under mode. They follow each other without gaps, so joined they are sql.
func Fragments(sql string, mode mysql.SQLMode) []Fragment {
	fragments := []Fragment{}
	codeStart := 0
	for at := 0; at < len(sql); {
		length, kind := fragmentAt(sql[at:], mode)
		if length == 0 {
			at++
			continue
		}
		if at > codeStart {
			fragments = append(fragments, Fragment{Kind: Code, Text: sql[codeStart:at]})
		}
		fragments = append(fragments, Fragment{Kind: kind, Text: sql[at : at+length]})
		at += length
		codeStart = at
	}
	if codeStart < len(sql) {
		fragments = append(fragments, Fragment{Kind: Code, Text: sql[codeStart:]})
	}
	return fragments
}

// fragmentAt returns the length and kind of the string, quoted name or comment that text starts with, or
// zero for text that is code.
func fragmentAt(text string, mode mysql.SQLMode) (length int, kind FragmentKind) {
	switch {
	case text[0] == '\'' || text[0] == '"' || text[0] == '`':
		return quotedLength(text, mode), Quoted
	case text[0] == '#':
		return 1 + lineLength(text[1:]), PlainComment
	case strings.HasPrefix(text, "--") && (len(text) == 2 || text[2] <= ' '):
		// MySQL reads -- as a comment only before a space or control character.
		return 2 + lineLength(text[2:]), PlainComment
	case strings.HasPrefix(text, "/*"):
		comment, _, closed := strings.Cut(text[2:], "*/")
		length = 2 + len(comment)
		if closed {
			length += 2
		}
		switch {
		case strings.HasPrefix(comment, "!"):
			return length, ExecutableComment
		case strings.HasPrefix(comment, "+"):
			return length, HintComment
		}
		return length, PlainComment
	}
	return 0, Code
}

// lineLength returns the length of text up to its first line break.
func lineLength(text string) int {
	if end := strings.IndexByte(text, '\n'); end >= 0 {
		return end
	}
	return len(text)
}

// quotedLength returns the length of the string or quoted name that text starts with, as MySQL reads it
// under mode. A backslash escapes only in strings, and not under NO_BACKSLASH_ESCAPES.
func quotedLength(text string, mode mysql.SQLMode) int {
	quote := text[0]
	escapes := !mode.HasNoBackslashEscapesMode() && (quote == '\'' || quote == '"' && !mode.HasANSIQuotesMode())
	for at := 1; at < len(text); at++ {
		switch {
		case text[at] == '\\' && escapes:
			at++
		case text[at] == quote && at+1 < len(text) && text[at+1] == quote:
			at++
		case text[at] == quote:
			return at + 1
		}
	}
	return len(text)
}

// separatorEnds returns where each statement separator in sql ends, which is after its semicolon.
// A semicolon in a string, quoted name or comment separates nothing.
func separatorEnds(sql string, mode mysql.SQLMode) []int {
	ends := []int{}
	offset := 0
	for _, fragment := range Fragments(sql, mode) {
		if fragment.Kind == Code {
			for at, char := range []byte(fragment.Text) {
				if char == ';' {
					ends = append(ends, offset+at+1)
				}
			}
		}
		offset += len(fragment.Text)
	}
	return ends
}
