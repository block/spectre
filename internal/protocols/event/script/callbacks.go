package script

import "github.com/block/spectre/internal/comparison/rules"

// TranslateFunction is the kind of the functions that payload declares.
const TranslateFunction rules.Kind = "translate"

// Callbacks are the rules' functions in one evaluator's runtime, so they are confined to its
// caller. The zero value stands for an evaluator that was not built with the event binding.
type Callbacks struct {
	Ingress rules.Callbacks
	Egress  rules.Callbacks
}
