package script

import "github.com/block/spectre/internal/schema"

// Translation is the script function that turns a run's payload, of type From, into what the
// candidate receives, of type To.
type Translation struct {
	From, To schema.TypeRef
	// Callback finds the function among an evaluator's translate functions.
	Callback int
}
