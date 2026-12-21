package javascript

// TypeArguments says how compile reads a generic method's type arguments.
type TypeArguments int

const (
	// TypeArgumentsSchema name schema types, which compile passes at run time. It is the default.
	TypeArgumentsSchema TypeArguments = iota
	// TypeArgumentsBody are TypeArgumentsSchema, except that the first may also be Text, Bytes,
	// unknown, or a named union of object types.
	TypeArgumentsBody
	// TypeArgumentsRequest are TypeArgumentsSchema, except that the first may also be Text or Bytes.
	TypeArgumentsRequest
	// TypeArgumentsEveryBody and TypeArgumentsEveryRequest are TypeArgumentsBody and TypeArgumentsRequest
	// applied to every type argument, not only the first.
	TypeArgumentsEveryBody
	TypeArgumentsEveryRequest
	// TypeArgumentsCheckOnly only check scripts, and are not passed at run time.
	TypeArgumentsCheckOnly
)

// TextTypeName, BytesTypeName, and UnknownTypeName are the type names compile passes in place
// of the spectre Text and Bytes types and unknown. Schema type names never collide, as they contain a module name.
const (
	TextTypeName    = "spectre.Text"
	BytesTypeName   = "spectre.Bytes"
	UnknownTypeName = "unknown"
)
