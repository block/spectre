//go:build integration

package integration_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
	"github.com/alecthomas/errors"
	. "github.com/alecthomas/types/optional"
	"github.com/go-mysql-org/go-mysql/client"
	gomysql "github.com/go-mysql-org/go-mysql/mysql"
	"go.jetify.com/typeid"

	"github.com/block/spectre/internal/engine"
	"github.com/block/spectre/internal/integration/it"
	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
	"github.com/block/spectre/internal/protocols/mysql/scripted"
	"github.com/block/spectre/internal/protocols/mysql/session"
)

const (
	// Ingress counts a call under its own path when no migration state lists a pattern.
	merchantOneOrdersRoute = "GET /merchants/1/orders"

	// Merchant 1 has three orders, and order 8 has no items.
	merchantOneOrders = `{"orders":[` +
		`{"id":7,"label":"A","items":[{"id":1,"sku":"apple","quantity":2},{"id":2,"quantity":1}]},` +
		`{"id":8,"label":"B"},` +
		`{"id":9,"label":"C","items":[{"id":3,"sku":"pear","quantity":5}]}]}`

	ordersSchema = `
		declare module "orders" {
		  export interface MerchantOrders {
		    orders?: Order[];
		  }

		  export interface Order {
		    id: number;
		    label: string;
		    items?: Item[];
		  }

		  export interface Item {
		    id: number;
		    sku?: string;
		    quantity: number;
		  }
		}
	`

	selectMerchantOneOrders = "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
	selectOrdersDigest      = "SELECT `id` , `label` FROM `orders` WHERE `merchant_id` = ? ORDER BY `id`"
	selectItemsDigest       = "SELECT `id` , `sku` , `quantity` FROM `items` WHERE `order_id` = ? ORDER BY `id`"
	// ordersRoute and itemsRoute are the routes egress reports the orders and items statements under.
	ordersRoute      = "select `id`,`label` from `orders` where `merchant_id` = ? order by `id`"
	itemsRoute       = "select `id`,`sku`,`quantity` from `items` where `order_id` = ? order by `id`"
	selectJoinDigest = "SELECT `o` . `id` , `o` . `label` , `i` . `id` AS `item` , `i` . `sku` , `i` . `quantity` " +
		"FROM `orders` `o` LEFT JOIN `items` `i` ON `i` . `order_id` = `o` . `id` WHERE `o` . `merchant_id` = ? ORDER BY `o` . `id` , `i` . `id`"

	// Merchant 1's orders 7 and 9 have items; order 8 has none, so it has no totals.
	merchantOneTotalsRoute = "GET /merchants/1/totals"
	merchantOneTotals      = `{"totals":[{"order":7,"lines":2,"quantity":3},{"order":9,"lines":1,"quantity":5}]}`
	totalsSchema           = `
		declare module "totals" {
		  export interface MerchantTotals {
		    totals?: OrderTotal[];
		  }

		  export interface OrderTotal {
		    order: number;
		    lines: number;
		    quantity: number;
		  }
		}
	`

	selectQuantitiesDigest = "SELECT `i` . `order_id` , `i` . `quantity` FROM `items` `i` JOIN `orders` `o` ON `o` . `id` = `i` . `order_id` WHERE `o` . `merchant_id` = ?"
)

func TestMySQLIdenticalStatementsReplayTheReferenceRows(t *testing.T) {
	m := startOrdersMirror(t)

	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	// Ingress counts the call once both services answered alike, so the candidate
	// read the same orders from the reference's replies.
	m.ExpectCalls(it.Calls{merchantOneOrdersRoute: 1})
	// Only the reference's statements reach the database, as the server digests them.
	m.MySQL().ExpectStatements(map[string]uint64{selectOrdersDigest: 1, selectItemsDigest: 3})
}

func TestMySQLCandidateStatementTheReferenceNeverRanQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	// No reference statement read order 99's items, so the candidate gets an error, not rows.
	_, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 99)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute, "no matching reference request within 500ms"))
	m.MySQL().ExpectStatements(map[string]uint64{})
}

func TestMySQLReferenceStatementTheCandidateNeverRanQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	// The reference reads order 7's items, and the candidate never asks for them.
	items, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	assert.Equal(t, []item{{ID: 1, SKU: Some("apple"), Quantity: 2}, {ID: 2, Quantity: 1}}, items)
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute, "no matching candidate request within 500ms"))
}

func TestMySQLCandidateStatementWithoutARequestIDQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	_, err := m.MySQL().Candidate.ExecContext(t.Context(), "SELECT sku FROM items WHERE id = 3")
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantinePairing, "select `sku` from `items` where `id` = ?", "candidate request carries no SPECTRE request ID"))
}

func TestMySQLCandidateStatementWithAMalformedRequestIDQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	_, err := m.MySQL().Candidate.ExecContext(t.Context(), "SELECT sku FROM items WHERE id = 3 /* srid_nonsense */")
	assert.Contains(t, err.Error(), "SPECTRE: request ID is invalid")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantinePairing, "select `sku` from `items` where `id` = ?", "statement carries a malformed SPECTRE request ID"))
}

// No candidate statement can pair with a reference statement that names no request, so it quarantines.
func TestMySQLReferenceStatementWithoutARequestIDQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	items, err := selectItemsOf(t.Context(), m.MySQL().Reference, func(statement string) string { return statement }, 7)
	assert.NoError(t, err)
	assert.Equal(t, []item{{ID: 1, SKU: Some("apple"), Quantity: 2}, {ID: 2, Quantity: 1}}, items)
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantinePairing, itemsRoute, "reference statement carries no SPECTRE request ID"))
}

// A script ignores a statement, so the reference's is forwarded and never paired, with or without a request ID.
func TestMySQLIgnoredReferenceStatementsAreNeverPaired(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress.mysql("`+itemsPattern+`").ignore();
	`))

	outside, err := selectItemsOf(t.Context(), m.MySQL().Reference, func(statement string) string { return statement }, 7)
	assert.NoError(t, err)
	assert.Equal(t, []item{{ID: 1, SKU: Some("apple"), Quantity: 2}, {ID: 2, Quantity: 1}}, outside)
	inRequest, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 9)
	assert.NoError(t, err)
	assert.Equal(t, []item{{ID: 3, SKU: Some("pear"), Quantity: 5}}, inRequest)
	// The reference's statement of the request expires only if it was offered, which would quarantine.
	_, err = m.MySQL().Reference.ExecContext(t.Context(), it.InTestRequest("SELECT sku FROM items WHERE id = 3"))
	assert.NoError(t, err)
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, "select `sku` from `items` where `id` = ?", "no matching candidate request within 500ms"))
}

// A candidate statement that a script ignores is quarantined, as no reference reply answers it.
func TestMySQLIgnoredCandidateStatementsQuarantine(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress.mysql("`+itemsPattern+`").ignore();
	`))

	_, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 7)

	assert.Contains(t, err.Error(), "SPECTRE")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute, "the reference's statement is ignored, so none answers it"))
}

// A map rule rewrites the candidate's statements, here to drop a LIMIT the reference's do not have, before they pair.
func TestMySQLMappedCandidateStatementsPairWithTheReferences(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress
		  .mysql("`+itemsPattern+` LIMIT ?")
		  .map((statement) => ({ ...statement, statement: statement.statement.replace(/ LIMIT \d+/, "") }));
	`))

	expected, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	actual, err := itemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest(itemsPattern+" LIMIT 100"), 7)
	assert.NoError(t, err)

	assert.Equal(t, expected, actual)
	m.MySQL().ExpectStatements(map[string]uint64{selectItemsDigest: 1})
}

// A match rule's normalise function drops the values it does not care about before the statements pair.
func TestMySQLMatchNormalisesStatementsBeforePairing(t *testing.T) {
	const atLeast = "SELECT id, sku, quantity FROM items WHERE order_id = ? AND quantity >= ? ORDER BY id"
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress.mysql("`+atLeast+`").match((statement) => ({ ...statement, values: [statement.values[0], null] }));
	`))

	expected, err := itemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest(atLeast), 7, 1)
	assert.NoError(t, err)
	actual, err := itemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest(atLeast), 7, 2)
	assert.NoError(t, err)
	assert.Equal(t, expected, actual)
	_, err = itemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest(atLeast), 9, 2)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched,
		"select `id`,`sku`,`quantity` from `items` where `order_id` = ? and `quantity` >= ? order by `id`", "no matching reference request within 500ms"))
}

// A compare rule pairs statements of one pattern whatever their values, and the check accepts the paired ones.
func TestMySQLComparedStatementsPairWhenTheCheckAccepts(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(compareScript))

	expected, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	actual, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 9)
	assert.NoError(t, err)

	// The candidate got the reference's reply to order 7, as the check says its order 9 stands for it.
	assert.Equal(t, expected, actual)
}

// A compare rule's check rejects a candidate statement that is not the one it should be, which quarantines.
func TestMySQLComparedStatementsThatTheCheckRejectsDiverge(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(compareScript))

	_, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	_, err = selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 8)

	assert.Contains(t, err.Error(), "SPECTRE")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineDivergent, itemsRoute, "the candidate's statement differs from the reference's it pairs with"))
}

// An optional rule lets the candidate leave out the reference's statement without a quarantine.
func TestMySQLOptionalReferenceStatementsMayGoUnclaimed(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress.mysql("`+itemsPattern+`").optional().match();
	`))

	_, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	// This statement, offered after the optional one, expires after it, so the first quarantine is this one's.
	_, err = m.MySQL().Reference.ExecContext(t.Context(), it.InTestRequest("SELECT sku FROM items WHERE id = 3"))
	assert.NoError(t, err)

	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, "select `sku` from `items` where `id` = ?", "no matching candidate request within 500ms"))
}

// A statement that no rule decides pairs exactly, as a match rule does.
func TestMySQLStatementsNoRuleDecidesPairExactly(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { egress } from "spectre";

		egress.mysql("SELECT sku FROM items WHERE id = ?").ignore();
	`))

	expected, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	actual, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 7)
	assert.NoError(t, err)

	assert.Equal(t, expected, actual)
}

// compareScript accepts a candidate statement whose order is two after the reference's.
const compareScript = `
	import { egress } from "spectre";

	egress.mysql("` + itemsPattern + `").compare((reference, candidate) => Number(candidate.values[0]) === Number(reference.values[0]) + 2);
`

// itemsPattern is the statement that reads an order's items.
const itemsPattern = "SELECT id, sku, quantity FROM items WHERE order_id = ? ORDER BY id"

// A service is migrated one route at a time, so a request to a route not migrated yet reaches only the
// reference. Its statements carry the ID ingress gave it, so they pass through without quarantining.
func TestMySQLStatementsOfUnmirroredRequestsPassThrough(t *testing.T) {
	m := startOrdersMirror(t, it.MigrationState(`
		[nodes.pending.ingress.http.routes]
		"GET /merchants/2/orders" = {}

		[nodes.orders]
		status = "migrated"
		[nodes.orders.ingress.http.routes]
		"GET /merchants/{merchant}/orders" = {}
	`))

	m.Ingress.Get("/merchants/2/orders").ExpectStatus(http.StatusOK).
		ExpectBodyContains(`{"orders":[{"id":10,"label":"D","items":[{"id":4,"sku":"plum","quantity":1}]}]}`)
	m.Candidate.ExpectReceived("/merchants/2/orders", 0)
	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	m.ExpectCalls(it.Calls{"GET /merchants/{merchant}/orders": 1})
}

// SET statements only change session state, so neither side's are paired, and they need no request ID.
// The sides reach the same session with different statements, so their statements pair.
func TestMySQLStatementsPairByTheSessionTheyRunUnder(t *testing.T) {
	m := startOrdersMirror(t)
	reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
	executed(t, reference, "SET time_zone = '+0:00', @mark = 1")
	executed(t, candidate, "SET @mark = 1")
	executed(t, candidate, "SET @@SESSION.time_zone = '+00:00'")

	expected := rowsOf(t, executed(t, reference, it.InTestRequest(selectMerchantOneOrders)))
	assert.Equal(t, expected, rowsOf(t, executed(t, candidate, it.InTestRequest(selectMerchantOneOrders))))
	m.ExpectCalls(it.Calls{})
}

func TestMySQLCandidateStatementUnderOtherSettingsDiverges(t *testing.T) {
	m := startOrdersMirror(t)
	reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
	executed(t, reference, "SET time_zone = '+00:00'")
	executed(t, candidate, "SET time_zone = '+01:00'")

	executed(t, reference, it.InTestRequest(selectMerchantOneOrders))
	_, err := candidate.Execute(it.InTestRequest(selectMerchantOneOrders))
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(model.QuarantineReason{
		Kind:        model.QuarantineDivergent,
		Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: ordersRoute}),
		Differences: []model.Difference{{Path: "$.context.settings.time_zone.minutes", Change: model.ChangeChanged, Count: 1}},
	})
}

// A candidate whose session differs from the reference's in a compared setting diverges, naming it.
func TestMySQLCandidateUnderAnotherSessionDiverges(t *testing.T) {
	for name, test := range map[string]struct {
		reference, candidate string
		differences          []model.Difference
	}{
		"SQLMode": {
			reference: "SET sql_mode = CONCAT(@@sql_mode, ',STRICT_ALL_TABLES')", candidate: "SET sql_mode = CONCAT(@@sql_mode, ',ANSI_QUOTES')",
			differences: []model.Difference{{Path: "$.context.settings.sql_mode[*]", Change: model.ChangeChanged, Count: 3}},
		},
		"ResultsCharacterSet": {
			reference: "SET NAMES utf8mb4", candidate: "SET character_set_results = NULL",
			differences: []model.Difference{{
				Path: "$.context.settings.character_set_results", Change: model.ChangeRetyped, Count: 1,
				Retype: Some(model.Retype{Reference: "string", Candidate: "null"}),
			}},
		},
		"Isolation": {
			reference: "SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED", candidate: "SET SESSION TRANSACTION ISOLATION LEVEL SERIALIZABLE",
			differences: []model.Difference{{Path: "$.context.characteristics.isolation", Change: model.ChangeChanged, Count: 1}},
		},
		"UserVariable": {
			reference: "SET @limit = 3", candidate: "SET @limit = '3'",
			differences: []model.Difference{
				{Path: "$.context.variables[*][*]", Change: model.ChangeAdded, Count: 1},
				{Path: "$.context.variables[*].type", Change: model.ChangeChanged, Count: 1},
				{Path: "$.context.variables[*].value", Change: model.ChangeRetyped, Count: 1, Retype: Some(model.Retype{Reference: "number", Candidate: "string"})},
			},
		},
		"UserVariableCollation": {
			reference: "SET @name = _latin1'a'", candidate: "SET @name = 'a'",
			differences: []model.Difference{{Path: "$.context.variables[*].collation", Change: model.ChangeChanged, Count: 1}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t)
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			executed(t, reference, test.reference)
			executed(t, candidate, test.candidate)

			executed(t, reference, it.InTestRequest(selectMerchantOneOrders))
			_, err := candidate.Execute(it.InTestRequest(selectMerchantOneOrders))
			assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
			m.ExpectQuarantine(model.QuarantineReason{
				Kind:        model.QuarantineDivergent,
				Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: ordersRoute}),
				Differences: test.differences,
			})
		})
	}
}

func TestMySQLScriptsNormaliseTheSessionStatementsRunUnder(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(`
		import { field } from "spectre";
		import type { Context } from "spectre.mysql";

		field<Context, "settings">(({ time_zone, ...settings }) => settings);
	`))
	reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
	executed(t, reference, "SET time_zone = '+00:00'")
	executed(t, candidate, "SET time_zone = '+01:00'")

	expected := rowsOf(t, executed(t, reference, it.InTestRequest(selectMerchantOneOrders)))
	assert.Equal(t, expected, rowsOf(t, executed(t, candidate, it.InTestRequest(selectMerchantOneOrders))))
	m.ExpectCalls(it.Calls{})
}

// A statement under a setting that SPECTRE cannot evaluate quarantines on either side, naming the setting.
func TestMySQLStatementUnderAnUnknownSettingQuarantines(t *testing.T) {
	const unknown = "time_zone is unknown: UPPER is not evaluated"
	for name, candidateSets := range map[string]bool{"Reference": false, "Candidate": true} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t)
			conn := m.MySQL().ConnectReference()
			if candidateSets {
				conn = m.MySQL().ConnectCandidate()
			}
			executed(t, conn, "SET time_zone = UPPER('+00:00')")

			result, err := conn.Execute(it.InTestRequest(selectMerchantOneOrders))
			if candidateSets {
				assert.Contains(t, err.Error(), "SPECTRE: "+unknown)
			} else {
				assert.NoError(t, err)
				assert.Equal(t, [][]Option[string]{{Some("7"), Some("A")}, {Some("8"), Some("B")}, {Some("9"), Some("C")}}, rowsOf(t, result))
			}
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, ordersRoute, unknown))
		})
	}
}

// executed runs a statement that must succeed on a connection.
func executed(t *testing.T, conn *client.Conn, statement string) *gomysql.Result {
	t.Helper()
	result, err := conn.Execute(statement)
	assert.NoError(t, err)
	return result
}

