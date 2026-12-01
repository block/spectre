package session

import (
	"strings"

	"github.com/alecthomas/errors"
)

// Collation is a collation that the server has.
type Collation struct {
	ID           uint16
	CharacterSet string
	// Default is whether a character set that names no collation takes it.
	Default bool
	// Width is the most bytes that a character of its character set takes.
	Width uint32
}

// CollationsQuery returns the statement whose rows are each collation's name, character set and ID, whether
// it is its character set's default, and the most bytes a character of the set takes.
func CollationsQuery() string {
	return "SELECT c.COLLATION_NAME, c.CHARACTER_SET_NAME, c.ID, c.IS_DEFAULT = 'Yes', s.MAXLEN " +
		"FROM information_schema.COLLATIONS c JOIN information_schema.CHARACTER_SETS s ON s.CHARACTER_SET_NAME = c.CHARACTER_SET_NAME"
}

// catalog is the character sets and collations that the server has. Names are as the server writes them.
type catalog struct {
	collations map[string]Collation
	named      map[uint16]string
	// defaults are each character set's default collation.
	defaults map[string]string
}

func newCatalog(collations map[string]Collation) catalog {
	read := catalog{collations: map[string]Collation{}, named: map[uint16]string{}, defaults: map[string]string{}}
	for name, collation := range collations {
		name = strings.ToLower(name)
		read.collations[name], read.named[collation.ID] = collation, name
		if collation.Default {
			read.defaults[collation.CharacterSet] = name
		}
	}
	return read
}

// collation returns a collation, if the server has it.
func (c catalog) collation(name string) (Collation, bool) {
	collation, ok := c.collations[name]
	return collation, ok
}

// collationNamed returns the name and collation that an ID names, if the server has it.
func (c catalog) collationNamed(id uint16) (string, Collation, bool) {
	name, ok := c.named[id]
	return name, c.collations[name], ok
}

// characterSetCollation returns a character set's default collation, which ignores default_collation_for_utf8mb4,
// if the server has the character set.
func (c catalog) characterSetCollation(characterSet string) (string, bool) {
	collation, ok := c.defaults[characterSet]
	return collation, ok
}

// text returns how a column of text in a collation describes it.
func (c catalog) text(name string) (textCollation, error) {
	collation, ok := c.collations[name]
	if !ok {
		return textCollation{}, errors.New("the collation is unknown")
	}
	binary := name == binaryCharacterSet || strings.HasSuffix(name, "_bin")
	return textCollation{id: collation.ID, width: collation.Width, binary: binary}, nil
}

// isWide reports whether a character set encodes ASCII in more than one byte, so answers cannot be given in it
// and the server rejects it as the client's.
func isWide(characterSet string) bool {
	switch characterSet {
	case "ucs2", "utf16", "utf16le", "utf32":
		return true
	}
	return false
}
