package scripted

import (
	"strings"

	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/mysql"
	"github.com/pingcap/tidb/pkg/parser/ast"
	"github.com/pingcap/tidb/pkg/parser/format"
	"github.com/pingcap/tidb/pkg/parser/opcode"
	"github.com/pingcap/tidb/pkg/parser/test_driver"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// pattern is a SELECT statement written with "?" in place of each value. Statements
// match it when they normalise alike, so their columns are the pattern's.
type pattern struct {
	text   string
	digest string
	// statementRoute is the route of the pattern's statements, which normalise alike.
	statementRoute model.Route
	fields         []field
	tables         map[string]table
}

// newPattern reads a script's pattern, whose columns must each be named differently.
func newPattern(statements *normaliser.Parser, text string) (pattern, error) {
	commands := statements.Parse(text)
	query, ok := commands[0].(normaliser.Query)
	if !ok || len(commands) != 1 {
		return pattern{}, errors.Errorf("pattern %q is not one statement", text)
	}
	selection, ok := query.Statement.(*ast.SelectStmt)
	if !ok || selection.Fields == nil {
		return pattern{}, errors.Errorf("pattern %q is not a SELECT statement", text)
	}
	tables := tablesOf(selection)
	fields := make([]field, 0, len(selection.Fields.Fields))
	for _, selected := range selection.Fields.Fields {
		resolved, err := newField(selected, tables)
		if err != nil {
			return pattern{}, errors.Wrapf(err, "pattern %q", text)
		}
		fields = append(fields, resolved)
	}
	read := pattern{text: text, digest: query.Digest(), statementRoute: normaliser.CommandRoute(query), fields: fields, tables: tables}
	return read, read.checkLabels()
}

// checkLabels fails when two of the pattern's columns have the same name, which script rows cannot both hold.
func (p pattern) checkLabels() error {
	labels := map[string]bool{}
	for _, selected := range p.fields {
		if selected.everyColumn() {
			continue
		}
		if labels[selected.label()] {
			return errors.Errorf("pattern %q selects two columns named %q, so script rows cannot hold both; name one with AS", p.text, selected.label())
		}
		labels[selected.label()] = true
	}
	return nil
}

// wildcards counts the pattern's selected *.
func (p pattern) wildcards() (count int) {
	for _, selected := range p.fields {
		if selected.everyColumn() {
			count++
		}
	}
	return count
}

// checkBuilt fails when the pattern selects *, as the replies built for its statements need named columns.
func (p pattern) checkBuilt() error {
	if p.wildcards() > 0 {
		return errors.Errorf("pattern %q selects *, but its replies are built, so it must name its columns", p.text)
	}
	return nil
}

// expand is the pattern with each * replaced by the reply's columns it selects: those of
// its table, or any for a bare *, leaving one for each named column after it.
func (p pattern) expand(columns []normaliser.Column) (pattern, error) {
	if p.wildcards() == 0 {
		return p, nil
	}
	named := len(p.fields) - p.wildcards()
	fields, next := make([]field, 0, len(columns)), 0
	for _, selected := range p.fields {
		if !selected.everyColumn() {
			fields, next, named = append(fields, selected), next+1, named-1
			continue
		}
		for ; next < len(columns)-named && selected.selectsTable(columns[next].Table); next++ {
			fields = append(fields, newColumnField(columns[next], p.tables))
		}
	}
	expanded := p
	expanded.fields = fields
	return expanded, expanded.checkLabels()
}

// selectedBy reports whether a selector selects the pattern's statements.
func (p pattern) selectedBy(selector Selector) bool {
	return selector.Selects(p.digest)
}

// String is the pattern as a script wrote it.
func (p pattern) String() string {
	return p.text
}

// route groups the statements of the pattern, whichever side runs them.
func (p pattern) route() model.Route {
	return p.statementRoute
}

// key pairs a statement of the pattern with the same values, in the same default database.
func (p pattern) key(database string, values []normaliser.Value) normaliser.Key {
	return normaliser.Key{Database: database, Pattern: p.digest, Values: values}
}

// rows labels a reply's rows with the pattern's columns, each * expanded from the reply's.
func (p pattern) rows(reply normaliser.Rows) ([]Row, error) {
	expanded, err := p.expand(reply.Columns)
	if err != nil {
		return nil, err
	}
	if len(reply.Columns) != len(expanded.fields) {
		return nil, errors.Errorf("reply has %d columns, but %q selects %d", len(reply.Columns), p.text, len(expanded.fields))
	}
	rows := make([]Row, 0, len(reply.Rows))
	for _, values := range reply.Rows {
		row := make(Row, len(values))
		for index, value := range values {
			row[expanded.fields[index].label()] = value
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// reply builds the reply to a statement of the pattern from labelled rows. Each column is
// defined as the source column it was selected from, if one is among sources.
func (p pattern) reply(rows []Row, sources []normaliser.Column) (normaliser.Rows, error) {
	reply := normaliser.Rows{Columns: make([]normaliser.Column, 0, len(p.fields)), Rows: make([][]normaliser.Value, 0, len(rows))}
	for _, selected := range p.fields {
		reply.Columns = append(reply.Columns, selected.column(sources))
	}
	for _, row := range rows {
		values := make([]normaliser.Value, 0, len(p.fields))
		for _, selected := range p.fields {
			value, ok := row[selected.label()]
			if !ok {
				return normaliser.Rows{}, errors.Errorf("row for %q has no %q", p.text, selected.label())
			}
			values = append(values, value)
		}
		reply.Rows = append(reply.Rows, values)
	}
	return reply, nil
}

// definitions are a reply's columns as their tables define them, as far as the reply shows:
// an outer-joined primary key is still NOT NULL. Columns of outer-joined tables come last.
func (p pattern) definitions(columns []normaliser.Column) []normaliser.Column {
	inner, outer := []normaliser.Column{}, []normaliser.Column{}
	for index, column := range columns {
		if index >= len(p.fields) || !p.fields[index].outerJoined() {
			inner = append(inner, column)
			continue
		}
		if column.Flags&mysql.PRI_KEY_FLAG != 0 {
			column.Flags |= mysql.NOT_NULL_FLAG
		}
		outer = append(outer, column)
	}
	return append(inner, outer...)
}

// field is one selected column of a pattern.
type field struct {
	// name names the column in replies and script rows: the AS name, or the column's own.
	// table is the table it is from, as the statement calls it.
	name, table string
	// origin is the table and column it was selected from, when it is a column.
	origin Option[origin]
	// aggregate is the function that computes it, when it is an aggregate.
	aggregate Option[aggregate]
	// nullable is true for a column of an outer-joined table, which may be NULL.
	nullable bool
	// wildcard is true for *, which selects every column of its table, or of every table if it has none.
	wildcard bool
}

func newField(selected *ast.SelectField, tables map[string]table) (field, error) {
	if selected.WildCard != nil {
		return field{table: selected.WildCard.Table.O, wildcard: true}, nil
	}
	column, isColumn := selected.Expr.(*ast.ColumnNameExpr)
	if !isColumn {
		var text strings.Builder
		if err := selected.Expr.Restore(format.NewRestoreCtx(format.DefaultRestoreFlags, &text)); err != nil {
			return field{}, errors.Wrap(err, "restore selected expression")
		}
		name := text.String()
		if selected.AsName.O != "" {
			name = selected.AsName.O
		}
		resolved := field{name: name}
		if function, ok := selected.Expr.(*ast.AggregateFuncExpr); ok {
			resolved.aggregate = Some(newAggregate(function, tables))
		}
		return resolved, nil
	}
	source, from := originOf(column, tables)
	resolved := field{name: column.Name.Name.O, table: from.alias, origin: Some(source), nullable: from.outer}
	if selected.AsName.O != "" {
		resolved.name = selected.AsName.O
	}
	return resolved, nil
}

// newColumnField is the field of a reply's column that a * selected.
func newColumnField(column normaliser.Column, tables map[string]table) field {
	return field{
		name: column.Name, table: column.Table, origin: Some(newOrigin(column.OrgTable, column.OrgName)),
		nullable: tables[strings.ToLower(column.Table)].outer,
	}
}

// everyColumn reports whether the field is *, which selects every column of its table.
func (f field) everyColumn() bool {
	return f.wildcard
}

// selectsTable reports whether a * selects the columns of the table a reply names.
func (f field) selectsTable(name string) bool {
	return f.table == "" || strings.EqualFold(f.table, name)
}

// outerJoined reports whether the column is from an outer-joined table, so may be NULL.
func (f field) outerJoined() bool {
	return f.nullable
}

// label names the column in script rows, as MySQL names it in replies.
func (f field) label() string {
	return f.name
}

// column is the definition of the field's column: the source column it was selected from,
// nullable if outer-joined, or the type MySQL gives its aggregate. Any other is text.
func (f field) column(sources []normaliser.Column) normaliser.Column {
	if source, ok := f.origin.Get(); ok {
		if column, found := source.find(sources); found {
			column.Name, column.Table = f.name, f.table
			if f.nullable {
				column.Flags &^= mysql.NOT_NULL_FLAG
			}
			return column
		}
	}
	if function, ok := f.aggregate.Get(); ok {
		if column, typed := function.column(sources); typed {
			column.Name = f.name
			return column
		}
	}
	return normaliser.Column{Name: f.name, Table: f.table, Charset: utf8mb4, Type: mysql.MYSQL_TYPE_VAR_STRING}
}

// origin is a column in a table. The table is empty when the column's name does not say.
type origin struct {
	table, column string
}

// originOf resolves a column through the statement's tables, and returns its table as
// the statement calls it, which has only the qualifier if the statement does not say.
func originOf(column *ast.ColumnNameExpr, tables map[string]table) (source origin, from table) {
	qualifier := column.Name.Table.O
	source, from = origin{column: column.Name.Name.O}, table{alias: qualifier}
	if found, ok := tables[strings.ToLower(qualifier)]; ok {
		source.table, from = found.name, found
	}
	return source, from
}

func newOrigin(table, column string) origin {
	return origin{table: table, column: column}
}

// find returns the source column with the origin's table and column names.
func (o origin) find(sources []normaliser.Column) (normaliser.Column, bool) {
	for _, column := range sources {
		if strings.EqualFold(column.OrgName, o.column) && (o.table == "" || strings.EqualFold(column.OrgTable, o.table)) {
			return column, true
		}
	}
	return normaliser.Column{}, false
}

// utf8mb4 is the default character set of MySQL 8.
const utf8mb4 = 255

// table is a table that a statement reads, and the name the statement calls it by.
type table struct {
	name, alias string
	// outer is true for a table on the outer side of a LEFT or RIGHT JOIN.
	outer bool
}

// tablesOf maps the names a statement calls its tables by to the tables. With one
// table, an unqualified column is in it, so the empty name maps to it too.
func tablesOf(selection *ast.SelectStmt) map[string]table {
	tables := map[string]table{}
	if selection.From == nil {
		return tables
	}
	if collectTables(selection.From.TableRefs, false, tables) == 1 {
		for _, only := range tables {
			tables[""] = only
		}
	}
	return tables
}

// collectTables adds the named tables of a FROM clause to tables, and counts every table,
// derived ones too. Tables an outer join can leave unmatched are outer.
func collectTables(node ast.ResultSetNode, outer bool, tables map[string]table) (count int) {
	switch joined := node.(type) {
	case *ast.Join:
		count = collectTables(joined.Left, outer || joined.Tp == ast.RightJoin, tables)
		if joined.Right != nil {
			count += collectTables(joined.Right, outer || joined.Tp == ast.LeftJoin, tables)
		}
		return count
	case *ast.TableSource:
		if nested, ok := joined.Source.(*ast.Join); ok {
			return collectTables(nested, outer, tables)
		}
		if name, ok := joined.Source.(*ast.TableName); ok {
			alias := name.Name.O
			if joined.AsName.O != "" {
				alias = joined.AsName.O
			}
			tables[strings.ToLower(alias)] = table{name: name.Name.O, alias: alias, outer: outer}
		}
		return 1
	}
	return 0
}

// valuesOf returns a statement's literal values in the order they are written, as text.
func valuesOf(statement ast.StmtNode) []normaliser.Value {
	collector := newValueCollector()
	statement.Accept(collector)
	return collector.collected()
}

// valueCollector visits a statement's literal values.
type valueCollector struct {
	values []normaliser.Value
}

func newValueCollector() *valueCollector {
	return &valueCollector{}
}

// collected is the values the collector visited, in order.
func (c *valueCollector) collected() []normaliser.Value {
	return c.values
}

func (c *valueCollector) Enter(node ast.Node) (ast.Node, bool) {
	if negated, ok := node.(*ast.UnaryOperationExpr); ok && negated.Op == opcode.Minus {
		if value, literal := negated.V.(*test_driver.ValueExpr); literal {
			text, _ := textOf(value).Get()
			c.values = append(c.values, Some("-"+text))
			return node, true
		}
	}
	if value, ok := node.(*test_driver.ValueExpr); ok {
		c.values = append(c.values, textOf(value))
		return node, true
	}
	return node, false
}

func (c *valueCollector) Leave(node ast.Node) (ast.Node, bool) {
	return node, true
}

// textOf is a literal value as MySQL's text protocol would send it.
func textOf(value *test_driver.ValueExpr) normaliser.Value {
	switch value.Kind() {
	case test_driver.KindNull:
		return None[string]()
	case test_driver.KindString, test_driver.KindBytes:
		return Some(value.GetString())
	}
	var text strings.Builder
	value.Format(&text)
	return Some(text.String())
}