// The session must read each setting and user variable as the server does, or identical sessions on
// the two sides would differ.
func TestMySQLSessionFollowsTheServer(t *testing.T) {
	m := startOrdersMirror(t)
	for name, statements := range map[string][]string{
		"Fresh":               {},
		"Offset":              {"SET time_zone = '+1:00'"},
		"NegativeOffset":      {"SET time_zone = '-09:30'"},
		"UTC":                 {"SET time_zone = 'utc'"},
		"NamedZone":           {"SET time_zone = 'Australia/Sydney'"},
		"System":              {"SET time_zone = '+01:00'", "SET time_zone = system"},
		"RejectedZone":        {"SET time_zone = '+01:00'", "SET time_zone = 'Mars/Olympus'"},
		"Default":             {"SET time_zone = '+01:00', sql_select_limit = 10", "SET time_zone = DEFAULT, sql_select_limit = DEFAULT"},
		"Rails":               {"SET @@SESSION.sql_mode = CONCAT(CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), ',NO_AUTO_VALUE_ON_ZERO'), @@SESSION.sql_auto_is_null = 0, @@SESSION.wait_timeout = 2147483"},
		"CombinedModes":       {"SET sql_mode = 'ansi,traditional'"},
		"NoModes":             {"SET sql_mode = ''"},
		"Names":               {"SET NAMES utf8 COLLATE utf8_bin"},
		"NamesDefault":        {"SET NAMES latin1"},
		"NamesUTF8MB4":        {"SET default_collation_for_utf8mb4 = utf8mb4_general_ci", "SET NAMES 'UTF8MB4'"},
		"CharacterSets":       {"SET character_set_connection = latin1, collation_server = utf8mb3_bin"},
		"ServerDefault":       {"SET character_set_server = latin1", "SET character_set_server = DEFAULT"},
		"HandshakeDefaults":   {"SET NAMES latin1", "SET collation_connection = DEFAULT, character_set_results = NULL"},
		"CharacterSet":        {"SET CHARACTER SET latin1"},
		"NamesToTheDefault":   {"SET NAMES latin1", "SET NAMES DEFAULT"},
		"CharsetToTheDefault": {"SET CHARACTER SET latin1", "SET CHARACTER SET DEFAULT"},
		"OtherDatabase":       {"USE information_schema", "SET CHARACTER SET latin1"},
		"Booleans":            {"SET foreign_key_checks = OFF, unique_checks = 0, sql_safe_updates = TRUE, sql_notes = 'on'"},
		"Integers":            {"SET sql_select_limit = 10, group_concat_max_len = 4096, div_precision_increment = 8"},
		"Enums":               {"SET default_storage_engine = innodb, updatable_views_with_limit = no, use_secondary_engine = forced"},
		"Locales":             {"SET lc_time_names = 'EN_us', lc_messages = 'fr_fr'"},
		"IntegersBelowTheirBounds": {"SET auto_increment_increment = 0, auto_increment_offset = 0, generated_random_password_length = 0, " +
			"group_concat_max_len = 1, max_heap_table_size = 1, max_join_size = 0, max_points_in_geometry = 0, max_sort_length = 0, " +
			"parser_max_mem_size = 1"},
		"IntegersAboveTheirBounds": {"SET auto_increment_increment = 70000, auto_increment_offset = 70000, cte_max_recursion_depth = 5000000000, " +
			"default_week_format = 9, div_precision_increment = 40, generated_random_password_length = 300, max_points_in_geometry = 2000000, " +
			"max_sort_length = 9000000, max_sp_recursion_depth = 300, max_heap_table_size = 18446744073709551615"},
		"IntegerOffItsBlock":      {"SET max_heap_table_size = 20000"},
		"JoinSize":                {"SET max_join_size = 100"},
		"JoinSizeSetBack":         {"SET max_join_size = 100", "SET max_join_size = DEFAULT"},
		"BigSelectsAfterJoinSize": {"SET max_join_size = 100", "SET sql_big_selects = ON"},
		"LaterAssignments":        {"SET @a = 1", "SET @a = 2, @B = CONCAT(@a, 'x', 2.50), @c = NULL, @e = -5"},
		"TypedVariables":          {"SET @a = 2.50, @b = -1.5e0, @c = 18446744073709551615, @d = -9223372036854775808, @e = @@foreign_key_checks, @f = @@sql_select_limit"},
		"NumberForAName":          {"SET time_zone = '+01:00'", "SET @zone = @@time_zone, @mode = @@sql_mode"},
		"VariableToSetting":       {"SET @zone = '+03:00'", "SET time_zone = @zone, @zone = @@time_zone"},
		"RejectedAssignment":      {"SET time_zone = '+01:00'", "SET time_zone = '+02:00', foreign_key_checks = 'sometimes'"},
		"MissingSetting":          {"SET time_zone = '+01:00', No_Such_Setting = 1", "SET tx_isolation = 'READ-COMMITTED'"},
		"MissingRead":             {"SELECT @@time_zone, @@No_Such_Setting"},
		"Transaction":             {"SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED"},
		"VariableCollations": {"SET collation_connection = utf8mb4_bin", "SET @a = 'A', @b = _latin1'B', @c = N'C'",
			"SET collation_connection = utf8mb4_general_ci", "SET @d = @a, @e = CONCAT(@a, 'x', 1), @f = CONCAT(1, 2), " +
				"@g = CONCAT(CONCAT(@@time_zone, 'x'), 'y'), @h = CONCAT(@b, 'x'), @i = 'I'"},
	} {
		t.Run(name, func(t *testing.T) {
			conn := freshServerConn(t, m)
			state := connectionSession(t, conn)
			for _, statement := range append(statements, "SELECT NOW()") {
				commands := normaliser.NewParser().Parse(statement)
				assert.Equal(t, 1, len(commands), statement)
				_, err := state.Execute(commands[0], func(ran session.Statement) (normaliser.Reply, error) {
					if fails, ok := ran.Fails.Get(); ok {
						_, err := conn.ExecContext(t.Context(), statement)
						assert.Error(t, err)
						assert.Contains(t, err.Error(), fails.Message)
						return fails, nil
					}
					if ran.Kind == session.Data {
						context, ok := ran.Context.Get()
						assert.True(t, ok)
						assert.Equal(t, None[session.UnknownSetting](), ran.Unknown)
						assert.Equal(t, serverContext(t, conn, context), contextText(context))
					}
					if _, err := conn.ExecContext(t.Context(), statement); err != nil {
						return normaliser.Error{Message: err.Error()}, nil //nolint:nilerr // The server's error is the statement's reply.
					}
					return normaliser.OK{}, nil
				})
				assert.NoError(t, err)
			}
		})
	}
}

// A candidate's SET succeeds whatever its value, because the proxy answers it. So each value the session takes
// from one must be one the server would accept and read the same way, or unknown.
func TestMySQLSessionKnowsOnlyValuesTheServerAccepts(t *testing.T) {
	m := startOrdersMirror(t)
	for name, statement := range map[string]string{
		"IntegerString":       "SET sql_select_limit = '10'",
		"IntegerSpaced":       "SET sql_select_limit = ' 10'",
		"BooleanOn":           "SET foreign_key_checks = 'on'",
		"BooleanTrueString":   "SET foreign_key_checks = 'true'",
		"BooleanOneString":    "SET foreign_key_checks = '1'",
		"BooleanSpaced":       "SET foreign_key_checks = ' off'",
		"BooleanTrailing":     "SET foreign_key_checks = 'off '",
		"BooleanTwo":          "SET foreign_key_checks = 2",
		"EnumSpaced":          "SET updatable_views_with_limit = ' no'",
		"EnumTrailing":        "SET updatable_views_with_limit = 'no '",
		"EnumNumber":          "SET updatable_views_with_limit = 0",
		"ModesSpaced":         "SET sql_mode = 'ANSI, TRADITIONAL'",
		"ModesLeading":        "SET sql_mode = ' ANSI'",
		"ModesTrailing":       "SET sql_mode = 'ANSI '",
		"ModesEmptyElement":   "SET sql_mode = 'ANSI,,TRADITIONAL'",
		"ModesTrailingComma":  "SET sql_mode = 'ANSI,'",
		"ModesNumber":         "SET sql_mode = 2",
		"OffsetHighest":       "SET time_zone = '+14:00'",
		"OffsetTooHigh":       "SET time_zone = '+14:01'",
		"OffsetLowest":        "SET time_zone = '-13:59'",
		"OffsetTooLow":        "SET time_zone = '-14:00'",
		"OffsetSpaced":        "SET time_zone = ' +01:00'",
		"OffsetOneDigit":      "SET time_zone = '+1:5'",
		"OffsetNoMinutes":     "SET time_zone = '+01'",
		"OffsetMinusZero":     "SET time_zone = '-00:00'",
		"NamedZoneCase":       "SET time_zone = 'australia/sydney'",
		"SystemSpaced":        "SET time_zone = ' SYSTEM'",
		"CharacterSetSpaced":  "SET character_set_client = ' latin1'",
		"CharacterSetUnknown": "SET character_set_client = 'klingon'",
		"CharacterSetNumber":  "SET character_set_client = 8",
		"WideClient":          "SET character_set_client = utf16",
		"WideNames":           "SET NAMES utf16",
		"NamesOtherCollation": "SET NAMES latin1 COLLATE utf8mb4_bin",
		"CollationSpaced":     "SET collation_connection = ' latin1_bin'",
		"CollationNumber":     "SET collation_connection = 47",
		"LocaleSpaced":        "SET lc_time_names = ' en_US'",
		"LocaleNumber":        "SET lc_time_names = 0",
	} {
		t.Run(name, func(t *testing.T) {
			conn := freshServerConn(t, m)
			state := connectionSession(t, conn)
			_, serverErr := conn.ExecContext(t.Context(), statement)
			commands := normaliser.NewParser().Parse(statement)
			assert.Equal(t, 1, len(commands), statement)
			ran := execute(t, state, commands[0], normaliser.OK{})
			if ran.Kind == session.Unsupported {
				return
			}
			if ran.Fails.Ok() {
				assert.Error(t, serverErr, "the session fails a statement that the server accepts")
				return
			}
			read := execute(t, state, normaliser.NewParser().Parse("SELECT NOW()")[0], normaliser.Rows{})
			if read.Unknown.Ok() {
				return
			}
			assert.NoError(t, serverErr, "the session knows a value that the server rejects")
			context, ok := read.Context.Get()
			assert.True(t, ok)
			assert.Equal(t, serverContext(t, conn, context), contextText(context))
		})
	}
}

// execute runs a command through a session as if it gave reply, and returns how the session saw it.
func execute(t *testing.T, state *session.Session, command normaliser.Command, reply normaliser.Reply) session.Statement {
	t.Helper()
	var ran session.Statement
	_, err := state.Execute(command, func(statement session.Statement) (normaliser.Reply, error) {
		ran = statement
		return reply, nil
	})
	assert.NoError(t, err)
	return ran
}

// connectionSession starts a session as the proxy would for a connection that it has not yet changed.
func connectionSession(t *testing.T, conn *sql.Conn) *session.Session {
	t.Helper()
	var collation uint8
	assert.NoError(t, conn.QueryRowContext(t.Context(),
		"SELECT ID FROM information_schema.COLLATIONS WHERE COLLATION_NAME = @@collation_connection").Scan(&collation))
	database := None[string]()
	assert.NoError(t, conn.QueryRowContext(t.Context(), "SELECT DATABASE()").Scan(&database))
	return session.New(serverDefaults(t, conn), collation, database)
}

// freshServerConn connects to the mirror's database itself, on a connection that no other test used.
func freshServerConn(t *testing.T, m *it.Mirror) *sql.Conn {
	t.Helper()
	conn, err := m.MySQL().Server().Conn(t.Context())
	assert.NoError(t, err)
	t.Cleanup(func() {
		// A bad connection is closed rather than returned to the pool, so its session dies with it.
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		_ = conn.Close()
	})
	return conn
}

// serverDefaults reads the defaults of a connection's server, as the proxy does.
func serverDefaults(t *testing.T, conn *sql.Conn) session.Defaults {
	t.Helper()
	sessionQuery, globalQuery := session.DefaultsQueries()
	read := []map[string]Option[string]{}
	for _, query := range []string{sessionQuery, globalQuery} {
		rows, err := conn.QueryContext(t.Context(), query)
		assert.NoError(t, err)
		settings := map[string]Option[string]{}
		_, listed := described(t, rows)
		for _, row := range listed {
			settings[row[0].Default("")] = row[1]
		}
		read = append(read, settings)
	}
	rows, err := conn.QueryContext(t.Context(), session.SchemasQuery())
	assert.NoError(t, err)
	_, listed := described(t, rows)
	schemas := map[string]session.Schema{}
	for _, row := range listed {
		schemas[row[0].Default("")] = session.Schema{CharacterSet: row[1].Default(""), Collation: row[2].Default("")}
	}
	query, names := session.VariablesQuery(slices.Collect(maps.Keys(read[0])))
	rows, err = conn.QueryContext(t.Context(), query)
	assert.NoError(t, err)
	_, listed = described(t, rows)
	assert.Equal(t, 1, len(listed))
	variables := map[string]session.Variable{}
	for index, name := range names {
		variables[name] = session.Variable{Value: listed[0][index]}
	}
	rows, err = conn.QueryContext(t.Context(), session.CollationsQuery())
	assert.NoError(t, err)
	_, listed = described(t, rows)
	collations := map[string]session.Collation{}
	for _, row := range listed {
		id, err := strconv.ParseUint(row[2].Default(""), 10, 16)
		assert.NoError(t, err)
		width, err := strconv.ParseUint(row[4].Default(""), 10, 32)
		assert.NoError(t, err)
		collations[row[0].Default("")] = session.Collation{
			ID: uint16(id), CharacterSet: row[1].Default(""), Default: row[3] == Some("1"), Width: uint32(width),
		}
	}
	return session.NewDefaults(session.Read{Session: read[0], Global: read[1], Variables: variables, Schemas: schemas, Collations: collations})
}

// textContext is a context as the server reads it as text, with NULL as None, and the collations of its user
// variables, which the server gives a number or NULL as binary.
type textContext struct {
	settings, variables map[string]Option[string]
	collations          map[string]string
}

// contextText returns a context's settings as @@ reads them, and its user variables, as text.
func contextText(context session.Context) textContext {
	text := textContext{settings: map[string]Option[string]{}, variables: map[string]Option[string]{}, collations: map[string]string{}}
	for name, value := range context.Settings {
		text.settings[name] = zoneText(name, value.Read().Text())
	}
	for name, value := range context.Variables {
		text.variables[name], text.collations[name] = value.Text(), "binary"
		if written, isString := value.(session.StringValue); isString {
			text.collations[name] = written.Collation
		}
	}
	return text
}

// serverContext reads from the server the settings and user variables that a context names.
func serverContext(t *testing.T, conn *sql.Conn, context session.Context) textContext {
	t.Helper()
	read := textContext{settings: map[string]Option[string]{}, variables: map[string]Option[string]{}, collations: map[string]string{}}
	for prefix, names := range map[string][]string{"@@SESSION.": slices.Collect(maps.Keys(context.Settings)), "@": slices.Collect(maps.Keys(context.Variables))} {
		into := read.variables
		if prefix == "@@SESSION." {
			into = read.settings
		}
		for _, name := range names {
			rows, err := conn.QueryContext(t.Context(), "SELECT "+prefix+name)
			assert.NoError(t, err)
			_, values := described(t, rows)
			into[name] = values[0][0]
			if prefix == "@@SESSION." {
				into[name] = zoneText(name, values[0][0])
				continue
			}
			rows, err = conn.QueryContext(t.Context(), "SELECT COLLATION(@"+name+")")
			assert.NoError(t, err)
			_, values = described(t, rows)
			read.collations[name] = values[0][0].Default("")
		}
	}
	return read
}

// zoneText writes a time zone in lower case, because the server spells a named zone as it first loaded it.
func zoneText(name string, text Option[string]) Option[string] {
	if zone, ok := text.Get(); ok && name == "time_zone" {
		return Some(strings.ToLower(zone))
	}
	return text
}

// Settings reads pair with nothing, so they need no request ID, and the reference's do not quarantine.
func TestMySQLReferenceSettingsReadsAreNotPaired(t *testing.T) {
	m := startOrdersMirror(t)

	rows, err := m.MySQL().Reference.QueryContext(t.Context(), "SELECT @@session.transaction_isolation AS isolation, 1")
	assert.NoError(t, err)
	_, values := described(t, rows)
	assert.Equal(t, [][]Option[string]{{Some("REPEATABLE-READ"), Some("1")}}, values)

	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	m.ExpectCalls(it.Calls{merchantOneOrdersRoute: 1})
}

// connectorJConnect is the read that Connector/J 9 sends on connect.
const connectorJConnect = "/* mysql-connector-j-9.7.0 (Revision: 0) */SELECT  @@session.auto_increment_increment AS auto_increment_increment, " +
	"@@character_set_client AS character_set_client, @@character_set_connection AS character_set_connection, " +
	"@@character_set_results AS character_set_results, @@character_set_server AS character_set_server, " +
	"@@collation_server AS collation_server, @@collation_connection AS collation_connection, @@init_connect AS init_connect, " +
	"@@interactive_timeout AS interactive_timeout, @@license AS license, @@lower_case_table_names AS lower_case_table_names, " +
	"@@max_allowed_packet AS max_allowed_packet, @@net_write_timeout AS net_write_timeout, " +
	"@@performance_schema AS performance_schema, @@sql_mode AS sql_mode, @@system_time_zone AS system_time_zone, " +
	"@@time_zone AS time_zone, @@transaction_isolation AS transaction_isolation, @@wait_timeout AS wait_timeout"

