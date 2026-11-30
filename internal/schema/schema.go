// Package schema models shared payloads as two trees: Type, a TypeScript-declared
// type, and Value, a JSON value that carries its Type.
package schema

import (
	"cmp"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
)

// Type is one TypeScript type expression in the supported subset.
//
//sumtype:decl
type Type interface {
	// String renders the type as TypeScript, naming referenced types as they are stored.
	String() string
	// Format renders the type as TypeScript, naming each referenced type with reference.
	Format(reference func(name TypeRef) string) string
	// Equal reports whether two types accept the same JSON. Literal union alias
	// names are ignored, but object types must have the same name.
	Equal(other Type) bool
	isType()
}

// StringType is a JSON string.
type StringType struct{}

// NumberType is a JSON number, or one of the strings in Literals, as in ProtoJSON's
// non-finite floats and open enums.
type NumberType struct {
	// Name is the alias the union was declared with, if any.
	Name Option[TypeRef]
	// Literals are the strings the number also accepts. Their order is not significant.
	Literals []string
}

// BigIntType is a JSON number that is an integer of any size, written bigint.
type BigIntType struct{}

// BooleanType is a JSON boolean.
type BooleanType struct{}

// EnumType is a union of string literals.
type EnumType struct {
	// Name is the alias the union was declared with, if any.
	Name Option[TypeRef]
	// Literals are the permitted strings. Their order is not significant.
	Literals []string
}

// UnknownType is any JSON value, written unknown.
type UnknownType struct{}

// NullableType is Type or null, written T | null. Type is never itself nullable.
type NullableType struct {
	Type Type
}

// ListType is an array, written T[].
type ListType struct {
	Element Type
}

// MapType is an object with arbitrary string keys, written Record<string, T>.
type MapType struct {
	Element Type
}

// TypeRef names an object type, e.g. "weather.service.GetWeatherRequest".
type TypeRef string

// ObjectType is a named object type. Fields point to other object types, so recursive
// types form cycles; compare them by name, and never mutate one a Schema holds.
type ObjectType struct {
	// Name is the declaring module's name followed by the type's namespace path.
	Name TypeRef
	// Fields are in declaration order.
	Fields []Field
}

// UnionType is a union of object types, which values tell apart by Discriminant: a required field
// that each member declares with string literals that no other member declares.
type UnionType struct {
	// Name is the alias the union was declared with, if any.
	Name Option[TypeRef]
	// Discriminant is set once every member's fields are read.
	Discriminant string
	// Members are ordered by name.
	Members []*ObjectType
}

// UnionMemberType is the type of a value in a union slot: the union, and the member the value
// matched. Only values have it, never declarations. Fields come from Member; equality from Union.
type UnionMemberType struct {
	Union  *UnionType
	Member *ObjectType
}

// Field is one member of an object type.
type Field struct {
	// Name is the JSON key.
	Name string
	// Optional means the key may be absent.
	Optional bool
	// Type is the member's type.
	Type Type
}

func (StringType) isType()            {}
func (NumberType) isType()            {}
func (BigIntType) isType()            {}
func (BooleanType) isType()           {}
func (EnumType) isType()              {}
func (UnknownType) isType()           {}
func (NullableType) isType()          {}
func (ListType) isType()              {}
func (MapType) isType()               {}
func (*ObjectType) isType()           {}
func (*UnionType) isType()            {}
func (UnionMemberType) isType()       {}
func (t StringType) String() string   { return t.Format(storedName) }
func (t NumberType) String() string   { return t.Format(storedName) }
func (t BigIntType) String() string   { return t.Format(storedName) }
func (t BooleanType) String() string  { return t.Format(storedName) }
func (t EnumType) String() string     { return t.Format(storedName) }
func (t UnknownType) String() string  { return t.Format(storedName) }
func (t NullableType) String() string { return t.Format(storedName) }
func (t ListType) String() string     { return t.Format(storedName) }
func (t MapType) String() string      { return t.Format(storedName) }
func (t *ObjectType) String() string  { return t.Format(storedName) }
func (t *UnionType) String() string   { return t.Format(storedName) }

// String renders the member as TypeScript, as its fields are what the value has.
func (t UnionMemberType) String() string { return t.Format(storedName) }

// Format renders the type as TypeScript.
func (StringType) Format(func(name TypeRef) string) string { return "string" }

