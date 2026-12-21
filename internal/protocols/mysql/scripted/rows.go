package scripted

import (
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
)

// rowsCodec converts the rows of a statement's reply to and from the arrays that scripts see.
func rowsCodec() rules.Codec[[]Row] {
	return rules.Codec[[]Row]{
		Value: func(scope *javascript.Scope, rows []Row) (sobek.Value, error) {
			return rowsValue(scope.Runtime(), rows), nil
		},
		Read: func(_ *javascript.Scope, value sobek.Value) ([]Row, error) { return readRows(value) },
	}
}