// The candidate's settings reads are answered from its session as the database would answer them, columns
// included, so each client stack reads what it would from the database.
func TestMySQLCandidateSettingsReadsGetTheDatabasesReply(t *testing.T) {
	m := startOrdersMirror(t)
	for name, test := range map[string]struct {
		// collation is the one that the handshake names, if not the client's default.
		collation  string
		statements []string
		read       string
	}{
		"ConnectorJConnect": {read: connectorJConnect},
		"ConnectorJAfterConnect": {
			statements: []string{"SET character_set_results = NULL", "SET autocommit=1", "SET sql_select_limit=10"},
			read:       "SELECT @@session.transaction_read_only, @@sql_select_limit, @@autocommit, 'ok'",
		},
		"ConnectorJSessionVariables": {
			statements: []string{"SET max_execution_time=1000, innodb_lock_wait_timeout=5, sql_mode='STRICT_ALL_TABLES', " +
				"explicit_defaults_for_timestamp=0, transaction_read_only=1"},
			read: "SELECT @@session.transaction_read_only, @@sql_mode, @@explicit_defaults_for_timestamp",
		},
		"HikariCP": {
			statements: []string{"SET time_zone = '+00:00'", "SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED"},
			read:       "SELECT @@session.transaction_isolation",
		},
		"HikariCPReadOnly": {read: "SELECT @@session.transaction_read_only"},
		"SpringReadOnly": {
			statements: []string{"SET SESSION TRANSACTION READ ONLY"},
			read:       "SELECT @@session.transaction_read_only",
		},
		"HibernateStartup":       {read: "SELECT @@character_set_database, @@sql_mode"},
		"HibernateOtherDatabase": {statements: []string{"USE information_schema"}, read: "SELECT @@character_set_database, @@collation_database"},
		"RailsConnect": {
			statements: []string{"SET NAMES utf8mb4 COLLATE utf8mb4_unicode_ci, " +
				"@@SESSION.sql_mode = CONCAT(CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), ',NO_AUTO_VALUE_ON_ZERO'), @@SESSION.wait_timeout = 2147483"},
			read: "SELECT @@FOREIGN_KEY_CHECKS, @@sql_mode, @@collation_connection",
		},
		"RailsForeignKeyChecks": {statements: []string{"SET FOREIGN_KEY_CHECKS = 0"}, read: "SELECT @@FOREIGN_KEY_CHECKS"},
		"Ping":                  {read: "SELECT 1"},
		"Constants":             {read: "SELECT 1, TRUE, FALSE, 'abc', \"quoted\" AS label, NULL, 9223372036854775807 /* largest */"},
		"Names":                 {statements: []string{"SET NAMES latin1"}, read: "SELECT @@time_zone, @@character_set_client, 'a'"},
		"NamesWithACollation":   {statements: []string{"SET NAMES utf8 COLLATE utf8_bin"}, read: "SELECT @@collation_connection, 'a'"},
		"ResultsInAnotherCharacterSet": {
			statements: []string{"SET character_set_results = latin1"},
			read:       "SELECT @@time_zone, @@character_set_results, 'a'",
		},
		"NullResults":         {statements: []string{"SET character_set_results = NULL"}, read: "SELECT @@time_zone, 'a', @@character_set_results"},
		"HandshakeCollation":  {collation: "latin1_swedish_ci", read: "SELECT @@collation_connection, @@character_set_results, 'a'"},
		"BinaryCollation":     {collation: "utf8mb4_bin", read: "SELECT @@collation_connection, 'a'"},
		"DefaultedSetting":    {statements: []string{"SET time_zone = '+05:00'", "SET time_zone = DEFAULT"}, read: "SELECT @@time_zone"},
		"FromDual":            {statements: []string{"SET sql_select_limit = 5"}, read: "SELECT @@sql_select_limit FROM DUAL"},
		"NoRows":              {statements: []string{"SET sql_select_limit = 0"}, read: "SELECT @@time_zone, 'a'"},
		"PingWithNoRows":      {statements: []string{"SET sql_select_limit = 0"}, read: "SELECT 1 FROM DUAL"},
		"BlockEncryptionMode": {statements: []string{"SET block_encryption_mode = 'AES-256-CBC'"}, read: "SELECT @@block_encryption_mode"},
		"UntouchedSetting":    {read: "SELECT @@max_allowed_packet, @@version_comment, @@innodb_ft_user_stopword_table"},
	} {
		t.Run(name, func(t *testing.T) {
			replies := []settingsReply{}
			for _, connect := range []func(options ...client.Option) *client.Conn{m.MySQL().ConnectReference, m.MySQL().ConnectCandidate} {
				conn := connect(func(c *client.Conn) error {
					if test.collation == "" {
						return nil
					}
					return c.SetCollation(test.collation)
				})
				for _, statement := range test.statements {
					executed(t, conn, statement)
				}
				replies = append(replies, settingsReplyOf(t, executed(t, conn, test.read)))
			}
			assert.Equal(t, replies[0], replies[1])
		})
	}
	m.ExpectCalls(it.Calls{})
}

// A candidate's read of a setting that the database lacks gets the database's error.
func TestMySQLCandidateReadOfAMissingSettingGetsTheDatabasesError(t *testing.T) {
	m := startOrdersMirror(t)
	const read = "SELECT @@time_zone, @@no_such_setting"
	_, referenceErr := m.MySQL().ConnectReference().Execute(read)
	_, candidateErr := m.MySQL().ConnectCandidate().Execute(read)
	expected, isError := errors.AsType[*gomysql.MyError](referenceErr)
	assert.True(t, isError)
	assert.Equal(t, &gomysql.MyError{Code: 1193, State: "HY000", Message: "Unknown system variable 'no_such_setting'"}, expected)
	actual, isError := errors.AsType[*gomysql.MyError](candidateErr)
	assert.True(t, isError)
	assert.Equal(t, expected, actual)
	m.ExpectCalls(it.Calls{})
}

// The candidate's reads of settings that its session cannot give back quarantine, naming the setting.
// The reference's never do, because they reach the database.
func TestMySQLCandidateSettingsReadsThatTheSessionCannotAnswerQuarantine(t *testing.T) {
	for name, test := range map[string]struct {
		statements []string
		read       string
		route      string
		detail     string
	}{
		"Global":           {read: "SELECT @@GLOBAL.time_zone", route: "select @@global.`time_zone`", detail: "time_zone is unknown: global values are not read"},
		"Volatile":         {read: "SELECT @@session.identity", route: "select @@session.`identity`", detail: "identity is unknown: its value depends on the statements run or the time"},
		"IgnoredButSet":    {statements: []string{"SET wait_timeout = 10"}, read: "SELECT @@wait_timeout", route: "select @@`wait_timeout`", detail: "wait_timeout is unknown: the value it was set to is not evaluated"},
		"UnknownValue":     {statements: []string{"SET time_zone = UPPER('+00:00')"}, read: "SELECT @@time_zone", route: "select @@`time_zone`", detail: "time_zone is unknown: UPPER is not evaluated"},
		"UnknownCollation": {statements: []string{"SET collation_connection = UPPER('latin1_bin')"}, read: "SELECT 'a'", route: "select ?", detail: "collation_connection is unknown: UPPER is not evaluated"},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t)
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			for _, statement := range test.statements {
				executed(t, reference, statement)
				executed(t, candidate, statement)
			}
			executed(t, reference, test.read)
			_, err := candidate.Execute(test.read)
			assert.Contains(t, err.Error(), "SPECTRE: "+test.detail)
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, test.route, test.detail))
		})
	}
}

// settingsReply is a reply's columns and values, NULLs included.
type settingsReply struct {
	Fields []gomysql.Field
	Rows   [][]Option[string]
}

func settingsReplyOf(t *testing.T, result *gomysql.Result) settingsReply {
	t.Helper()
	reply := settingsReply{Rows: [][]Option[string]{}}
	for _, field := range result.Fields {
		described := *field
		// Data is the column's packet as received, which the other fields decode.
		described.Data = nil
		reply.Fields = append(reply.Fields, described)
	}
	for row := range result.RowNumber() {
		line := []Option[string]{}
		for column := range result.ColumnNumber() {
			null, err := result.IsNull(row, column)
			assert.NoError(t, err)
			text, err := result.GetString(row, column)
			assert.NoError(t, err)
			if null {
				line = append(line, None[string]())
				continue
			}
			line = append(line, Some(text))
		}
		reply.Rows = append(reply.Rows, line)
	}
	return reply
}

func TestMySQLUnsupportedStatementsQuarantine(t *testing.T) {
	const (
		prepared = "prepared statements are not supported"
		chained  = "AND CHAIN and RELEASE are not supported"
		assigned = "assignments to user variables outside SET are not supported"
		ddl      = "DDL and administrative statements are not supported"
	)
	for name, test := range map[string]struct {
		reference bool
		// setUp runs on the same connection before the statement.
		setUp     []string
		statement string
		detail    string
	}{
		"CandidateShowVariables": {statement: "SHOW VARIABLES LIKE 'sql_mode'", detail: "SHOW VARIABLES is not supported"},
		// The proxy follows it, but a reference's reads are never paired, so the candidate has nothing to match.
		"ReferenceShowVariables":       {reference: true, statement: "SHOW VARIABLES LIKE 'sql_mode'"},
		"CandidateAssignsVariable":     {statement: "SELECT @n := 1", detail: assigned},
		"CandidateCreatesATable":       {statement: "CREATE TABLE scratch (id INT)", detail: ddl},
		"ReferenceCreatesATable":       {reference: true, statement: "CREATE TEMPORARY TABLE scratch (id INT)", detail: ddl},
		"CandidateGrants":              {statement: "GRANT SELECT ON orders TO root", detail: ddl},
		"ReferenceSelectsIntoVariable": {reference: true, statement: "SELECT id INTO @n FROM orders LIMIT 1", detail: assigned},
		"CandidateHintedSettingsRead": {
			statement: "SELECT /*+ SET_VAR(time_zone='+01:00') */ @@session.time_zone", detail: "settings reads with optimiser hints are not supported",
		},
		"ReferenceHintedSettingsRead": {reference: true, statement: "SELECT /*+ SET_VAR(time_zone='+01:00') */ @@session.time_zone"},
		"CandidatePrepare":            {statement: "PREPARE items FROM 'SELECT sku FROM items'", detail: prepared},
		"CandidateExecute":            {statement: "EXECUTE items", detail: prepared},
		"CandidateDeallocate":         {statement: "DEALLOCATE PREPARE items", detail: prepared},
		"ReferencePrepare":            {reference: true, statement: "PREPARE items FROM 'SELECT sku FROM items'", detail: prepared},
		"CandidateCommitAndChain":     {setUp: []string{"BEGIN"}, statement: "COMMIT AND CHAIN", detail: chained},
		"CandidateRollbackRelease":    {setUp: []string{"BEGIN"}, statement: "ROLLBACK RELEASE", detail: chained},
		"ReferenceCommitAndChain":     {reference: true, statement: "COMMIT AND CHAIN", detail: chained},
		"CandidateCompletionType": {
			setUp: []string{"SET completion_type = CHAIN", "BEGIN"}, statement: "COMMIT",
			detail: "completion_type other than NO_CHAIN is not supported",
		},
		"ReferenceCompletionType": {
			reference: true, setUp: []string{"SET completion_type = 'CHAIN'"}, statement: "ROLLBACK",
			detail: "completion_type other than NO_CHAIN is not supported",
		},
		"CandidateSavepointBeforeTheFirstStatement": {
			setUp: []string{"SET autocommit = 0"}, statement: "SAVEPOINT early",
			detail: "savepoints before a transaction's first statement are not supported",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			conn := m.MySQL().ConnectCandidate()
			if test.reference {
				conn = m.MySQL().ConnectReference()
			}
			for _, statement := range test.setUp {
				executed(t, conn, statement)
			}
			_, err := conn.Execute(test.statement)
			if test.reference {
				assert.NoError(t, err)
			} else {
				assert.Contains(t, err.Error(), "SPECTRE: "+test.detail)
			}
			if test.detail == "" {
				// The reference's statement is only forwarded, so the candidate still pairs the statements after it.
				expected := rowsOf(t, executed(t, conn, it.InTestRequest(selectMerchantOneOrders)))
				assert.Equal(t, expected, rowsOf(t, executed(t, m.MySQL().ConnectCandidate(), it.InTestRequest(selectMerchantOneOrders))))
				m.ExpectCalls(it.Calls{})
				return
			}
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "command", test.detail))
		})
	}
}

// The candidate can send text statements, ping, select a database and turn several statements on or off.
// Any other command gets an error, because the proxy cannot answer it.
func TestMySQLCandidateCommandsOtherThanStatementsQuarantine(t *testing.T) {
	for name, test := range map[string]struct {
		code      byte
		arguments string
		detail    string
	}{
		"FieldList":         {code: gomysql.COM_FIELD_LIST, arguments: "orders\x00", detail: "column listings are not supported"},
		"PreparedStatement": {code: gomysql.COM_STMT_PREPARE, arguments: "SELECT sku FROM items", detail: "prepared statements are not supported"},
		"Statistics":        {code: gomysql.COM_STATISTICS, detail: "command is not supported"},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))

			assert.Equal(t, gomysql.ERR_HEADER, command(t, m.MySQL().ConnectCandidate(), test.code, []byte(test.arguments)...))
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "command", test.detail))
		})
	}
}

// Each statement of a command pairs on its own, so one side may send in one command what the
// other sends in several, in another order.
func TestMySQLStatementsOfOneCommandPairOnTheirOwn(t *testing.T) {
	const selectSKU = "SELECT sku FROM items WHERE id = 3"
	for name, test := range map[string]struct{ referenceTogether bool }{
		"ReferenceTogether": {referenceTogether: true},
		"CandidateTogether": {referenceTogether: false},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			together := func(database *sql.DB) [][][]Option[string] {
				return resultSets(t, database, it.InTestRequest(selectMerchantOneOrders+"; "+selectSKU))
			}
			apart := func(database *sql.DB) [][][]Option[string] {
				_, sku := queried(t, database, selectSKU)
				_, orders := queried(t, database, selectMerchantOneOrders)
				return [][][]Option[string]{orders, sku}
			}
			referenceSends, candidateSends := apart, together
			if test.referenceTogether {
				referenceSends, candidateSends = together, apart
			}

			expected := referenceSends(m.MySQL().Reference)
			assert.Equal(t, [][][]Option[string]{
				{{Some("7"), Some("A")}, {Some("8"), Some("B")}, {Some("9"), Some("C")}},
				{{Some("pear")}},
			}, expected)
			assert.Equal(t, expected, candidateSends(m.MySQL().Candidate))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// Each statement reads under the SQL mode that its connection has when it runs, so statements that mean the
// same under it pair, even after a command's statement that sets the mode.
func TestMySQLStatementsReadUnderTheirConnectionsSQLMode(t *testing.T) {
	const (
		setModes = "SET sql_mode = CONCAT(@@sql_mode, ',ANSI_QUOTES,PIPES_AS_CONCAT')"
		quoted   = `SELECT "id", "label" FROM "orders" WHERE "merchant_id" = 1 AND "label" <> 'D' || '' ORDER BY "id"`
		plain    = "SELECT `id`, `label` FROM `orders` WHERE `merchant_id` = 1 AND `label` <> CONCAT('D', '') ORDER BY `id`"
	)
	for name, test := range map[string]struct{ referenceTogether, candidateTogether bool }{
		"Apart":             {},
		"ReferenceTogether": {referenceTogether: true},
		"CandidateTogether": {candidateTogether: true},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			sends := func(database *sql.DB, together bool, selection string) [][]Option[string] {
				conn, err := database.Conn(t.Context())
				assert.NoError(t, err)
				t.Cleanup(func() { _ = conn.Close() })
				if together {
					sets := resultSets(t, conn, it.InTestRequest(setModes+"; "+selection))
					return sets[len(sets)-1]
				}
				_, err = conn.ExecContext(t.Context(), setModes)
				assert.NoError(t, err)
				_, rows := queried(t, conn, selection)
				return rows
			}

			// The side that sends its statements together writes them with double quotes and ||.
			referenceSelects, candidateSelects := quoted, plain
			if test.candidateTogether {
				referenceSelects, candidateSelects = plain, quoted
			}

			expected := sends(m.MySQL().Reference, test.referenceTogether, referenceSelects)
			assert.Equal(t, [][]Option[string]{{Some("7"), Some("A")}, {Some("8"), Some("B")}, {Some("9"), Some("C")}}, expected)
			assert.Equal(t, expected, sends(m.MySQL().Candidate, test.candidateTogether, candidateSelects))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// Statements that read only under their connection's SQL mode pair with others that mean the same under it.
func TestMySQLStatementsUnderOtherSQLModesPair(t *testing.T) {
	for name, test := range map[string]struct{ mode, reference, candidate string }{
		// A backslash is only a character, so '\' is a whole string.
		"NoBackslashEscapes": {
			mode:      "NO_BACKSLASH_ESCAPES",
			reference: `SELECT id, label FROM orders WHERE merchant_id = 1 AND label <> '\' ORDER BY id`,
			candidate: `SELECT id, label FROM orders WHERE merchant_id = 1 AND label <> "\" ORDER BY id`,
		},
		// NOT binds as tightly as !, so both negate 1 rather than the BETWEEN.
		"HighNotPrecedence": {
			mode:      "HIGH_NOT_PRECEDENCE",
			reference: "SELECT id, label FROM orders WHERE merchant_id = 1 AND NOT 1 BETWEEN -5 AND 5 ORDER BY id",
			candidate: "SELECT id, label FROM orders WHERE merchant_id = 1 AND !1 BETWEEN -5 AND 5 ORDER BY id",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			for _, conn := range []*client.Conn{reference, candidate} {
				executed(t, conn, "SET sql_mode = CONCAT(@@sql_mode, ',"+test.mode+"')")
			}

			expected := rowsOf(t, executed(t, reference, it.InTestRequest(test.reference)))
			assert.Equal(t, [][]Option[string]{{Some("7"), Some("A")}, {Some("8"), Some("B")}, {Some("9"), Some("C")}}, expected)
			assert.Equal(t, expected, rowsOf(t, executed(t, candidate, it.InTestRequest(test.candidate))))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// A service's account rarely may change the server's settings, so a SET GLOBAL quarantines the candidate.
func TestMySQLCandidateGlobalSetQuarantines(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))

	_, err := m.MySQL().ConnectCandidate().Execute(it.InTestRequest("SET GLOBAL innodb_print_all_deadlocks = OFF"))
	assert.Contains(t, err.Error(), "SPECTRE: SET GLOBAL is not supported")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "command", "SET GLOBAL is not supported"))
}

// Settings that the session cannot follow quarantine the candidate once a statement runs under them.
func TestMySQLSettingsTheSessionCannotFollowQuarantine(t *testing.T) {
	for name, test := range map[string]struct{ set, detail string }{
		"UnlistedSetting": {
			set: "SET select_into_buffer_size = 131072", detail: "select_into_buffer_size is unknown: select_into_buffer_size is not a setting SPECTRE compares",
		},
		"SQLMode": {set: "SET sql_mode = UPPER('ansi_quotes')", detail: "sql_mode is unknown: UPPER is not evaluated"},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			candidate := m.MySQL().ConnectCandidate()
			executed(t, candidate, test.set)

			_, err := candidate.Execute(it.InTestRequest(selectMerchantOneOrders))
			assert.Contains(t, err.Error(), "SPECTRE: "+test.detail)
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, ordersRoute, test.detail))
		})
	}
}