// Format renders the type as TypeScript, naming it by its alias if it has one.
func (t NumberType) Format(reference func(name TypeRef) string) string {
	if name, ok := t.Name.Get(); ok {
		return reference(name)
	}
	return strings.Join(append([]string{"number"}, quoted(t.Literals)...), " | ")
}

// Format renders the type as TypeScript.
func (BigIntType) Format(func(name TypeRef) string) string { return "bigint" }

// Format renders the type as TypeScript.
func (BooleanType) Format(func(name TypeRef) string) string { return "boolean" }

// Format renders the type as TypeScript, naming it by its alias if it has one.
func (t EnumType) Format(reference func(name TypeRef) string) string {
	if name, ok := t.Name.Get(); ok {
		return reference(name)
	}
	return strings.Join(quoted(t.Literals), " | ")
}

// Format renders the type as TypeScript.
func (UnknownType) Format(func(name TypeRef) string) string { return "unknown" }

// Format renders the type as TypeScript.
func (t NullableType) Format(reference func(name TypeRef) string) string {
	return t.Type.Format(reference) + " | null"
}

// Format renders the type as TypeScript, parenthesising a union element.
func (t ListType) Format(reference func(name TypeRef) string) string {
	formatted := t.Element.Format(reference)
	if isUnion(t.Element) {
		formatted = "(" + formatted + ")"
	}
	return formatted + "[]"
}

// Format renders the type as TypeScript.
func (t MapType) Format(reference func(name TypeRef) string) string {
	return "Record<string, " + t.Element.Format(reference) + ">"
}

// Format renders the type as TypeScript, by name.
func (t *ObjectType) Format(reference func(name TypeRef) string) string {
	return reference(t.Name)
}

// Format renders the type as TypeScript, naming it by its alias if it has one.
func (t *UnionType) Format(reference func(name TypeRef) string) string {
	if name, ok := t.Name.Get(); ok {
		return reference(name)
	}
	members := make([]string, 0, len(t.Members))
	for _, member := range t.Members {
		members = append(members, reference(member.Name))
	}
	return strings.Join(members, " | ")
}

// Format renders the member as TypeScript, by name.
func (t UnionMemberType) Format(reference func(name TypeRef) string) string {
	return t.Member.Format(reference)
}

// Equal reports whether other is a member of an equal union. Values of different members of
// one union slot have equal types, so they are compared rather than rejected.
func (t UnionMemberType) Equal(other Type) bool {
	member, ok := other.(UnionMemberType)
	return ok && t.Union.Equal(member.Union)
}

// Equal reports whether other is also a string.
func (StringType) Equal(other Type) bool {
	_, ok := other.(StringType)
	return ok
}

// Equal reports whether other is a number accepting the same literals.
func (t NumberType) Equal(other Type) bool {
	number, ok := other.(NumberType)
	return ok && sameLiterals(t.Literals, number.Literals)
}

// Equal reports whether other is also a bigint.
func (BigIntType) Equal(other Type) bool {
	_, ok := other.(BigIntType)
	return ok
}

// Equal reports whether other is also a boolean.
func (BooleanType) Equal(other Type) bool {
	_, ok := other.(BooleanType)
	return ok
}

// Equal reports whether other is an enum of the same literals.
func (t EnumType) Equal(other Type) bool {
	enum, ok := other.(EnumType)
	return ok && sameLiterals(t.Literals, enum.Literals)
}

// Equal reports whether other is also unknown.
func (UnknownType) Equal(other Type) bool {
	_, ok := other.(UnknownType)
	return ok
}

// Equal reports whether other is the same type or null.
func (t NullableType) Equal(other Type) bool {
	nullable, ok := other.(NullableType)
	return ok && t.Type.Equal(nullable.Type)
}

// Equal reports whether other is a list of the same elements.
func (t ListType) Equal(other Type) bool {
	list, ok := other.(ListType)
	return ok && t.Element.Equal(list.Element)
}

// Equal reports whether other is a map of the same values.
func (t MapType) Equal(other Type) bool {
	mapped, ok := other.(MapType)
	return ok && t.Element.Equal(mapped.Element)
}

// Equal reports whether other is the object type of the same name.
func (t *ObjectType) Equal(other Type) bool {
	object, ok := other.(*ObjectType)
	return ok && t.Name == object.Name
}

