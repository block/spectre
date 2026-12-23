package command

import (
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/schema"
)

// PairingType is the payload type that egress pairs a Redis command or transaction by.
const PairingType schema.TypeRef = "spectre.redis.Pairing"

// Pairing is what egress pairs a command or a MULTI block by: exactly one of Command and Transaction.
type Pairing struct {
	Scope
	Command     Option[Command] `json:"command,omitzero"`
	Transaction []Command       `json:"transaction,omitzero"`
}

// Scope identifies the Redis dependency and database that commands reach.
type Scope struct {
	Socket string `json:"socket"`
	DB     int    `json:"db"`
}

// Pair identifies a command within this dependency and database.
func (s Scope) Pair(read Command) Pairing {
	return Pairing{Scope: s, Command: Some(read)}
}

// PairTransaction identifies the ordered commands of an atomic MULTI block within this scope.
func (s Scope) PairTransaction(reads []Command) Pairing {
	return Pairing{Scope: s, Transaction: reads}
}