// The candidate's SET of a variable that the server lacks fails as the reference's does, and changes nothing.
func TestMySQLSetsOfMissingVariablesFail(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	const set = "SET time_zone = '+01:00', No_Such_Setting = 1"

	_, referenceErr := m.MySQL().ConnectReference().Execute(set)
	candidate := m.MySQL().ConnectCandidate()
	_, candidateErr := candidate.Execute(set)

	assert.Error(t, referenceErr)
	assert.EqualError(t, candidateErr, referenceErr.Error())
	assert.Equal(t, [][]Option[string]{{Some("SYSTEM")}}, rowsOf(t, executed(t, candidate, "SELECT @@time_zone")))
	m.ExpectCalls(it.Calls{})
}

// The database runs no statement of a command after one that fails, and neither does the candidate.
func TestMySQLStatementsAfterAFailedStatementDoNotRun(t *testing.T) {
	const statements = "SELECT sku FROM items WHERE id = 3; SELECT id FROM missing; UPDATE items SET quantity = 9 WHERE id = 3"
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))

	_, referenceErr := m.MySQL().Reference.ExecContext(t.Context(), it.InTestRequest(statements))
	_, candidateErr := m.MySQL().Candidate.ExecContext(t.Context(), it.InTestRequest(statements))

	assert.Error(t, referenceErr)
	assert.EqualError(t, candidateErr, referenceErr.Error())
	m.ExpectCalls(it.Calls{})
	m.MySQL().ExpectStatements(map[string]uint64{
		"SELECT `sku` FROM `items` WHERE `id` = ?": 1, "SELECT `id` FROM `missing`": 1,
	})
}

// Rails and Spring start READ COMMITTED transactions differently, and neither start is paired.
//
// Rails starts one in one command or two, and Spring sets the session's isolation and turns autocommit off.
func TestMySQLTransactionsPairHoweverTheyStart(t *testing.T) {
	for name, test := range map[string]struct {
		railsIsReference bool
		combined         bool
	}{
		"RailsReferenceInOneCommand":  {railsIsReference: true, combined: true},
		"RailsReferenceInTwoCommands": {railsIsReference: true},
		"RailsCandidateInOneCommand":  {combined: true},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			connectRails, connectSpring := m.MySQL().ConnectCandidate, m.MySQL().ConnectReference
			if test.railsIsReference {
				connectRails, connectSpring = connectSpring, connectRails
			}
			railsConn := connectRails(func(conn *client.Conn) error {
				if test.combined {
					return conn.SetCapability(gomysql.CLIENT_MULTI_STATEMENTS)
				}
				return nil
			})
			springConn := connectSpring()
			rails := func() [][]Option[string] { return railsOrders(t, railsConn, test.combined) }
			spring := func() [][]Option[string] { return springOrders(t, springConn) }

			reference, candidate := spring, rails
			if test.railsIsReference {
				reference, candidate = rails, spring
			}
			expected := reference()
			assert.Equal(t, [][]Option[string]{{Some("7"), Some("A")}, {Some("8"), Some("B")}, {Some("9"), Some("C")}}, expected)
			assert.Equal(t, expected, candidate())
			m.ExpectCalls(it.Calls{})
		})
	}
}

// ping is a step of a client stack's session that pings the server instead of sending a statement.
const ping = "ping"

// Each client stack's session, as it sets it up and changes it around its statements, pairs with
// itself: every statement is followed, and each data statement pairs with the reference's.
func TestMySQLClientStacksSessionsPair(t *testing.T) {
	selectOrders, selectSKU := it.InTestRequest(selectMerchantOneOrders), it.InTestRequest("SELECT sku FROM items WHERE id = 3")
	for name, steps := range map[string][]string{
		"RailsConnect": {
			"SET NAMES utf8mb4 COLLATE utf8mb4_unicode_ci, @@SESSION.sql_mode = CONCAT(CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), " +
				"',NO_AUTO_VALUE_ON_ZERO'), @@SESSION.wait_timeout = 2147483",
			it.InTestRequest("SHOW FULL FIELDS FROM `orders`"), selectOrders,
		},
		"RailsForeignKeyChecks": {"SELECT @@FOREIGN_KEY_CHECKS", "SET FOREIGN_KEY_CHECKS = 0", selectSKU, "SET FOREIGN_KEY_CHECKS = 1", selectOrders},
		"ConnectorJConnect": {
			connectorJConnect, "SET character_set_results = NULL", "SET autocommit=1",
			"SET max_execution_time=1000, innodb_lock_wait_timeout=5, sql_mode='STRICT_TRANS_TABLES,NO_ENGINE_SUBSTITUTION', " +
				"explicit_defaults_for_timestamp=1, transaction_read_only=0",
			selectOrders,
		},
		"HikariCP": {
			"SET time_zone = '+00:00'", "SELECT @@session.transaction_read_only", "SELECT @@session.transaction_isolation", ping,
			selectOrders, "SET SESSION TRANSACTION ISOLATION LEVEL REPEATABLE READ", selectSKU,
		},
		"Hibernate": {"SELECT @@character_set_database, @@sql_mode", "SET autocommit=0", selectOrders, selectSKU, "COMMIT", "SET autocommit=1"},
		"SpringReadOnly": {
			"SET SESSION TRANSACTION READ ONLY", "SET autocommit=0", selectOrders, "COMMIT", "SET autocommit=1",
			"SET SESSION TRANSACTION READ WRITE", selectSKU,
		},
		"ConnectorJMaxRows": {"SET sql_select_limit=2", selectOrders, "SET sql_select_limit=DEFAULT", selectOrders},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			sides := [][][][]Option[string]{}
			for _, conn := range []*client.Conn{m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()} {
				replies := [][][]Option[string]{}
				for _, step := range steps {
					if step == ping {
						assert.NoError(t, conn.Ping())
						continue
					}
					replies = append(replies, rowsOf(t, executed(t, conn, step)))
				}
				sides = append(sides, replies)
			}
			assert.Equal(t, sides[0], sides[1])
			m.ExpectCalls(it.Calls{})
		})
	}
}

// Different statements that reach the same session pair, however each stack writes them.
func TestMySQLSessionsReachedOtherwisePair(t *testing.T) {
	for name, test := range map[string]struct {
		// collation is the one that the candidate's handshake names, if not the client's default.
		collation            string
		reference, candidate []string
	}{
		"NamesOrHandshake": {
			reference: []string{"SET NAMES utf8mb4 COLLATE utf8mb4_unicode_ci"}, collation: "utf8mb4_unicode_ci",
		},
		"SQLModeWrittenOtherwise": {
			reference: []string{"SET @@SESSION.sql_mode = CONCAT(CONCAT(@@sql_mode, ',STRICT_ALL_TABLES'), ',NO_AUTO_VALUE_ON_ZERO')"},
			candidate: []string{"SET sql_mode = 'no_auto_value_on_zero,STRICT_ALL_TABLES,ONLY_FULL_GROUP_BY,STRICT_TRANS_TABLES," +
				"NO_ZERO_IN_DATE,NO_ZERO_DATE,ERROR_FOR_DIVISION_BY_ZERO,NO_ENGINE_SUBSTITUTION,STRICT_ALL_TABLES'"},
		},
		"BooleansWrittenOtherwise": {
			reference: []string{"SET FOREIGN_KEY_CHECKS = 0, sql_safe_updates = ON"},
			candidate: []string{"SET @@foreign_key_checks = FALSE", "SET SESSION sql_safe_updates = 'on'"},
		},
		"SetAndSetBack": {
			candidate: []string{"SET time_zone = '+05:00', sql_select_limit = 5", "SET time_zone = DEFAULT, sql_select_limit = DEFAULT"},
		},
		"ThroughAVariable": {
			reference: []string{"SET @zone = '+02:00'", "SET time_zone = '+02:00'"},
			candidate: []string{"SET @zone = '+02:00'", "SET time_zone = @zone"},
		},
		// SET CHARACTER SET gives the connection the database's character set and collation, which SET NAMES names.
		"CharacterSetOrNames": {
			reference: []string{"SET CHARACTER SET latin1"},
			candidate: []string{"SET NAMES utf8mb4 COLLATE utf8mb4_0900_ai_ci", "SET character_set_client = latin1, character_set_results = latin1"},
		},
		"IgnoredSettingsDiffer": {
			reference: []string{"SET wait_timeout = 100, max_execution_time = 1000"},
			candidate: []string{"SET optimizer_switch = 'index_merge=off', innodb_lock_wait_timeout = 5"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference := m.MySQL().ConnectReference()
			candidate := m.MySQL().ConnectCandidate(func(c *client.Conn) error {
				if test.collation == "" {
					return nil
				}
				return c.SetCollation(test.collation)
			})
			for _, statement := range test.reference {
				executed(t, reference, statement)
			}
			for _, statement := range test.candidate {
				executed(t, candidate, statement)
			}

			expected := rowsOf(t, executed(t, reference, it.InTestRequest(selectMerchantOneOrders)))
			assert.Equal(t, expected, rowsOf(t, executed(t, candidate, it.InTestRequest(selectMerchantOneOrders))))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// railsOrders reads merchant one's orders in a READ COMMITTED transaction, as Rails starts one.
func railsOrders(t *testing.T, conn *client.Conn, combined bool) [][]Option[string] {
	t.Helper()
	const isolation = "SET TRANSACTION ISOLATION LEVEL READ COMMITTED"
	if combined {
		_, err := conn.ExecuteMultiple(isolation+"; BEGIN", func(_ *gomysql.Result, err error) { assert.NoError(t, err) })
		assert.NoError(t, err)
	} else {
		for _, statement := range []string{isolation, "BEGIN"} {
			_, err := conn.Execute(statement)
			assert.NoError(t, err)
		}
	}
	orders, err := conn.Execute(it.InTestRequest(selectMerchantOneOrders))
	assert.NoError(t, err)
	_, err = conn.Execute("COMMIT")
	assert.NoError(t, err)
	return rowsOf(t, orders)
}

// springOrders reads merchant one's orders in a READ COMMITTED transaction, as Spring starts one.
func springOrders(t *testing.T, conn *client.Conn) [][]Option[string] {
	t.Helper()
	var orders *gomysql.Result
	for _, statement := range []string{
		"SET SESSION TRANSACTION ISOLATION LEVEL READ COMMITTED", "SET autocommit=0", it.InTestRequest(selectMerchantOneOrders), "COMMIT", "SET autocommit=1",
	} {
		result, err := conn.Execute(statement)
		assert.NoError(t, err)
		if statement == it.InTestRequest(selectMerchantOneOrders) {
			orders = result
		}
	}
	return rowsOf(t, orders)
}

// The candidate refuses several statements in one command unless it turned them on, as the database does.
func TestMySQLCandidateSendsSeveralStatementsOnlyOnceTurnedOn(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	candidate := m.MySQL().ConnectCandidate()

	_, err := candidate.Execute("SET @a = 1; SET @b = 2")
	assert.Contains(t, err.Error(), "ERROR 1064")
	assert.Equal(t, gomysql.EOF_HEADER, command(t, candidate, gomysql.COM_SET_OPTION, gomysql.MYSQL_OPTION_MULTI_STATEMENTS_ON, 0))
	results := 0
	_, err = candidate.ExecuteMultiple("SET @a = 1; SET @b = 2", func(_ *gomysql.Result, err error) {
		assert.NoError(t, err)
		results++
	})
	assert.NoError(t, err)
	assert.Equal(t, 2, results)
	assert.Equal(t, gomysql.EOF_HEADER, command(t, candidate, gomysql.COM_SET_OPTION, gomysql.MYSQL_OPTION_MULTI_STATEMENTS_OFF, 0))
	_, err = candidate.Execute("SET @a = 1; SET @b = 2")
	assert.Contains(t, err.Error(), "ERROR 1064")
	m.ExpectCalls(it.Calls{})
}

// The candidate reads another order's items than the reference read for the same request,
// so egress reports how the two statements differ, without their values.
func TestMySQLCandidateStatementWithOtherValuesDiverges(t *testing.T) {
	m := startOrdersMirror(t)

	_, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	_, err = selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 9)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(model.QuarantineReason{
		Kind:        model.QuarantineDivergent,
		Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: itemsRoute}),
		Differences: []model.Difference{{Path: "$.key.statement", Change: model.ChangeChanged, Count: 1}},
	})
}

func TestMySQLReferenceRepliesBeyondTheSavedSizeQuarantine(t *testing.T) {
	m := startOrdersMirror(t, it.MySQLSavedRepliesBytes(64))

	// The reference is answered in full, although the proxy has no room to save its replies.
	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineCapacity, ordersRoute, "saved reference replies exceed the MySQL saved replies size"))
}

func TestMySQLCandidateWritesReplayTheReferenceReplies(t *testing.T) {
	m := startOrdersMirror(t)

	reference, err := addItem(t.Context(), m.MySQL().Reference)
	assert.NoError(t, err)
	// The same write would break the primary key if it reached the database.
	candidate, err := addItem(t.Context(), m.MySQL().Candidate)
	assert.NoError(t, err)
	assert.Equal(t, int64(1), reference)
	assert.Equal(t, reference, candidate)
	m.MySQL().ExpectStatements(map[string]uint64{
		"START TRANSACTION": 1,
		"INSERT INTO `items` ( `id` , `order_id` , `sku` , `quantity` ) VALUES (...)": 1,
		"COMMIT": 1,
	})
}

// Two transactions each add an order for merchant 3, then read only their own uncommitted
// order. The candidate's run in the other order, and each still reads its own.
func TestMySQLCandidateTransactionsReadTheirOwnReferenceTransaction(t *testing.T) {
	const selectOrders = "SELECT id, label FROM orders WHERE merchant_id = 3 ORDER BY id"
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	insert := func(transaction *sql.Tx, id int, label string) {
		_, err := transaction.ExecContext(t.Context(), it.InTestRequest("INSERT INTO orders (id, merchant_id, label) VALUES (?, 3, ?)"), id, label)
		assert.NoError(t, err)
	}

	first, second := begin(t, m.MySQL().Reference), begin(t, m.MySQL().Reference)
	insert(first, 100, "first")
	insert(second, 200, "second")
	_, firstOrders := queried(t, first, selectOrders)
	_, secondOrders := queried(t, second, selectOrders)
	commit(t, first)
	commit(t, second)
	assert.Equal(t, [][]Option[string]{{Some("100"), Some("first")}}, firstOrders)
	assert.Equal(t, [][]Option[string]{{Some("200"), Some("second")}}, secondOrders)

	// The second request's transaction reads first, as the first's did on the reference.
	candidateSecond, candidateFirst := begin(t, m.MySQL().Candidate), begin(t, m.MySQL().Candidate)
	insert(candidateSecond, 200, "second")
	insert(candidateFirst, 100, "first")
	_, candidateSecondOrders := queried(t, candidateSecond, selectOrders)
	_, candidateFirstOrders := queried(t, candidateFirst, selectOrders)
	commit(t, candidateSecond)
	commit(t, candidateFirst)
	assert.Equal(t, secondOrders, candidateSecondOrders)
	assert.Equal(t, firstOrders, candidateFirstOrders)
	m.ExpectCalls(it.Calls{})
}