// Equal reports whether other is a union of the object types of the same names.
func (t *UnionType) Equal(other Type) bool {
	union, ok := other.(*UnionType)
	return ok && slices.EqualFunc(t.Members, union.Members, func(left, right *ObjectType) bool { return left.Name == right.Name })
}

// Member returns the member whose discriminant accepts a literal.
func (t *UnionType) Member(discriminant string) (member *ObjectType, found bool) {
	for _, member := range t.Members {
		field, _ := member.Field(t.Discriminant)
		if enum, ok := field.Type.(EnumType); ok && slices.Contains(enum.Literals, discriminant) {
			return member, true
		}
	}
	return nil, false
}

// MemberOf returns the member value is typed as, or else the one its discriminant names.
// A normaliser may remove a discriminant that the member's normalised type makes optional.
func (t *UnionType) MemberOf(value ObjectValue) (member *ObjectType, found bool) {
	if typed, ok := ObjectTypeOf(value.Type()); ok && slices.Contains(t.Members, typed) {
		return typed, true
	}
	field, _ := value.Member(t.Discriminant)
	discriminant, ok := field.(StringValue)
	if !ok {
		return nil, false
	}
	return t.Member(discriminant.Text())
}

// Field returns the member with the given JSON key.
func (t *ObjectType) Field(name string) (field Field, found bool) {
	for _, field := range t.Fields {
		if field.Name == name {
			return field, true
		}
	}
	return Field{}, false
}

// NonNull returns a nullable type's non-null type, and any other type as it is.
func NonNull(t Type) Type {
	if nullable, ok := t.(NullableType); ok {
		return nullable.Type
	}
	return t
}

// ObjectTypeOf returns the object type whose fields a value of declared has: the object
// type itself or a union member, either of which may be nullable.
func ObjectTypeOf(declared Type) (object *ObjectType, ok bool) {
	switch declared := NonNull(declared).(type) {
	case *ObjectType:
		return declared, true
	case UnionMemberType:
		return declared.Member, true
	case StringType, NumberType, BigIntType, BooleanType, EnumType, UnknownType, NullableType, ListType, MapType, *UnionType:
	}
	return nil, false
}

func storedName(name TypeRef) string {
	return string(name)
}

// isUnion reports whether the type renders as an unnamed union.
func isUnion(t Type) bool {
	switch t := t.(type) {
	case NullableType:
		return true
	case EnumType:
		return !t.Name.Ok() && len(t.Literals) > 1
	case NumberType:
		return !t.Name.Ok() && len(t.Literals) > 0
	case *UnionType:
		return !t.Name.Ok()
	case StringType, BigIntType, BooleanType, UnknownType, ListType, MapType, *ObjectType, UnionMemberType:
	}
	return false
}

func sameLiterals(left, right []string) bool {
	left, right = slices.Clone(left), slices.Clone(right)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}

func quoted(literals []string) []string {
	encoded := make([]string, 0, len(literals))
	for _, literal := range literals {
		// JSON strings are valid TypeScript string literals.
		value, _ := json.Marshal(literal) //nolint:errcheck // Strings always encode.
		encoded = append(encoded, string(value))
	}
	return encoded
}

// PropertyName renders a JSON key as a TypeScript property name, quoting it
// unless it is an identifier.
func PropertyName(name string) (property string) {
	if isIdentifier(name) {
		return name
	}
	// JSON strings are valid TypeScript string literals.
	encoded, _ := json.Marshal(name) //nolint:errcheck // Strings always encode.
	return string(encoded)
}

func isIdentifier(name string) (valid bool) {
	if name == "" {
		return false
	}
	for index, char := range name {
		if char == '$' || char == '_' || char >= 'A' && char <= 'Z' || char >= 'a' && char <= 'z' || index > 0 && char >= '0' && char <= '9' {
			continue
		}
		return false
	}
	return true
}

// Method is one method declared on a schema interface, with the object types of
// its single parameter and its result. Protocols decide what methods mean.
type Method struct {
	// Interface is the qualified name of the declaring interface.
	Interface TypeRef
	// Name is the method's name within its interface.
	Name string
	// Parameter names the object type of the single parameter.
	Parameter TypeRef
	// Result names the object type of the result.
	Result TypeRef
}

// Schema indexes object types, named unions of them, and methods whose references all resolve.
type Schema struct {
	types   map[TypeRef]*ObjectType
	unions  map[TypeRef]*UnionType
	methods []Method
}

