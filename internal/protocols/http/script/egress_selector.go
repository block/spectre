package script

import (
	"fmt"

	"github.com/alecthomas/errors"

	"github.com/block/spectre/internal/comparison/rules"
)

// EgressSelector selects a dependency's requests by a ServeMux pattern of the form
// "<METHOD> <host>/<path>".
type EgressSelector struct {
	Pattern string
}

// EgressRule is an egress rule. Rules apply in declaration order: a map rule passes its
// result on, and the first other rule that selects a request decides.
type EgressRule = rules.Rule[EgressSelector]

func newEgressSelector(pattern string) (EgressSelector, error) {
	if !hasForm(pattern, true) {
		return EgressSelector{}, errors.Errorf("pattern %q must have the form \"<METHOD> <host>/<path>\"", pattern)
	}
	return EgressSelector{Pattern: pattern}, nil
}

// String names the selector the way a script declares it.
func (s EgressSelector) String() string {
	return fmt.Sprintf("%s(%q)", Protocol, s.Pattern)
}
