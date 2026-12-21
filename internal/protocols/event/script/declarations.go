package script

import "github.com/block/spectre/internal/comparison/rules"

// Tolerance is a compare rule's tolerance, which event rules have none of.
type Tolerance = struct{}

// Declarations are what scripts declare through the event binding, in declaration order.
type Declarations struct {
	// Ingress are the rules of the runs that the reference handles, from ingress.event.
	Ingress rules.Declared[Selector, Tolerance]
	// Egress are the rules of the jobs that services trigger, from egress.event.
	Egress rules.Declared[Selector, Tolerance]
}
