package event

import "github.com/block/spectre/internal/model"

// selection is what rules select: one side's events of a type, in a direction.
type selection struct {
	Direction model.Direction
	Side      model.Side
	EventType string
}
