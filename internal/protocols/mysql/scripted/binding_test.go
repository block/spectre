package scripted_test

import (
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/schema"
)

// A script declares a candidate JOIN replacing the reference's N+1 statements, and the
// reverse, and the other protocol rules.
func TestDeclaresRulesInOrder(t *testing.T) {
	loaded, handle := scripts(t, combineScript+strings.Replace(splitScript, rowTypes, "", 1)+`
		egress.mysql("SELECT 1").map((statement) => statement);
		egress.mysql("SELECT 2").optional().match((statement) => statement);
		egress.mysql("SELECT 3").compare((reference, candidate) => true);
		egress.mysql("SELECT 4").ignore();
	`)

	declared := handle.Declared(loaded.Program())

	selector := func(text string, replacement bool) scripted.Selector {
		query, ok := normaliser.NewParser().Parse(text)[0].(normaliser.Query)
		assert.True(t, ok)
		return scripted.Selector{Text: text, Digest: query.Digest(), Replacement: replacement}
	}
	assert.Equal(t, rules.Declared[scripted.Selector, struct{}]{Rules: []rules.Rule[scripted.Selector]{
		{Selector: selector(joinStatement, false), Action: rules.ActionCombine{Callback: 0, Sources: []string{ordersStatement, itemsStatement}}},
		{Selector: selector(joinStatement, false), Action: rules.ActionSplit{Callback: 1, Targets: []string{ordersStatement, itemsStatement}}},
		{Selector: selector("SELECT 1", false), Action: rules.ActionMap{Types: []schema.TypeRef{}, Callback: 0}},
		{Selector: selector("SELECT 2", false), Optional: true, Action: rules.ActionMatch{Types: []schema.TypeRef{}, Normalise: Some(0)}},
		{Selector: selector("SELECT 3", false), Action: rules.ActionCompare{Types: []schema.TypeRef{}, Callback: Some(0)}},
		{Selector: selector("SELECT 4", false), Action: rules.ActionIgnore{}},
		{Selector: selector(ordersStatement, true), Action: rules.ActionMatch{}},
		{Selector: selector(itemsStatement, true), Action: rules.ActionMatch{}},
		{Selector: selector(ordersStatement, true), Action: rules.ActionMatch{}},
		{Selector: selector(itemsStatement, true), Action: rules.ActionMatch{}},
	}}, declared)
}

// Egress hashes pairings as the payload type that the binding declares.
func TestDeclaresPayloadTypes(t *testing.T) {
	binding, _ := scripted.NewBinding()
	loaded, err := schema.ParseSources(t.Context(), map[string]string{}, binding.Payloads())
	assert.NoError(t, err)

	_, err = loaded.Type(scripted.Pairing)

	assert.NoError(t, err)
}

// A script declares a rule that SPECTRE cannot run, so the scripts fail to load.
func TestRejectsInvalidRules(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		message string
	}{
		"NoPattern":      {body: `loose.mysql();`, message: "spectre.egress.mysql requires a statement pattern"},
		"ManyPatterns":   {body: `loose.mysql("SELECT 1", "SELECT 2").ignore();`, message: "spectre.egress.mysql requires a statement pattern"},
		"SeveralSources": {body: `loose.mysql("SELECT 1").replaces("SELECT 2; SELECT 3").using(() => []);`, message: "is not one statement"},
		"NoSources":      {body: `loose.mysql("SELECT 1").replaces();`, message: "spectre.EgressMySQLRule.replaces requires patterns"},
		"UsingNotFunction": {
			body:    `loose.mysql("SELECT 1").replaces("SELECT 2").using(1);`,
			message: "spectre.EgressMySQLCombination.using requires a function",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, `const loose = spectre.egress as unknown as Record<string, any>;`+test.body, time.Second)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

// A script's row types do not fit its statements or its function, so it fails to type-check.
func TestRowTypesCheckReplacements(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		message string
	}{
		"TooFewStatements": {
			body:    `egress.mysql("SELECT 1").replaces<[Order, Item]>("SELECT id, label FROM orders").using(() => []);`,
			message: "Source has 1 element(s) but target requires 2.",
		},
		"NonTextField": {
			body:    `egress.mysql<{ id: number }>("SELECT id FROM orders").replaces("SELECT 2").using(() => []);`,
			message: `not assignable to parameter of type '"row fields must be string | null"'`,
		},
		"UnknownField": {
			body: `egress.mysql("SELECT 1").replaces<[Order]>("SELECT id, label FROM orders").using(
				({ values: [merchant] }, [orders]) => orders(merchant).map((order) => ({ id: order.ident })));`,
			message: "Property 'ident' does not exist on type 'Order'.",
		},
		"WrongRows": {
			body: `egress.mysql<Order>("SELECT id, label FROM orders").replaces("SELECT 2").using(
				() => [{ id: "1" }]);`,
			message: "Property 'label' is missing",
		},
		"OfferWithoutRows": {
			body: `egress.mysql("SELECT 2").replacedBy<[Order]>("SELECT id, label FROM orders").using(
				({ values: [merchant] }, rows, [orders]) => orders(merchant));`,
			message: "not assignable to parameter of type",
		},
		"MapReturnsText": {
			body:    `egress.mysql("SELECT 1").map((statement) => statement.statement);`,
			message: "Type 'string' is not assignable to type 'MySQLStatement'",
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := load(t, rowTypes+test.body, time.Second)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}
