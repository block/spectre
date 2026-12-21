package scripted

import (
	"github.com/alecthomas/errors"
	"github.com/grafana/sobek"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// statementCodec converts statements to and from the { database, statement, values } objects that
// scripts see. A returned statement is parsed again, unless its text is its original's.
func statementCodec(parser *normaliser.Parser, original normaliser.Statement) rules.Codec[normaliser.Statement] {
	return rules.Codec[normaliser.Statement]{
		Value: func(scope *javascript.Scope, statement normaliser.Statement) (sobek.Value, error) {
			runtime := scope.Runtime()
			object := runtime.NewObject()
			for name, value := range map[string]sobek.Value{
				"database":  runtime.ToValue(statement.Database),
				"statement": runtime.ToValue(statement.Query.SQL),
				"values":    valuesValue(runtime, statement.Values),
			} {
				if err := object.Set(name, value); err != nil {
					return nil, errors.WithStack(err)
				}
			}
			return object, nil
		},
		Read: func(_ *javascript.Scope, value sobek.Value) (normaliser.Statement, error) {
			return readStatement(parser, original, value)
		},
	}
}

// readStatement reads a statement object that a script returned.
func readStatement(parser *normaliser.Parser, original normaliser.Statement, value sobek.Value) (normaliser.Statement, error) {
	object, ok := value.(*sobek.Object)
	if !ok || object.ClassName() != "Object" {
		return normaliser.Statement{}, errors.New("statement must be an object")
	}
	database, databaseOK := textProperty(object, "database")
	text, textOK := textProperty(object, "statement")
	if !databaseOK || !textOK {
		return normaliser.Statement{}, errors.New("statement needs a database and a statement as text")
	}
	values, err := readValues(object.Get("values"))
	if err != nil {
		return normaliser.Statement{}, err
	}
	query := original.Query
	if text != query.SQL {
		query, err = parseQuery(parser, text)
		if err != nil {
			return normaliser.Statement{}, err
		}
	}
	return normaliser.Statement{Database: database, Query: query, Values: values}, nil
}

// parseQuery parses text as one statement.
func parseQuery(parser *normaliser.Parser, text string) (normaliser.Query, error) {
	commands := parser.Parse(text)
	query, isQuery := commands[0].(normaliser.Query)
	if !isQuery || len(commands) != 1 {
		return normaliser.Query{}, errors.New("statement is not one statement that parses")
	}
	return query, nil
}

// textProperty is the text of an object's property, if it has one.
func textProperty(object *sobek.Object, name string) (text string, ok bool) {
	value := object.Get(name)
	if value == nil {
		return "", false
	}
	text, ok = value.Export().(string)
	return text, ok
}