// New takes ownership of types and unions and validates them. It rejects duplicate
// names, unnamed unions, and references to object types it was not given.
func New(types []*ObjectType, unions []*UnionType, methods []Method) (*Schema, error) {
	loaded := &Schema{types: map[TypeRef]*ObjectType{}, unions: map[TypeRef]*UnionType{}}
	for _, declared := range types {
		if _, duplicate := loaded.types[declared.Name]; duplicate {
			return nil, errors.Errorf("type %q is declared more than once", declared.Name)
		}
		loaded.types[declared.Name] = declared
	}
	for _, declared := range unions {
		name, named := declared.Name.Get()
		if !named {
			return nil, errors.Errorf("union %s has no name", declared)
		}
		_, object := loaded.types[name]
		if _, union := loaded.unions[name]; object || union {
			return nil, errors.Errorf("type %q is declared more than once", name)
		}
		loaded.unions[name] = declared
	}
	for _, declared := range unions {
		if err := loaded.check(declared); err != nil {
			return nil, errors.Wrapf(err, "union %s", declared)
		}
	}
	declaredMethods := map[Method]bool{}
	for _, method := range methods {
		key := Method{Interface: method.Interface, Name: method.Name}
		if declaredMethods[key] {
			return nil, errors.Errorf("method %q is declared more than once", method.qualifiedName())
		}
		declaredMethods[key] = true
	}
	for _, declared := range types {
		names := map[string]bool{}
		for _, field := range declared.Fields {
			if names[field.Name] {
				return nil, errors.Errorf("type %q declares field %q more than once", declared.Name, field.Name)
			}
			names[field.Name] = true
			if err := loaded.check(field.Type); err != nil {
				return nil, errors.Wrapf(err, "field %q of type %q", field.Name, declared.Name)
			}
		}
	}
	for _, method := range methods {
		for _, name := range []TypeRef{method.Parameter, method.Result} {
			if _, ok := loaded.types[name]; !ok {
				return nil, errors.Errorf("method %q refers to undeclared type %q", method.qualifiedName(), name)
			}
		}
	}
	loaded.methods = slices.SortedFunc(slices.Values(methods), func(left, right Method) int {
		return cmp.Or(cmp.Compare(left.Interface, right.Interface), cmp.Compare(left.Name, right.Name))
	})
	return loaded, nil
}

// check rejects a type that refers to an object type the schema does not hold.
func (s *Schema) check(declared Type) error {
	switch declared := declared.(type) {
	case nil:
		return errors.New("type is missing")
	case *ObjectType:
		if s.types[declared.Name] != declared {
			return errors.Errorf("type %q is not declared", declared.Name)
		}
	case ListType:
		return s.check(declared.Element)
	case MapType:
		return s.check(declared.Element)
	case NullableType:
		if _, nested := declared.Type.(NullableType); nested {
			return errors.New("nullable type is nullable")
		}
		return s.check(declared.Type)
	case EnumType:
		if len(declared.Literals) == 0 {
			return errors.New("enum has no literals")
		}
	case *UnionType:
		if declared.Discriminant == "" {
			return errors.New("union has no discriminant")
		}
		for _, member := range declared.Members {
			if err := s.check(member); err != nil {
				return err
			}
		}
	case UnionMemberType:
		return errors.Errorf("union member type %s is only the type of a value", declared)
	case StringType, NumberType, BigIntType, BooleanType, UnknownType:
	}
	return nil
}

// Type returns the named object type.
func (s *Schema) Type(name TypeRef) (*ObjectType, error) {
	declared, ok := s.types[name]
	if !ok {
		return nil, errors.Errorf("type %q is not declared", name)
	}
	return declared, nil
}

// Named returns the named object type or union of object types.
func (s *Schema) Named(name TypeRef) (Type, error) {
	if declared, ok := s.unions[name]; ok {
		return declared, nil
	}
	declared, err := s.Type(name)
	if err != nil {
		return nil, err
	}
	return declared, nil
}

// Types returns every object type, sorted by name.
func (s *Schema) Types() []*ObjectType {
	names := slices.Sorted(maps.Keys(s.types))
	types := make([]*ObjectType, 0, len(names))
	for _, name := range names {
		types = append(types, s.types[name])
	}
	return types
}

// Methods returns every declared method, sorted by interface and name.
func (s *Schema) Methods() []Method {
	return slices.Clone(s.methods)
}

func (m Method) qualifiedName() string {
	return string(m.Interface) + "." + m.Name
}