// Settings reads pair with nothing, so a transaction that reads settings pairs with one that does not.
func TestMySQLSettingsReadsInTransactionsPairNothing(t *testing.T) {
	for name, candidateReads := range map[string]bool{"ReferenceReads": false, "CandidateReads": true} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			inTransaction := func(conn *client.Conn, reads bool) [][]Option[string] {
				executed(t, conn, "BEGIN")
				if reads {
					executed(t, conn, "SELECT @@session.transaction_read_only")
				}
				orders := rowsOf(t, executed(t, conn, it.InTestRequest(selectMerchantOneOrders)))
				if reads {
					executed(t, conn, "SELECT @@session.transaction_isolation, 1")
				}
				executed(t, conn, "COMMIT")
				return orders
			}

			expected := inTransaction(m.MySQL().ConnectReference(), !candidateReads)
			assert.Equal(t, expected, inTransaction(m.MySQL().ConnectCandidate(), candidateReads))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// A SET statement pairs with nothing, so when it starts a transaction's work, the transaction's
// first paired statement still opens the transaction's pairing on both sides.
func TestMySQLSetStatementsDoNotOpenTransactionsPairing(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	inTransaction := func(database *sql.DB) [][]Option[string] {
		transaction := begin(t, database)
		_, err := transaction.ExecContext(t.Context(), "SET @mark = 1")
		assert.NoError(t, err)
		_, orders := queried(t, transaction, selectMerchantOneOrders)
		commit(t, transaction)
		return orders
	}

	assert.Equal(t, inTransaction(m.MySQL().Reference), inTransaction(m.MySQL().Candidate))
	m.ExpectCalls(it.Calls{})
}

// The reference reads merchant 1's orders on their own, then in a transaction; the
// candidate runs its transaction first, which still pairs with the reference's transaction.
func TestMySQLCandidateTransactionsPairOnlyWithReferenceTransactions(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	inTransaction := func(database *sql.DB) {
		transaction := begin(t, database)
		queried(t, transaction, selectMerchantOneOrders)
		commit(t, transaction)
	}

	queried(t, m.MySQL().Reference, selectMerchantOneOrders)
	inTransaction(m.MySQL().Reference)
	inTransaction(m.MySQL().Candidate)
	queried(t, m.MySQL().Candidate, selectMerchantOneOrders)

	m.ExpectCalls(it.Calls{})
}

// A driver ends a transaction that did no work without naming a request, so the ending pairs nothing on either side.
func TestMySQLEmptyTransactionsPairNothing(t *testing.T) {
	for name, end := range map[string]func(transaction *sql.Tx) error{"Commit": (*sql.Tx).Commit, "Rollback": (*sql.Tx).Rollback} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			assert.NoError(t, end(begin(t, m.MySQL().Reference)))
			assert.NoError(t, end(begin(t, m.MySQL().Candidate)))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// A transaction belongs to one request, so a statement in it that names another quarantines the candidate,
// whichever side sends it and even if it pairs nothing. A SET statement names the transaction's request without being paired.
func TestMySQLTransactionThatNamesAnotherRequestQuarantines(t *testing.T) {
	for name, test := range map[string]struct {
		candidate bool
		statement string
		route     string
	}{
		"Reference":    {statement: "SELECT id FROM orders", route: "select `id` from `orders`"},
		"Candidate":    {candidate: true, statement: "SELECT id FROM orders", route: "select `id` from `orders`"},
		"ReferenceSet": {statement: "SET @other = 1", route: "set @`other`=?"},
		"CandidateSet": {candidate: true, statement: "SET @other = 1", route: "set @`other`=?"},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			database := m.MySQL().Reference
			if test.candidate {
				database = m.MySQL().Candidate
			}
			transaction := begin(t, database)
			_, err := transaction.ExecContext(t.Context(), it.InTestRequest("SET @mark = 1"))
			assert.NoError(t, err)
			_, err = transaction.ExecContext(t.Context(), it.InRequest(typeid.Must(typeid.New[engine.RequestID]()), test.statement))
			assert.Equal(t, test.candidate, err != nil)
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantinePairing, test.route, "transaction carries conflicting SPECTRE request IDs"))
		})
	}
}

