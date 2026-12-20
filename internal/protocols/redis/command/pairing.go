package command

import (
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/schema"
)

// PairingType is the payload type that egress pairs a Redis command or transaction by.
const PairingType schema.TypeRef = "spectre.redis.Pairing"

// Pairing is what egress pairs a command or a MULTI block by: exactly one of Command and Transaction.
type Pairing struct {
	// DB is the database the connection had selected.
	DB          int             `json:"db"`
	Command     Option[Command] `json:"command,omitzero"`
	Transaction []Command       `json:"transaction,omitzero"`
}
