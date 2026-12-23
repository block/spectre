package scripted

import . "github.com/alecthomas/types/optional"

// Selector selects Redis commands and holds their declared reply conversion policy.
type Selector struct {
	Pattern    string
	Conversion Option[Conversion]
}