// A shadowed run's ID is the request ID of all of its work, as one that ingress gives is, so the
// statements each side runs for the run pair with each other.
func TestMySQLStatementsOfARunPairByItsRequestID(t *testing.T) {
	const selectOrders = "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService), it.Events(), it.Scripts(`
		import { ingress } from "spectre";

		interface RefreshOrders { merchant: number }

		ingress.event("jobs/refresh-orders").match<RefreshOrders>();
	`))
	runs := m.Events().Receive()
	requestID := m.Events().Start("jobs/refresh-orders", `{"merchant":1}`)
	assert.Equal(t, requestID.String(), it.NextRun(t, runs).RunID)
	inRun := func(database *sql.DB) [][]Option[string] {
		rows, err := database.QueryContext(t.Context(), it.InRequest(requestID, selectOrders))
		assert.NoError(t, err)
		_, orders := described(t, rows)
		return orders
	}

	assert.Equal(t, inRun(m.MySQL().Reference), inRun(m.MySQL().Candidate))
	m.ExpectCalls(it.Calls{})
}

// A job the candidate does not run, here because it has no run stream open, still gets a run ID. The
// reference's statements for it carry that ID and pass through, so no candidate statement can pair with them.
func TestMySQLStatementsOfAnUnshadowedRunPassThrough(t *testing.T) {
	m := startOrdersMirror(t, it.Events(), it.Scripts(`
		import { ingress } from "spectre";

		interface RefreshOrders { merchant: number }

		ingress.event("jobs/refresh-orders").match<RefreshOrders>();
	`))
	requestID := m.Events().Start("jobs/refresh-orders", `{"merchant":1}`)
	inRun := func(statement string) string { return it.InRequest(requestID, statement) }
	_, err := selectItemsOf(t.Context(), m.MySQL().Reference, inRun, 7)
	assert.NoError(t, err)

	_, err = selectItemsOf(t.Context(), m.MySQL().Candidate, inRun, 7)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute, "no matching reference request within 500ms"))
}

// A pool resets the reference's connection between requests, which ends its transaction and turns
// autocommit back on, so the statement after the reset pairs outside any transaction, as the candidate's does.
func TestMySQLReferenceConnectionResetEndsItsTransaction(t *testing.T) {
	const selectOrders = "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	// The reset also returns the session's settings and user variables to a fresh connection's.
	const setUp = "SET autocommit = 0, time_zone = '+05:00', @mark = 1"
	reference := m.MySQL().ConnectReference()
	_, err := reference.Execute(setUp)
	assert.NoError(t, err)
	_, err = reference.Execute(it.InTestRequest(selectOrders))
	assert.NoError(t, err)
	assert.Equal(t, gomysql.OK_HEADER, command(t, reference, gomysql.COM_RESET_CONNECTION))
	_, err = reference.Execute(it.InTestRequest(selectOrders))
	assert.NoError(t, err)

	// Both sides connect with go-mysql, so their sessions start with the same character set.
	transaction := m.MySQL().ConnectCandidate()
	executed(t, transaction, setUp)
	executed(t, transaction, it.InTestRequest(selectOrders))
	executed(t, m.MySQL().ConnectCandidate(), it.InTestRequest(selectOrders))
	m.ExpectCalls(it.Calls{})
}

// A candidate that resets its connection, as the reference did, is answered with an OK, and its session and
// transaction start afresh, so the statement after the reset pairs outside any transaction.
func TestMySQLCandidateConnectionResetPairsWithTheReferences(t *testing.T) {
	const (
		selectOrders = "SELECT id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
		setUp        = "SET autocommit = 0, time_zone = '+05:00', @mark = 1"
	)
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	for _, connection := range []*client.Conn{m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()} {
		executed(t, connection, setUp)
		executed(t, connection, it.InTestRequest(selectOrders))
		assert.Equal(t, gomysql.OK_HEADER, command(t, connection, gomysql.COM_RESET_CONNECTION))
		executed(t, connection, it.InTestRequest(selectOrders))
	}
	m.ExpectCalls(it.Calls{})
}

// A statement that commits the open transaction pairs with a COMMIT.
func TestMySQLImplicitCommitsPairWithCommits(t *testing.T) {
	selectOrders := it.InTestRequest(selectMerchantOneOrders)
	for name, test := range map[string]struct{ reference, candidate []string }{
		"Autocommit": {
			reference: []string{"SET autocommit = 0", selectOrders, "SET autocommit = 1"},
			candidate: []string{"SET autocommit = 0", selectOrders, "COMMIT"},
		},
		"Begin": {
			reference: []string{"BEGIN", selectOrders, "BEGIN", selectOrders, "COMMIT"},
			candidate: []string{"BEGIN", selectOrders, "COMMIT", "START TRANSACTION", selectOrders, "COMMIT"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			for _, statement := range test.reference {
				executed(t, reference, statement)
			}
			for _, statement := range test.candidate {
				executed(t, candidate, statement)
			}
			m.ExpectCalls(it.Calls{})
		})
	}
}

// A transaction's ending pairs by whether it commits or rolls back, so a COMMIT never pairs with a ROLLBACK.
func TestMySQLCandidateTransactionWithAnotherEndingDoesNotPair(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
	for _, conn := range []*client.Conn{reference, candidate} {
		executed(t, conn, "BEGIN")
		executed(t, conn, it.InTestRequest(selectMerchantOneOrders))
	}
	failed := make(chan error, 1)
	go func() {
		_, err := candidate.Execute("COMMIT")
		failed <- err
	}()
	// The candidate waits for its match window first, so it gives up before the reference's ending does.
	time.Sleep(100 * time.Millisecond)
	executed(t, reference, "ROLLBACK")

	assert.Contains(t, (<-failed).Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, "COMMIT", "no matching reference request within 500ms"))
}

// Transaction endings and savepoints outside any transaction do nothing, so they pair with nothing.
func TestMySQLEndingsOutsideTransactionsPairNothing(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	candidate := m.MySQL().ConnectCandidate()
	for _, statement := range []string{"COMMIT", "ROLLBACK", "SAVEPOINT outside", it.InTestRequest("COMMIT")} {
		executed(t, candidate, statement)
	}
	m.ExpectCalls(it.Calls{})
}

// Client stacks name savepoints their own way, so savepoints pair by their depth in the transaction.
func TestMySQLSavepointsPairByDepth(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	inTransaction := func(conn *client.Conn, savepoint string) {
		for _, statement := range []string{
			"BEGIN", it.InTestRequest(selectMerchantOneOrders), "SAVEPOINT " + savepoint, it.InTestRequest(selectMerchantOneOrders),
			"ROLLBACK TO SAVEPOINT " + savepoint, "RELEASE SAVEPOINT " + savepoint, "COMMIT",
		} {
			executed(t, conn, statement)
		}
	}
	inTransaction(m.MySQL().ConnectReference(), "active_record_1")
	inTransaction(m.MySQL().ConnectCandidate(), "sp_1")
	m.ExpectCalls(it.Calls{})
}

// A candidate transaction started with other characteristics diverges, naming the characteristic.
func TestMySQLCandidateTransactionWithOtherCharacteristicsDiverges(t *testing.T) {
	for name, test := range map[string]struct {
		reference []string
		path      string
	}{
		"ReadOnly":           {reference: []string{"START TRANSACTION READ ONLY"}, path: "$.context.characteristics.readOnly"},
		"ConsistentSnapshot": {reference: []string{"START TRANSACTION WITH CONSISTENT SNAPSHOT"}, path: "$.context.characteristics.consistentSnapshot"},
		"NextIsolation": {
			reference: []string{"SET TRANSACTION ISOLATION LEVEL SERIALIZABLE", "BEGIN"}, path: "$.context.characteristics.isolation",
		},
		"NextReadOnly": {reference: []string{"SET @@transaction_read_only = ON", "BEGIN"}, path: "$.context.characteristics.readOnly"},
		// Without @@, the setting is the session's, so it holds for every later transaction.
		"SessionIsolation": {
			reference: []string{"SET transaction_isolation = 'SERIALIZABLE'", "BEGIN", "COMMIT", "BEGIN"}, path: "$.context.characteristics.isolation",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			for _, statement := range test.reference {
				executed(t, reference, statement)
			}
			executed(t, reference, it.InTestRequest(selectMerchantOneOrders))
			executed(t, candidate, "BEGIN")

			_, err := candidate.Execute(it.InTestRequest(selectMerchantOneOrders))
			assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
			m.ExpectQuarantine(model.QuarantineReason{
				Kind:        model.QuarantineDivergent,
				Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: ordersRoute}),
				Differences: []model.Difference{{Path: test.path, Change: model.ChangeChanged, Count: 1}},
			})
		})
	}
}

// A SET TRANSACTION, or a transaction setting written with @@ and no scope, holds for the next transaction
// only, so the transaction after it pairs with one that never set it.
func TestMySQLNextTransactionSettingsHoldForOneTransaction(t *testing.T) {
	for name, set := range map[string]string{
		"SetTransaction":   "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ ONLY",
		"UnscopedSettings": "SET @@transaction_isolation = 'SERIALIZABLE', @@transaction_read_only = ON",
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			inTransaction := func(conn *client.Conn) [][]Option[string] {
				executed(t, conn, "BEGIN")
				orders := rowsOf(t, executed(t, conn, it.InTestRequest(selectMerchantOneOrders)))
				executed(t, conn, "COMMIT")
				return orders
			}
			reference := m.MySQL().ConnectReference()
			for _, statement := range []string{set, "BEGIN", "COMMIT"} {
				executed(t, reference, statement)
			}

			assert.Equal(t, inTransaction(reference), inTransaction(m.MySQL().ConnectCandidate()))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// LOCK TABLES commits the open transaction, which the session does not follow, so the server's report of no
// transaction quarantines the candidate.
func TestMySQLSessionThatDisagreesWithTheServerQuarantines(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	reference := m.MySQL().ConnectReference()
	executed(t, reference, "BEGIN")
	executed(t, reference, it.InTestRequest(selectMerchantOneOrders))
	executed(t, reference, it.InTestRequest("LOCK TABLES orders READ"))
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "lock tables `orders` read", "session model disagrees with the server"))
}

// The proxy refuses transaction statements that the database would refuse, with the database's error.
func TestMySQLCandidateGetsTheDatabasesTransactionErrors(t *testing.T) {
	for name, statement := range map[string]string{
		"MissingSavepoint":     "ROLLBACK TO SAVEPOINT missing",
		"CharacteristicsInUse": "SET TRANSACTION READ ONLY",
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			executed(t, reference, "BEGIN")
			executed(t, candidate, "BEGIN")

			_, referenceErr := reference.Execute(statement)
			_, candidateErr := candidate.Execute(statement)
			assert.Error(t, referenceErr)
			assert.EqualError(t, candidateErr, referenceErr.Error())
			m.ExpectCalls(it.Calls{})
		})
	}
}

func TestMySQLCandidateReplaysTheReferenceDatabaseError(t *testing.T) {
	m := startOrdersMirror(t)

	for _, database := range []*sql.DB{m.MySQL().Reference, m.MySQL().Candidate} {
		_, err := database.ExecContext(t.Context(), it.InTestRequest("SELECT id FROM missing"))
		assert.Contains(t, err.Error(), "Error 1146 (42S02): Table '"+m.MySQL().Name+".missing' doesn't exist")
	}
	m.MySQL().ExpectStatements(map[string]uint64{"SELECT `id` FROM `missing`": 1})
}

func TestMySQLStatementsPairWhateverTheirCommentsAndSpacing(t *testing.T) {
	m := startOrdersMirror(t)

	sku := ""
	assert.NoError(t, m.MySQL().Reference.QueryRowContext(t.Context(), it.InTestRequest("SELECT sku FROM items WHERE id = 3 /* reference */")).Scan(&sku))
	assert.Equal(t, "pear", sku)
	sku = ""
	assert.NoError(t, m.MySQL().Candidate.QueryRowContext(t.Context(), it.InTestRequest("select sku\n  from items where id=3 -- candidate")).Scan(&sku))
	assert.Equal(t, "pear", sku)
	m.MySQL().ExpectStatements(map[string]uint64{"SELECT `sku` FROM `items` WHERE `id` = ?": 1})
}

// Statements pair whatever optional syntax each side writes them with, but not with another optimiser hint.
func TestMySQLStatementsPairByWhatTheyMean(t *testing.T) {
	const (
		aliased     = "SELECT o.id, o.label FROM orders o WHERE o.merchant_id = 1 ORDER BY o.id"
		unknownHint = "SELECT /*+ NO_INDEX(orders) */ id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
		// respacedUnknownHint is the same statement with other spacing and other comments around the hint.
		respacedUnknownHint = "/* candidate */ SELECT /*+\n  NO_INDEX(orders)  */ /* tag */ id, label FROM orders WHERE merchant_id = 1 ORDER BY id /* tail */"
		otherUnknownHint    = "SELECT /*+ NO_ICP(orders) */ id, label FROM orders WHERE merchant_id = 1 ORDER BY id"
	)
	divergent := model.QuarantineReason{
		Kind:        model.QuarantineDivergent,
		Traffic:     Some(model.Traffic{Direction: model.Egress, Protocol: scripted.Protocol, Route: ordersRoute}),
		Differences: []model.Difference{{Path: "$.key.statement", Change: model.ChangeChanged, Count: 1}},
	}
	for name, test := range map[string]struct {
		reference, candidate string
		// quarantines are the reasons the candidate may be quarantined for, if its statement differs.
		quarantines []model.QuarantineReason
	}{
		"KeywordCase":       {reference: selectMerchantOneOrders, candidate: "select id, label from orders where merchant_id = 1 order by id"},
		"QuotedNames":       {reference: selectMerchantOneOrders, candidate: "SELECT `id`, `label` FROM `orders` WHERE `merchant_id` = 1 ORDER BY `id`"},
		"OptionalAS":        {reference: aliased, candidate: "SELECT o.id, o.label FROM orders AS o WHERE o.merchant_id = 1 ORDER BY o.id"},
		"ExecutableComment": {reference: selectMerchantOneOrders, candidate: "SELECT id, label FROM orders WHERE merchant_id = 1 /*!80000 ORDER BY id */"},
		"OptimiserHint": {
			reference: selectMerchantOneOrders, candidate: "SELECT /*+ MAX_EXECUTION_TIME(1000) */ id, label FROM orders WHERE merchant_id = 1 ORDER BY id",
			quarantines: []model.QuarantineReason{divergent},
		},
		// The parser does not know this hint, so the hint pairs the statement, however it is spaced.
		"UnknownHint":      {reference: selectMerchantOneOrders, candidate: unknownHint, quarantines: []model.QuarantineReason{divergent}},
		"SameUnknownHint":  {reference: unknownHint, candidate: respacedUnknownHint},
		"OtherUnknownHint": {reference: unknownHint, candidate: otherUnknownHint, quarantines: []model.QuarantineReason{divergent}},
		// The executable hint is a keyword of the statement, so its route differs, and neither side's statement pairs.
		"ExecutableHint": {
			reference: selectMerchantOneOrders, candidate: "SELECT /*!80000 SQL_NO_CACHE */ id, label FROM orders WHERE merchant_id = 1 ORDER BY id",
			quarantines: []model.QuarantineReason{
				it.MySQLQuarantine(model.QuarantineUnmatched, ordersRoute, "no matching candidate request within 500ms"),
				it.MySQLQuarantine(model.QuarantineUnmatched, "select sql_no_cache `id`,`label` from `orders` where `merchant_id` = ? order by `id`",
					"no matching reference request within 500ms"),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			expected := rowsOf(t, executed(t, m.MySQL().ConnectReference(), it.InTestRequest(test.reference)))

			result, err := m.MySQL().ConnectCandidate().Execute(it.InTestRequest(test.candidate))
			if len(test.quarantines) > 0 {
				assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
				m.ExpectQuarantineOneOf(test.quarantines...)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, expected, rowsOf(t, result))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// The request ID may be written in any comment, anywhere in the statement, alone or as a tag's value.
func TestMySQLRequestIDsPairWhereverTheyAreWritten(t *testing.T) {
	id := it.TestRequestID().String()
	for name, statement := range map[string]string{
		"Sqlcommenter":  selectMerchantOneOrders + " /*spectre_request_id='" + id + "',traceparent='00-abc-def-01'*/",
		"TraceTag":      "-- speleo-trace-id=1234 spectre_request_id=" + id + "\n" + selectMerchantOneOrders,
		"HashComment":   selectMerchantOneOrders + " # " + id,
		"InTheMiddle":   "SELECT id, label /* " + id + " */ FROM orders WHERE merchant_id = 1 ORDER BY id",
		"RepeatedAlike": "/* " + id + " */ " + selectMerchantOneOrders + " /* request=" + id + " */",
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			expected := rowsOf(t, executed(t, m.MySQL().ConnectReference(), it.InTestRequest(selectMerchantOneOrders)))

			assert.Equal(t, expected, rowsOf(t, executed(t, m.MySQL().ConnectCandidate(), statement)))
			m.ExpectCalls(it.Calls{})
		})
	}
}

// A request ID that cannot be read quarantines the candidate as pairing, whichever side sends it,
// even on a statement that is not paired.
func TestMySQLRequestIDsThatCannotBeReadQuarantine(t *testing.T) {
	const (
		noID      = "candidate request carries no SPECTRE request ID"
		malformed = "statement carries a malformed SPECTRE request ID"
	)
	id, other := it.TestRequestID().String(), typeid.Must(typeid.New[engine.RequestID]())
	for name, test := range map[string]struct {
		reference bool
		setUp     []string
		statement string
		// failure is how the candidate's statement fails, if it does.
		failure string
		route   string
		detail  string
	}{
		"InAString": {
			statement: "SELECT id FROM orders WHERE label = '/* " + id + " */'", failure: "no matching reference reply", route: "select `id` from `orders` where `label` = ?", detail: noID,
		},
		"InAQuotedName": {
			statement: "SELECT id AS `/* " + id + " */` FROM orders", failure: "no matching reference reply", route: "select `id` as `/* " + id + " */` from `orders`", detail: noID,
		},
		"Conflicting": {
			statement: it.InRequest(other, it.InTestRequest(selectMerchantOneOrders)),
			failure:   "request ID is invalid", route: ordersRoute, detail: "statement carries conflicting SPECTRE request IDs",
		},
		"MalformedOnASet":          {statement: "SET @mark = 1 /* srid_nonsense */", failure: "request ID is invalid", route: "set @`mark`=?", detail: malformed},
		"MalformedOnASettingsRead": {statement: "SELECT @@time_zone /* srid_nonsense */", failure: "request ID is invalid", route: "select @@`time_zone`", detail: malformed},
		"MalformedOnASelection":    {statement: "USE information_schema /* srid_nonsense */", failure: "request ID is invalid", route: "use `information_schema`", detail: malformed},
		// Savepoint names are the client's choice, so no route holds one, whether or not the savepoint exists.
		"MalformedOnASavepoint": {statement: "SAVEPOINT sa_1 /* srid_nonsense */", failure: "request ID is invalid", route: "SAVEPOINT", detail: malformed},
		"MalformedOnARollbackToAMissingSavepoint": {
			statement: "ROLLBACK TO SAVEPOINT sa_1 /* srid_nonsense */", failure: "request ID is invalid", route: "ROLLBACK TO SAVEPOINT", detail: malformed,
		},
		"MalformedOnABeginThatCommits": {
			setUp: []string{"BEGIN"}, statement: "BEGIN /* srid_nonsense */", failure: "request ID is invalid", route: "COMMIT", detail: malformed,
		},
		"ReferenceMalformedOnASavepoint": {reference: true, statement: "SAVEPOINT sa_1 /* srid_nonsense */", route: "SAVEPOINT", detail: malformed},
		"ReferenceMalformedOnASelection": {
			reference: true, statement: "USE information_schema /* srid_nonsense */", route: "use `information_schema`", detail: malformed,
		},
		"ReferenceMalformed":       {reference: true, statement: selectMerchantOneOrders + " /* srid_nonsense */", route: ordersRoute, detail: malformed},
		"ReferenceMalformedOnASet": {reference: true, statement: "SET @mark = 1 /* srid_nonsense */", route: "set @`mark`=?", detail: malformed},
		"ReferenceConflicting": {
			reference: true, statement: "/* " + other.String() + " */ " + it.InTestRequest(selectMerchantOneOrders),
			route: ordersRoute, detail: "statement carries conflicting SPECTRE request IDs",
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			conn := m.MySQL().ConnectCandidate()
			if test.reference {
				conn = m.MySQL().ConnectReference()
			}
			for _, statement := range test.setUp {
				executed(t, conn, statement)
			}

			_, err := conn.Execute(test.statement)
			if test.reference {
				assert.NoError(t, err)
			} else {
				assert.Contains(t, err.Error(), "SPECTRE: "+test.failure)
			}
			m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantinePairing, test.route, test.detail))
		})
	}
}

// A candidate statement never pairs with the same statement of another request.
func TestMySQLStatementsOfDifferentRequestsDoNotPair(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
	failed := make(chan error, 1)
	go func() {
		_, err := m.MySQL().Candidate.ExecContext(t.Context(), it.InRequest(typeid.Must(typeid.New[engine.RequestID]()), selectMerchantOneOrders))
		failed <- err
	}()
	// The candidate waits for its match window first, so it gives up before the reference's statement does.
	time.Sleep(100 * time.Millisecond)
	executed(t, m.MySQL().ConnectReference(), it.InTestRequest(selectMerchantOneOrders))

	assert.Contains(t, (<-failed).Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, ordersRoute, "no matching reference request within 500ms"))
}

// A candidate statement is compared with the only unclaimed reference statement of its request and route.
// With several, none is the one it should have been, so it goes unmatched.
func TestMySQLCandidateStatementWithSeveralCandidatesGoesUnmatched(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))

	for _, order := range []int64{7, 8} {
		_, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, order)
		assert.NoError(t, err)
	}
	_, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 9)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute,
		"no matching reference request within 500ms: 2 unclaimed reference requests on the route, so none is compared"))
}

// unusedJoinScript declares that a JOIN replaces the orders service's statements, though
// neither service runs the JOIN.
const unusedJoinScript = `
	import { egress } from "spectre";

	egress
	  .mysql(
	    "SELECT o.id, o.label, i.id AS item, i.sku, i.quantity FROM orders o " +
	      "LEFT JOIN items i ON i.order_id = o.id WHERE o.merchant_id = ? ORDER BY o.id, i.id",
	  )
	  .replaces("SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id", "SELECT id, sku, quantity FROM items WHERE order_id = ? ORDER BY id")
	  .using(() => []);
`

// Scripts declare a replacement, but the candidate is unchanged: the replacement's own
// statements, and statements it does not name, writes included, still pair exactly.
func TestMySQLStatementsPairExactlyAlongsideReplacements(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(unusedJoinScript))

	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	m.ExpectCalls(it.Calls{merchantOneOrdersRoute: 1})
	sku := ""
	assert.NoError(t, m.MySQL().Reference.QueryRowContext(t.Context(), it.InTestRequest("SELECT sku FROM items WHERE id = 3 /* reference */")).Scan(&sku))
	assert.Equal(t, "pear", sku)
	sku = ""
	assert.NoError(t, m.MySQL().Candidate.QueryRowContext(t.Context(), it.InTestRequest("select sku\n  from items where id=3 -- candidate")).Scan(&sku))
	assert.Equal(t, "pear", sku)
	reference, err := addItem(t.Context(), m.MySQL().Reference)
	assert.NoError(t, err)
	candidate, err := addItem(t.Context(), m.MySQL().Candidate)
	assert.NoError(t, err)
	assert.Equal(t, reference, candidate)
	// Each statement reached the database once, from the reference.
	m.MySQL().ExpectStatements(map[string]uint64{
		selectOrdersDigest: 1, selectItemsDigest: 3,
		"SELECT `sku` FROM `items` WHERE `id` = ?": 1,
		"START TRANSACTION":                        1,
		"INSERT INTO `items` ( `id` , `order_id` , `sku` , `quantity` ) VALUES (...)": 1,
		"COMMIT": 1,
	})
}

// Scripts declare a replacement, and the candidate reads the items of the order the
// reference read, then of one it never read: a replacement's statement pairs by its values.
func TestMySQLReplacementStatementWithOtherValuesQuarantines(t *testing.T) {
	m := startOrdersMirror(t, it.Scripts(unusedJoinScript))

	reference, err := selectItemsOf(t.Context(), m.MySQL().Reference, it.InTestRequest, 7)
	assert.NoError(t, err)
	candidate, err := selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 7)
	assert.NoError(t, err)
	assert.Equal(t, reference, candidate)
	_, err = selectItemsOf(t.Context(), m.MySQL().Candidate, it.InTestRequest, 9)
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnmatched, itemsRoute, "no matching reference request within 500ms"))
	m.MySQL().ExpectStatements(map[string]uint64{selectItemsDigest: 1})
}

// The reference reads a merchant's orders, then each order's items (N+1); the rewritten
// candidate reads the same data with one JOIN.
func TestMySQLCandidateJoinReplacesTheReferenceStatements(t *testing.T) {
	m := startOrdersMirror(t, it.Candidate(joinedOrdersService()), it.Scripts(`
		import { egress } from "spectre";

		interface Order { id: string; label: string }
		interface Item { id: string; sku: string | null; quantity: string }

		egress
		  .mysql(
		    "SELECT o.id, o.label, i.id AS item, i.sku, i.quantity FROM orders o " +
		      "LEFT JOIN items i ON i.order_id = o.id WHERE o.merchant_id = ? ORDER BY o.id, i.id",
		  )
		  .replaces<[Order, Item]>(
		    "SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id",
		    "SELECT id, sku, quantity FROM items WHERE order_id = ? ORDER BY id",
		  )
		  .using(({ values: [merchant] }, [orders, items]) => {
		    const rows = [];
		    for (const order of orders(merchant)) {
		      const found = items(order.id);
		      if (found.length === 0) rows.push({ id: order.id, label: order.label, item: null, sku: null, quantity: null });
		      for (const item of found) rows.push({ id: order.id, label: order.label, item: item.id, sku: item.sku, quantity: item.quantity });
		    }
		    return rows;
		  });
	`))

	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	// The candidate's JOIN was answered from the reference's orders and items statements,
	// and claimed every one of them, so ingress compared alike responses.
	m.ExpectCalls(it.Calls{merchantOneOrdersRoute: 1})
	m.MySQL().ExpectStatements(map[string]uint64{selectOrdersDigest: 1, selectItemsDigest: 3})
}

// The reference reads a merchant's orders and items with one JOIN; the rewritten candidate
// reads the orders, then each order's items (N+1).
func TestMySQLCandidateStatementsReplaceTheReferenceJoin(t *testing.T) {
	m := startOrdersMirror(t, it.Reference(joinedOrdersService()), it.Scripts(`
		import { egress } from "spectre";

		interface Order { id: string; label: string }
		interface Item { id: string; sku: string | null; quantity: string }
		interface OrderItem { id: string; label: string; item: string | null; sku: string | null; quantity: string | null }

		egress
		  .mysql<OrderItem>(
		    "SELECT o.id, o.label, i.id AS item, i.sku, i.quantity FROM orders o " +
		      "LEFT JOIN items i ON i.order_id = o.id WHERE o.merchant_id = ? ORDER BY o.id, i.id",
		  )
		  .replacedBy<[Order, Item]>(
		    "SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id",
		    "SELECT id, sku, quantity FROM items WHERE order_id = ? ORDER BY id",
		  )
		  .using(({ values: [merchant] }, rows, [orders, items]) => {
		    const labels = new Map<string, string>();
		    const found = new Map<string, Item[]>();
		    for (const row of rows) {
		      labels.set(row.id, row.label);
		      const list = found.get(row.id) ?? [];
		      if (row.item !== null) list.push({ id: row.item, sku: row.sku, quantity: row.quantity! });
		      found.set(row.id, list);
		    }
		    orders(merchant, [...labels].map(([id, label]) => ({ id, label })));
		    for (const [order, list] of found) items(order, list);
		  });
	`))

	m.Ingress.Get("/merchants/1/orders").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneOrders)
	// Each of the candidate's statements claimed a reply split from the reference's JOIN.
	m.ExpectCalls(it.Calls{merchantOneOrdersRoute: 1})
	m.MySQL().ExpectStatements(map[string]uint64{selectJoinDigest: 1})
}

// The reference reads every item of a merchant and totals them by order in code; the
// rewritten candidate has the database total them with GROUP BY.
func TestMySQLCandidateGroupByReplacesTheReferenceRows(t *testing.T) {
	m := startOrdersMirror(t,
		it.Reference(totalsService(totalsGroupedInCode)), it.Candidate(totalsService(totalsGroupedInSQL)),
		it.Schema(totalsSchema), it.Scripts(`
			import { egress, ingress } from "spectre";
			import type { MerchantTotals } from "totals";

			ingress.http("GET /merchants/{merchant}/totals").match<MerchantTotals>();

			interface Quantity { order_id: string; quantity: string }
			interface Total { order_id: string; line_count: string; total: string }

			egress
			  .mysql<Total>(
			    "SELECT i.order_id, COUNT(*) AS line_count, SUM(i.quantity) AS total FROM items i " +
			      "JOIN orders o ON o.id = i.order_id WHERE o.merchant_id = ? GROUP BY i.order_id ORDER BY i.order_id",
			  )
			  .replaces<[Quantity]>("SELECT i.order_id, i.quantity FROM items i JOIN orders o ON o.id = i.order_id WHERE o.merchant_id = ?")
			  .using(({ values: [merchant] }, [quantitiesOf]) => {
			    const groups = new Map<string, { lines: number; total: number }>();
			    for (const row of quantitiesOf(merchant)) {
			      const group = groups.get(row.order_id) ?? { lines: 0, total: 0 };
			      group.lines += 1;
			      group.total += Number(row.quantity);
			      groups.set(row.order_id, group);
			    }
			    return [...groups]
			      .sort(([left], [right]) => Number(left) - Number(right))
			      .map(([order, { lines, total }]) => ({ order_id: order, line_count: String(lines), total: String(total) }));
			  });
		`))

	m.Ingress.Get("/merchants/1/totals").ExpectStatus(http.StatusOK).ExpectBodyContains(merchantOneTotals)
	// The candidate's GROUP BY was answered by grouping the rows the reference grouped itself.
	m.ExpectCalls(it.Calls{merchantOneTotalsRoute: 1})
	m.MySQL().ExpectStatements(map[string]uint64{selectQuantitiesDigest: 1})
}

// The candidate's GROUP BY reads its aggregates with a driver that converts values by
// column type, so its reply must look exactly like the database's own.
func TestMySQLCandidateGroupByGetsTheReplyTheDatabaseWouldSend(t *testing.T) {
	const (
		items   = "SELECT i.order_id, i.id, i.sku, i.quantity FROM items i JOIN orders o ON o.id = i.order_id WHERE o.merchant_id = ?"
		grouped = "SELECT i.order_id, COUNT(*) AS line_count, SUM(i.quantity) AS total, AVG(i.quantity) AS average, " +
			"MIN(i.sku) AS first_sku, MAX(i.id) AS last_item FROM items i JOIN orders o ON o.id = i.order_id " +
			"WHERE o.merchant_id = ? GROUP BY i.order_id ORDER BY i.order_id"
	)
	m := startOrdersMirror(t, it.Scripts(`
		import { egress, type Row } from "spectre";

		egress
		  .mysql("`+grouped+`")
		  .replaces("`+items+`")
		  .using(({ values: [merchant] }, [itemsOf]) => {
		    const groups = new Map<string, Row[]>();
		    for (const row of itemsOf(merchant)) groups.set(row.order_id!, [...(groups.get(row.order_id!) ?? []), row]);
		    return [...groups]
		      .sort(([left], [right]) => Number(left) - Number(right))
		      .map(([order, rows]) => {
		        const total = rows.reduce((sum, row) => sum + Number(row.quantity), 0);
		        const skus = rows.flatMap((row) => (row.sku === null ? [] : [row.sku!])).sort();
		        return {
		          order_id: order,
		          line_count: String(rows.length),
		          total: String(total),
		          average: (total / rows.length).toFixed(4),
		          first_sku: skus[0] ?? null,
		          last_item: String(Math.max(...rows.map((row) => Number(row.id)))),
		        };
		      });
		  });
	`))

	queried(t, m.MySQL().Reference, items, 1)
	candidateColumns, candidateRows := queried(t, m.MySQL().Candidate, grouped, 1)
	databaseColumns, databaseRows := queried(t, databaseOf(t, m), grouped, 1)

	assert.Equal(t, [][]Option[string]{
		{Some("7"), Some("2"), Some("3"), Some("1.5000"), Some("apple"), Some("2")},
		{Some("9"), Some("1"), Some("5"), Some("5.0000"), Some("pear"), Some("3")},
	}, databaseRows)
	assert.Equal(t, databaseRows, candidateRows)
	assert.Equal(t, databaseColumns, candidateColumns)
	// The GROUP BY reached the database once, from the test itself, not from the candidate.
	m.MySQL().ExpectStatements(map[string]uint64{
		"SELECT `i` . `order_id` , `i` . `id` , `i` . `sku` , `i` . `quantity` FROM `items` `i` JOIN `orders` `o` ON `o` . `id` = `i` . `order_id` WHERE `o` . `merchant_id` = ?": 1,
		"SELECT `i` . `order_id` , COUNT ( * ) AS `line_count` , SUM ( `i` . `quantity` ) AS `total` , AVG ( `i` . `quantity` ) AS `average` , " +
			"MIN ( `i` . `sku` ) AS `first_sku` , MAX ( `i` . `id` ) AS `last_item` FROM `items` `i` JOIN `orders` `o` ON `o` . `id` = `i` . `order_id` " +
			"WHERE `o` . `merchant_id` = ? GROUP BY `i` . `order_id` ORDER BY `i` . `order_id`": 1,
	})
}

// The reference reads a department's employees, its name, then each manager once; the
// rewritten candidate joins employees to their managers and department in one statement.
func TestMySQLCandidateSelfJoinGetsTheReplyTheDatabaseWouldSend(t *testing.T) {
	const (
		employees  = "SELECT id, name, manager_id FROM employees WHERE department_id = ? ORDER BY id"
		department = "SELECT name FROM departments WHERE id = ?"
		employee   = "SELECT id, name FROM employees WHERE id = ?"
		// The self join finds each employee's manager, if they have one, and their department.
		staff = "SELECT e.id, e.name, e.manager_id, m.name AS manager, d.name AS department FROM employees e " +
			"LEFT JOIN employees m ON m.id = e.manager_id JOIN departments d ON d.id = e.department_id WHERE e.department_id = ? ORDER BY e.id"
	)
	m := startStaffMirror(t, `
		import { egress } from "spectre";

		interface Employee { id: string; name: string; manager_id: string | null }
		interface Department { name: string }
		interface Staff { id: string; name: string; manager_id: string | null; manager: string | null; department: string }

		egress
		  .mysql<Staff>("`+staff+`")
		  .replaces<[Employee, Department, Pick<Employee, "id" | "name">]>("`+employees+`", "`+department+`", "`+employee+`")
		  .using(({ values: [department] }, [inDepartment, departmentNamed, employee]) => {
		    const employees = inDepartment(department);
		    const [named] = departmentNamed(department);
		    const managers = new Map<string, string | null>();
		    for (const row of employees) {
		      if (row.manager_id !== null && !managers.has(row.manager_id)) {
		        managers.set(row.manager_id, employee(row.manager_id)[0]?.name ?? null);
		      }
		    }
		    if (!named) return [];
		    return employees.map((row) => ({
		      ...row,
		      manager: row.manager_id === null ? null : managers.get(row.manager_id)!,
		      department: named.name,
		    }));
		  });
	`)

	queried(t, m.MySQL().Reference, employees, 1)
	queried(t, m.MySQL().Reference, department, 1)
	queried(t, m.MySQL().Reference, employee, 1)
	queried(t, m.MySQL().Reference, employee, 2)
	candidateColumns, candidateRows := queried(t, m.MySQL().Candidate, staff, 1)
	databaseColumns, databaseRows := queried(t, databaseOf(t, m), staff, 1)

	assert.Equal(t, [][]Option[string]{
		{Some("1"), Some("Ada"), None[string](), None[string](), Some("Engineering")},
		{Some("2"), Some("Grace"), Some("1"), Some("Ada"), Some("Engineering")},
		{Some("3"), Some("Linus"), Some("2"), Some("Grace"), Some("Engineering")},
	}, databaseRows)
	assert.Equal(t, databaseRows, candidateRows)
	// MySQL sends the manager's name, NOT NULL in its table, as nullable from the LEFT JOIN.
	assert.Equal(t, databaseColumns, candidateColumns)
	assert.True(t, candidateColumns[3].Nullable)
	// The JOIN reached the database once, from the test itself, not from the candidate.
	m.MySQL().ExpectStatements(map[string]uint64{
		"SELECT `id` , NAME , `manager_id` FROM `employees` WHERE `department_id` = ? ORDER BY `id`": 1,
		"SELECT NAME FROM `departments` WHERE `id` = ?":                                              1,
		"SELECT `id` , NAME FROM `employees` WHERE `id` = ?":                                         2,
		"SELECT `e` . `id` , `e` . `name` , `e` . `manager_id` , `m` . `name` AS `manager` , `d` . `name` AS `department` FROM `employees` `e` " +
			"LEFT JOIN `employees` `m` ON `m` . `id` = `e` . `manager_id` JOIN `departments` `d` ON `d` . `id` = `e` . `department_id` " +
			"WHERE `e` . `department_id` = ? ORDER BY `e` . `id`": 1,
	})
}

// The reference reads a department's staff with one self join; the rewritten candidate reads
// its employees, its name, then each manager once, from the database's point of view.
func TestMySQLCandidateStatementsGetTheRepliesTheDatabaseWouldSendFromASelfJoin(t *testing.T) {
	const (
		employees  = "SELECT id, name, manager_id FROM employees WHERE department_id = ? ORDER BY id"
		department = "SELECT name FROM departments WHERE id = ?"
		employee   = "SELECT id, name FROM employees WHERE id = ?"
		// The self join finds each employee's manager, if they have one, and their department.
		staff = "SELECT e.id, e.name, e.manager_id, m.name AS manager, d.name AS department FROM employees e " +
			"LEFT JOIN employees m ON m.id = e.manager_id JOIN departments d ON d.id = e.department_id WHERE e.department_id = ? ORDER BY e.id"
	)
	m := startStaffMirror(t, `
		import { egress } from "spectre";

		interface Employee { id: string; name: string; manager_id: string | null }
		interface Department { name: string }
		interface Staff { id: string; name: string; manager_id: string | null; manager: string | null; department: string }

		egress
		  .mysql<Staff>("`+staff+`")
		  .replacedBy<[Employee, Department, Pick<Employee, "id" | "name">]>("`+employees+`", "`+department+`", "`+employee+`")
		  .using(({ values: [department] }, rows, [inDepartment, departmentNamed, employee]) => {
		    inDepartment(department, rows.map(({ id, name, manager_id }) => ({ id, name, manager_id })));
		    if (rows.length > 0) departmentNamed(department, [{ name: rows[0]!.department }]);
		    const managers = new Map<string, string | null>();
		    for (const row of rows) if (row.manager_id !== null) managers.set(row.manager_id, row.manager);
		    // name is NOT NULL, so a NULL manager name means the manager row doesn't exist.
		    for (const [id, name] of managers) employee(id, name === null ? [] : [{ id, name }]);
		  });
	`)

	queried(t, m.MySQL().Reference, staff, 1)
	database := databaseOf(t, m)
	for _, statement := range []struct {
		sql   string
		value int
	}{
		{employees, 1}, {department, 1}, {employee, 1}, {employee, 2},
	} {
		candidateColumns, candidateRows := queried(t, m.MySQL().Candidate, statement.sql, statement.value)
		databaseColumns, databaseRows := queried(t, database, statement.sql, statement.value)
		assert.NotZero(t, databaseRows)
		assert.Equal(t, databaseRows, candidateRows, statement.sql)
		assert.Equal(t, databaseColumns, candidateColumns, statement.sql)
	}
	// Only the test itself ran the candidate's statements on the database.
	m.MySQL().ExpectStatements(map[string]uint64{
		"SELECT `id` , NAME , `manager_id` FROM `employees` WHERE `department_id` = ? ORDER BY `id`": 1,
		"SELECT NAME FROM `departments` WHERE `id` = ?":                                              1,
		"SELECT `id` , NAME FROM `employees` WHERE `id` = ?":                                         2,
		"SELECT `e` . `id` , `e` . `name` , `e` . `manager_id` , `m` . `name` AS `manager` , `d` . `name` AS `department` FROM `employees` `e` " +
			"LEFT JOIN `employees` `m` ON `m` . `id` = `e` . `manager_id` JOIN `departments` `d` ON `d` . `id` = `e` . `department_id` " +
			"WHERE `e` . `department_id` = ? ORDER BY `e` . `id`": 1,
	})
}

// The candidate pairs with the reference only once it selected the same database, however each side selects it.
func TestMySQLCandidateUsesTheDatabaseItSelected(t *testing.T) {
	byStatement := func(conn *client.Conn) error {
		_, err := conn.Execute("USE `information_schema`")
		return err //nolint:wrapcheck // The test compares the client's error.
	}
	byCommand := func(conn *client.Conn) error { return conn.UseDB("information_schema") }
	for name, test := range map[string]struct{ reference, candidate func(conn *client.Conn) error }{
		"Statements":          {reference: byStatement, candidate: byStatement},
		"Commands":            {reference: byCommand, candidate: byCommand},
		"StatementAndCommand": {reference: byStatement, candidate: byCommand},
	} {
		t.Run(name, func(t *testing.T) {
			m := startOrdersMirror(t, it.Reference(idleService), it.Candidate(idleService))
			reference, candidate := m.MySQL().ConnectReference(), m.MySQL().ConnectCandidate()
			assert.NoError(t, test.reference(reference))
			selected := executed(t, reference, it.InTestRequest("SELECT DATABASE()"))
			assert.Equal(t, [][]Option[string]{{Some("information_schema")}}, rowsOf(t, selected))

			assert.NoError(t, test.candidate(candidate))
			assert.Equal(t, rowsOf(t, selected), rowsOf(t, executed(t, candidate, it.InTestRequest("SELECT DATABASE()"))))
			m.ExpectCalls(it.Calls{})
		})
	}
}

func TestMySQLCandidateStatementInAnotherDatabaseIsNotPaired(t *testing.T) {
	m := startOrdersMirror(t)
	reference := m.MySQL().ConnectReference()
	_, err := reference.Execute("USE information_schema")
	assert.NoError(t, err)
	_, err = reference.Execute(it.InTestRequest("SELECT DATABASE()"))
	assert.NoError(t, err)

	// The candidate stays in the database it connected to.
	_, err = m.MySQL().Candidate.ExecContext(t.Context(), it.InTestRequest("SELECT DATABASE()"))
	assert.Contains(t, err.Error(), "SPECTRE: no matching reference reply")
}

func TestMySQLReferenceConnectsWithTheProxyCredentials(t *testing.T) {
	m := startOrdersMirror(t)

	// The proxy accepts credentials the database does not know, which never reach it.
	assert.NoError(t, m.MySQL().OpenReference().PingContext(t.Context()))
}

func TestMySQLReferenceGetsTheDatabaseRefusal(t *testing.T) {
	m := startOrdersMirror(t)

	m.MySQL().SetProxyPassword("wrong")
	err := m.MySQL().OpenReference().PingContext(t.Context())
	assert.Contains(t, err.Error(), "Error 1045 (28000): Access denied for user 'it_")
}

func TestMySQLProxyReadsTheRotatedPassword(t *testing.T) {
	m := startOrdersMirror(t)

	m.MySQL().RotatePassword("rotated")
	err := m.MySQL().OpenReference().PingContext(t.Context())
	assert.Contains(t, err.Error(), "Error 1045 (28000): Access denied for user 'it_")
	m.MySQL().SetProxyPassword("rotated")
	assert.NoError(t, m.MySQL().OpenReference().PingContext(t.Context()))
}

// The candidate cannot send prepared statements, so the reference's quarantine it once they reach the database.
func TestMySQLReferencePreparedStatementQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	prepared, err := m.MySQL().Reference.PrepareContext(t.Context(), it.InTestRequest("SELECT sku FROM items WHERE id = ?"))
	assert.NoError(t, err)
	defer prepared.Close()
	var sku string
	assert.NoError(t, prepared.QueryRowContext(t.Context(), 3).Scan(&sku))
	assert.Equal(t, "pear", sku)
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "command", "prepared statements are not supported"))
}

func TestMySQLReferencePingReachesTheDatabase(t *testing.T) {
	m := startOrdersMirror(t)
	conn := m.MySQL().ConnectReference()
	assert.NoError(t, conn.Ping())

	result, err := conn.Execute("SELECT CONNECTION_ID()")
	assert.NoError(t, err)
	thread, err := result.GetUint(0, 0)
	assert.NoError(t, err)
	_, err = m.MySQL().Server().ExecContext(t.Context(), fmt.Sprintf("KILL %d", thread))
	assert.NoError(t, err)
	assert.Error(t, conn.Ping())
}

func TestMySQLReferenceCommandsReachTheDatabase(t *testing.T) {
	m := startOrdersMirror(t)
	conn := m.MySQL().ConnectReference()

	_, err := conn.Execute("SET @mark = 1")
	assert.NoError(t, err)
	assert.Equal(t, gomysql.OK_HEADER, command(t, conn, gomysql.COM_RESET_CONNECTION))
	result, err := conn.Execute("SELECT @mark")
	assert.NoError(t, err)
	mark, err := result.GetString(0, 0)
	assert.NoError(t, err)
	assert.Equal(t, "", mark)
	assert.Equal(t, gomysql.EOF_HEADER, command(t, conn, gomysql.COM_SET_OPTION, 0, 0))
}

func TestMySQLReferenceKillsItsOwnQuery(t *testing.T) {
	m := startOrdersMirror(t)
	sleeping := m.MySQL().ConnectReference()
	done := make(chan *gomysql.Result, 1)
	go func() {
		result, _ := sleeping.Execute("SELECT SLEEP(60)")
		done <- result
	}()
	m.MySQL().AwaitRunning("SELECT SLEEP(60)")

	// The thread the proxy reported names the query's own database thread, whatever its request comment.
	_, err := m.MySQL().ConnectReference().Execute(it.InTestRequest(fmt.Sprintf("KILL QUERY %d", sleeping.GetConnectionID())))
	assert.NoError(t, err)
	// A killed sleep ends early and returns 1.
	interrupted, err := (<-done).GetInt(0, 0)
	assert.NoError(t, err)
	assert.Equal(t, int64(1), interrupted)
}

func TestMySQLReferenceCannotKillAThreadTheProxyNeverGave(t *testing.T) {
	m := startOrdersMirror(t)

	_, err := m.MySQL().ConnectReference().Execute("KILL QUERY 3999999999")
	assert.EqualError(t, err, "ERROR 1094 (HY000): Unknown thread id: 3999999999")
}

func TestMySQLReferenceSeesTheDatabaseVersion(t *testing.T) {
	m := startOrdersMirror(t)

	version := ""
	assert.NoError(t, m.MySQL().Server().QueryRowContext(t.Context(), "SELECT VERSION()").Scan(&version))
	assert.Equal(t, version, m.MySQL().ConnectReference().GetServerVersion())
}

func TestMySQLReferenceConnectsWithItsOwnCollationAndFeatures(t *testing.T) {
	m := startOrdersMirror(t)
	for _, test := range []struct {
		name      string
		foundRows bool
		affected  uint64
	}{
		{name: "ChangedRows", affected: 0},
		{name: "FoundRows", foundRows: true, affected: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn := m.MySQL().ConnectReference(func(c *client.Conn) error {
				if test.foundRows {
					assert.NoError(t, c.SetCapability(gomysql.CLIENT_FOUND_ROWS))
				}
				return c.SetCollation("utf8mb4_bin")
			})
			result, err := conn.Execute("SELECT @@collation_connection")
			assert.NoError(t, err)
			collation, err := result.GetString(0, 0)
			assert.NoError(t, err)
			assert.Equal(t, "utf8mb4_bin", collation)
			// The update matches a row without changing it.
			result, err = conn.Execute("UPDATE items SET quantity = quantity WHERE id = 3")
			assert.NoError(t, err)
			assert.Equal(t, test.affected, result.AffectedRows)
		})
	}
}

func TestMySQLCandidatePreparedStatementQuarantines(t *testing.T) {
	m := startOrdersMirror(t)

	_, err := m.MySQL().Candidate.PrepareContext(t.Context(), "SELECT sku FROM items WHERE id = ?") //nolint:sqlclosecheck // Preparing fails.
	assert.Contains(t, err.Error(), "SPECTRE: prepared statements are not supported")
	m.ExpectQuarantine(it.MySQLQuarantine(model.QuarantineUnable, "command", "prepared statements are not supported"))
}

// startOrdersMirror mirrors two copies of an orders service that reads one database.
func startOrdersMirror(t *testing.T, settings ...it.Setting) *it.Mirror {
	t.Helper()
	return it.Start(t, append([]it.Setting{
		it.Schema(ordersSchema),
		it.Scripts(`
			import { ingress } from "spectre";
			import type { MerchantOrders } from "orders";

			ingress.http("GET /merchants/{merchant}/orders").match<MerchantOrders>();
		`),
		it.MySQL(
			"CREATE TABLE orders (id BIGINT PRIMARY KEY, merchant_id BIGINT NOT NULL, label VARCHAR(32) NOT NULL)",
			"CREATE TABLE items (id BIGINT PRIMARY KEY, order_id BIGINT NOT NULL, sku VARCHAR(32), quantity INT NOT NULL)",
			"INSERT INTO orders VALUES (7, 1, 'A'), (8, 1, 'B'), (9, 1, 'C'), (10, 2, 'D')",
			"INSERT INTO items VALUES (1, 7, 'apple', 2), (2, 7, NULL, 1), (3, 9, 'pear', 5), (4, 10, 'plum', 1)",
		),
		it.Reference(ordersService()),
		it.Candidate(ordersService()),
	}, settings...)...)
}

// addItem adds an item to order 8 in a transaction of the test's mirrored request, and returns
// the rows it added. The driver starts and commits the transaction without naming a request.
func addItem(ctx context.Context, database *sql.DB) (int64, error) {
	transaction, err := database.BeginTx(ctx, nil)
	if err != nil {
		return 0, errors.Wrap(err, "begin")
	}
	result, err := transaction.ExecContext(ctx, it.InTestRequest("INSERT INTO items (id, order_id, sku, quantity) VALUES (?, ?, ?, ?)"), 5, 8, "fig", 3)
	if err != nil {
		_ = transaction.Rollback()
		return 0, errors.Wrap(err, "insert item")
	}
	added, err := result.RowsAffected()
	if err != nil {
		_ = transaction.Rollback()
		return 0, errors.Wrap(err, "count added items")
	}
	return added, errors.Wrap(transaction.Commit(), "commit")
}

// begin starts a transaction as the driver does, without naming a request.
func begin(t *testing.T, database *sql.DB) *sql.Tx {
	t.Helper()
	transaction, err := database.BeginTx(t.Context(), nil)
	assert.NoError(t, err)
	t.Cleanup(func() { _ = transaction.Rollback() })
	return transaction
}

// commit commits a transaction as the driver does, without naming a request.
func commit(t *testing.T, transaction *sql.Tx) {
	t.Helper()
	assert.NoError(t, transaction.Commit())
}

// order is a merchant's order with its items, as the orders service returns it.
type order struct {
	ID    int64  `json:"id"`
	Label string `json:"label"`
	Items []item `json:"items,omitempty"`
}

type item struct {
	ID       int64          `json:"id"`
	SKU      Option[string] `json:"sku,omitzero"`
	Quantity int64          `json:"quantity"`
}

// ordersService serves a merchant's orders, read from the mirror's database with a
// statement for the orders and one for the items of each order, each tagged with the request's ID.
func ordersService() it.Service {
	return func(t *testing.T, backend it.Backend) {
		t.Helper()
		database := backend.MySQL.MustGet()
		backend.HTTP.HandleFunc("GET /merchants/{merchant}/orders", func(writer http.ResponseWriter, request *http.Request) {
			merchant, err := strconv.ParseInt(request.PathValue("merchant"), 10, 64)
			if err != nil {
				http.Error(writer, "merchant must be a number", http.StatusBadRequest)
				return
			}
			orders, err := selectOrders(request.Context(), database, it.RequestTagger(request), merchant)
			if err != nil {
				http.Error(writer, "orders cannot be read", http.StatusInternalServerError)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string][]order{"orders": orders})
		})
	}
}

// joinedOrdersService serves a merchant's orders as ordersService does, read with one
// statement that joins the orders to their items.
func joinedOrdersService() it.Service {
	return func(t *testing.T, backend it.Backend) {
		t.Helper()
		database := backend.MySQL.MustGet()
		backend.HTTP.HandleFunc("GET /merchants/{merchant}/orders", func(writer http.ResponseWriter, request *http.Request) {
			orders, err := selectJoinedOrders(request.Context(), database, it.RequestTagger(request), request.PathValue("merchant"))
			if err != nil {
				http.Error(writer, "orders cannot be read", http.StatusInternalServerError)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string][]order{"orders": orders})
		})
	}
}

// selectJoinedOrders selects the orders with their items in one statement.
func selectJoinedOrders(ctx context.Context, database *sql.DB, tag func(statement string) string, merchant string) ([]order, error) {
	rows, err := database.QueryContext(ctx, tag("SELECT o.id, o.label, i.id AS item, i.sku, i.quantity FROM orders o "+
		"LEFT JOIN items i ON i.order_id = o.id WHERE o.merchant_id = ? ORDER BY o.id, i.id"), merchant)
	if err != nil {
		return nil, errors.Wrap(err, "select orders")
	}
	defer rows.Close()
	orders := []order{}
	for rows.Next() {
		read, itemID, sku, quantity := order{}, sql.NullInt64{}, sql.NullString{}, sql.NullInt64{}
		if err := rows.Scan(&read.ID, &read.Label, &itemID, &sku, &quantity); err != nil {
			return nil, errors.Wrap(err, "read order")
		}
		if len(orders) == 0 || orders[len(orders)-1].ID != read.ID {
			orders = append(orders, read)
		}
		if itemID.Valid {
			found := item{ID: itemID.Int64, Quantity: quantity.Int64}
			if sku.Valid {
				found.SKU = Some(sku.String)
			}
			orders[len(orders)-1].Items = append(orders[len(orders)-1].Items, found)
		}
	}
	return orders, errors.Wrap(rows.Err(), "read orders")
}

// startStaffMirror mirrors a database of employees, their managers, and their departments.
// The services do nothing; the tests send each side's statements themselves.
func startStaffMirror(t *testing.T, script string) *it.Mirror {
	t.Helper()
	return it.Start(t,
		it.Scripts(script),
		it.MySQL(
			"CREATE TABLE departments (id BIGINT PRIMARY KEY, name VARCHAR(32) NOT NULL)",
			"CREATE TABLE employees (id BIGINT PRIMARY KEY, name VARCHAR(32) NOT NULL, manager_id BIGINT, department_id BIGINT NOT NULL)",
			"INSERT INTO departments VALUES (1, 'Engineering'), (2, 'Sales')",
			"INSERT INTO employees VALUES (1, 'Ada', NULL, 1), (2, 'Grace', 1, 1), (3, 'Linus', 2, 1), (4, 'Mary', 1, 2)",
		),
		it.Reference(idleService), it.Candidate(idleService),
	)
}

// querier runs statements, as a side's handle or a connection to the database does.
type querier interface {
	QueryContext(ctx context.Context, query string, arguments ...any) (*sql.Rows, error)
}

// queried runs a statement of the test's mirrored request, and describes its reply.
func queried(t *testing.T, database querier, statement string, arguments ...any) ([]columnType, [][]Option[string]) {
	t.Helper()
	rows, err := database.QueryContext(t.Context(), it.InTestRequest(statement), arguments...)
	assert.NoError(t, err)
	return described(t, rows)
}

// databaseOf connects to the mirror's database itself, bypassing the proxy.
func databaseOf(t *testing.T, m *it.Mirror) *sql.Conn {
	t.Helper()
	server, err := m.MySQL().Server().Conn(t.Context())
	assert.NoError(t, err)
	t.Cleanup(func() { _ = server.Close() })
	_, err = server.ExecContext(t.Context(), "USE `"+m.MySQL().Name+"`")
	assert.NoError(t, err)
	return server
}

// columnType is what a driver learns of a reply column.
type columnType struct {
	Name, Type       string
	Nullable         bool
	Precision, Scale int64
	Length           int64
}

// described reads every row of rows as text, and describes its columns.
func described(t *testing.T, rows *sql.Rows) ([]columnType, [][]Option[string]) {
	t.Helper()
	defer rows.Close()
	types, err := rows.ColumnTypes()
	assert.NoError(t, err)
	columns := []columnType{}
	for _, column := range types {
		nullable, _ := column.Nullable()
		precision, scale, _ := column.DecimalSize()
		length, _ := column.Length()
		columns = append(columns, columnType{Name: column.Name(), Type: column.DatabaseTypeName(), Nullable: nullable,
			Precision: precision, Scale: scale, Length: length})
	}
	return columns, values(t, rows)
}

// values reads every row of the current result of rows as text.
func values(t *testing.T, rows *sql.Rows) [][]Option[string] {
	t.Helper()
	types, err := rows.ColumnTypes()
	assert.NoError(t, err)
	read := [][]Option[string]{}
	for rows.Next() {
		values := make([]sql.NullString, len(types))
		pointers := make([]any, len(types))
		for index := range values {
			pointers[index] = &values[index]
		}
		assert.NoError(t, rows.Scan(pointers...))
		row := []Option[string]{}
		for _, value := range values {
			if value.Valid {
				row = append(row, Some(value.String))
			} else {
				row = append(row, None[string]())
			}
		}
		read = append(read, row)
	}
	assert.NoError(t, rows.Err())
	return read
}

// orderTotal is how many items an order has, and their total quantity.
type orderTotal struct {
	Order    int64 `json:"order"`
	Lines    int64 `json:"lines"`
	Quantity int64 `json:"quantity"`
}

// totalsService serves the totals of a merchant's orders that have items, read by totals.
func totalsService(totals func(ctx context.Context, database *sql.DB, tag func(statement string) string, merchant string) ([]orderTotal, error)) it.Service {
	return func(t *testing.T, backend it.Backend) {
		t.Helper()
		database := backend.MySQL.MustGet()
		backend.HTTP.HandleFunc("GET /merchants/{merchant}/totals", func(writer http.ResponseWriter, request *http.Request) {
			read, err := totals(request.Context(), database, it.RequestTagger(request), request.PathValue("merchant"))
			if err != nil {
				http.Error(writer, "totals cannot be read", http.StatusInternalServerError)
				return
			}
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode(map[string][]orderTotal{"totals": read})
		})
	}
}

// totalsGroupedInCode reads every item's quantity, and adds them up by order.
func totalsGroupedInCode(ctx context.Context, database *sql.DB, tag func(statement string) string, merchant string) ([]orderTotal, error) {
	rows, err := database.QueryContext(ctx,
		tag("SELECT i.order_id, i.quantity FROM items i JOIN orders o ON o.id = i.order_id WHERE o.merchant_id = ?"), merchant)
	if err != nil {
		return nil, errors.Wrap(err, "select quantities")
	}
	defer rows.Close()
	byOrder := map[int64]*orderTotal{}
	for rows.Next() {
		order, quantity := int64(0), int64(0)
		if err := rows.Scan(&order, &quantity); err != nil {
			return nil, errors.Wrap(err, "read quantity")
		}
		if _, ok := byOrder[order]; !ok {
			byOrder[order] = &orderTotal{Order: order}
		}
		byOrder[order].Lines++
		byOrder[order].Quantity += quantity
	}
	totals := []orderTotal{}
	for _, order := range slices.Sorted(maps.Keys(byOrder)) {
		totals = append(totals, *byOrder[order])
	}
	return totals, errors.Wrap(rows.Err(), "read quantities")
}

// totalsGroupedInSQL reads the totals grouped by the database.
func totalsGroupedInSQL(ctx context.Context, database *sql.DB, tag func(statement string) string, merchant string) ([]orderTotal, error) {
	rows, err := database.QueryContext(ctx, tag("SELECT i.order_id, COUNT(*) AS line_count, SUM(i.quantity) AS total FROM items i "+
		"JOIN orders o ON o.id = i.order_id WHERE o.merchant_id = ? GROUP BY i.order_id ORDER BY i.order_id"), merchant)
	if err != nil {
		return nil, errors.Wrap(err, "select totals")
	}
	defer rows.Close()
	totals := []orderTotal{}
	for rows.Next() {
		read := orderTotal{}
		if err := rows.Scan(&read.Order, &read.Lines, &read.Quantity); err != nil {
			return nil, errors.Wrap(err, "read total")
		}
		totals = append(totals, read)
	}
	return totals, errors.Wrap(rows.Err(), "read totals")
}

// selectMerchantOneOrders selects the orders, then the items of each order with a statement of its own.
func selectOrders(ctx context.Context, database *sql.DB, tag func(statement string) string, merchant int64) ([]order, error) {
	rows, err := database.QueryContext(ctx, tag("SELECT id, label FROM orders WHERE merchant_id = ? ORDER BY id"), merchant)
	if err != nil {
		return nil, errors.Wrap(err, "select orders")
	}
	defer rows.Close()
	orders := []order{}
	for rows.Next() {
		read := order{}
		if err := rows.Scan(&read.ID, &read.Label); err != nil {
			return nil, errors.Wrap(err, "read order")
		}
		orders = append(orders, read)
	}
	if err := rows.Err(); err != nil {
		return nil, errors.Wrap(err, "read orders")
	}
	for index := range orders {
		items, err := selectItemsOf(ctx, database, tag, orders[index].ID)
		if err != nil {
			return nil, err
		}
		orders[index].Items = items
	}
	return orders, nil
}

func selectItemsOf(ctx context.Context, database *sql.DB, tag func(statement string) string, orderID int64) ([]item, error) {
	return itemsOf(ctx, database, tag(itemsPattern), orderID)
}

// itemsOf reads the items a statement selects, as id, sku and quantity.
func itemsOf(ctx context.Context, database *sql.DB, statement string, arguments ...any) ([]item, error) {
	rows, err := database.QueryContext(ctx, statement, arguments...)
	if err != nil {
		return nil, errors.Wrap(err, "select items")
	}
	defer rows.Close()
	items := []item{}
	for rows.Next() {
		read, sku := item{}, sql.NullString{}
		if err := rows.Scan(&read.ID, &sku, &read.Quantity); err != nil {
			return nil, errors.Wrap(err, "read item")
		}
		if sku.Valid {
			read.SKU = Some(sku.String)
		}
		items = append(items, read)
	}
	return items, errors.Wrap(rows.Err(), "read items")
}

// resultSets returns the rows of each result of a command of several statements.
func resultSets(t *testing.T, database querier, statements string) [][][]Option[string] {
	t.Helper()
	rows, err := database.QueryContext(t.Context(), statements)
	assert.NoError(t, err)
	defer rows.Close()
	sets := [][][]Option[string]{}
	for {
		sets = append(sets, values(t, rows))
		if !rows.NextResultSet() {
			break
		}
	}
	assert.NoError(t, rows.Err())
	return sets
}

// rowsOf returns a protocol result's rows as text.
func rowsOf(t *testing.T, result *gomysql.Result) [][]Option[string] {
	t.Helper()
	values := [][]Option[string]{}
	for row := range result.RowNumber() {
		line := []Option[string]{}
		for column := range result.ColumnNumber() {
			text, err := result.GetString(row, column)
			assert.NoError(t, err)
			line = append(line, Some(text))
		}
		values = append(values, line)
	}
	return values
}

// command sends a command without a statement on conn, and returns the first byte of the reply.
func command(t *testing.T, conn *client.Conn, code byte, arguments ...byte) byte {
	t.Helper()
	conn.ResetSequence()
	assert.NoError(t, conn.WritePacket(append([]byte{0, 0, 0, 0, code}, arguments...)))
	reply, err := conn.ReadPacket()
	assert.NoError(t, err)
	return reply[0]
}

// idleService is a service that the test itself stands in for.
func idleService(*testing.T, it.Backend) {}
