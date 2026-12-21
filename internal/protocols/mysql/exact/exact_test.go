package exact_test

import (
	"context"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/model"
	"github.com/block/spectre/internal/protocols/mysql/exact"
	"github.com/block/spectre/internal/protocols/mysql/normaliser"
)

// claim is one claim a candidate session made.
type claim struct {
	route model.Route
	key   normaliser.Key
}

func TestReferenceOffersTheReplyUnderTheStatementAndDatabase(t *testing.T) {
	session := exact.New().NewSession()
	rows := normaliser.Rows{Columns: []normaliser.Column{{Name: "id"}}, Rows: [][]normaliser.Value{{Some("7")}}}

	offer, err := session.Reference(t.Context(), normaliser.UseDatabase{Name: "shop"}, normaliser.OK{})
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Offer{}, offer)
	offer, err = session.Reference(t.Context(), statement(" select id FROM orders"), rows)
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Offer{Units: []normaliser.Unit{{
		Route: "select `id` from `orders`",
		Key:   normaliser.Key{Database: "shop", Statement: "SELECT `id` FROM `orders`"},
		Reply: rows,
	}}}, offer)
}

func TestReferenceKeepsTheDatabaseThatCouldNotBeSelected(t *testing.T) {
	session := exact.New().NewSession()

	_, err := session.Reference(t.Context(), normaliser.UseDatabase{Name: "missing"}, normaliser.Error{Code: 1049})
	assert.NoError(t, err)
	offer, err := session.Reference(t.Context(), statement("COMMIT"), normaliser.OK{})
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Offer{Units: []normaliser.Unit{{
		Route: "commit",
		Key:   normaliser.Key{Database: "", Statement: "COMMIT"},
		Reply: normaliser.OK{},
	}}}, offer)
}

func TestCandidateReplaysTheClaimedReply(t *testing.T) {
	session := exact.New().NewSession()
	claims := []claim{}
	replay := func(_ context.Context, route model.Route, key normaliser.Key) (normaliser.Claimed, error) {
		claims = append(claims, claim{route: route, key: key})
		return normaliser.Claimed{Reply: normaliser.OK{AffectedRows: 1}}, nil
	}

	reply, err := session.Candidate(t.Context(), normaliser.UseDatabase{Name: "shop"}, replay)
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Reply(normaliser.OK{}), reply)
	reply, err = session.Candidate(t.Context(), statement("(SELECT 1)"), replay)
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Reply(normaliser.OK{AffectedRows: 1}), reply)
	reply, err = session.Candidate(t.Context(), statement("/* tag */ SELECT 1"), replay)
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Reply(normaliser.OK{AffectedRows: 1}), reply)
	assert.Equal(t, []claim{
		{route: "(select ?)", key: normaliser.Key{Database: "shop", Statement: "(SELECT 1)"}},
		{route: "select ?", key: normaliser.Key{Database: "shop", Statement: "SELECT 1"}},
	}, claims)
}

func TestUseStatementsSelectTheDatabase(t *testing.T) {
	reference, candidate := exact.New().NewSession(), exact.New().NewSession()
	keys := []normaliser.Key{}
	replay := func(_ context.Context, _ model.Route, key normaliser.Key) (normaliser.Claimed, error) {
		keys = append(keys, key)
		return normaliser.Claimed{Reply: normaliser.OK{}}, nil
	}

	for _, use := range []string{
		"USE tenant_a", "use `tenant``b`;", " USE  shop ",
		"USE /* setup */ tenant_c", "USE tenant_d; -- trailing\n", "/* tag */ USE `tenant/*e*/` # note",
	} {
		offer, err := reference.Reference(t.Context(), statement(use), normaliser.OK{})
		assert.NoError(t, err)
		assert.Equal(t, normaliser.Offer{}, offer)
		offer, err = reference.Reference(t.Context(), statement("SELECT 1"), normaliser.OK{})
		assert.NoError(t, err)
		keys = append(keys, offer.Units[0].Key)
		reply, err := candidate.Candidate(t.Context(), statement(use), replay)
		assert.NoError(t, err)
		assert.Equal(t, normaliser.Reply(normaliser.OK{}), reply)
		_, err = candidate.Candidate(t.Context(), statement("SELECT 1"), replay)
		assert.NoError(t, err)
	}
	expected := []normaliser.Key{}
	for _, database := range []string{"tenant_a", "tenant`b", "shop", "tenant_c", "tenant_d", "tenant/*e*/"} {
		key := normaliser.Key{Database: database, Statement: "SELECT 1"}
		expected = append(expected, key, key)
	}
	assert.Equal(t, expected, keys)
}

func TestStatementsPairWhenTheyParseAlike(t *testing.T) {
	for _, test := range []struct {
		name                 string
		reference, candidate string
	}{
		{name: "Comments", reference: "SELECT id FROM items /* request=7 */", candidate: "/* app:x */ SELECT /* inner */ id FROM items -- tail"},
		{name: "HashComments", reference: "SELECT 1 # tail", candidate: "SELECT 1"},
		{name: "Spacing", reference: "select  id\n\tfrom items where id=1", candidate: "SELECT id FROM items WHERE id = 1"},
		{name: "Quoting", reference: "SELECT `id` FROM `items` WHERE sku = \"fig\"", candidate: "SELECT id FROM items WHERE sku = 'fig'"},
		{name: "Aliases", reference: "SELECT sku s FROM items i", candidate: "SELECT sku AS s FROM items AS i"},
		{name: "Semicolon", reference: "COMMIT;", candidate: "commit"},
		{name: "Escapes", reference: "SELECT 'it''s'", candidate: "SELECT 'it\\'s'"},
		{
			name:      "UnknownHintSpacingAndComments",
			reference: "SELECT /*+ INDEX(items  by_sku) */ id FROM items",
			candidate: "/* tag */ SELECT /*+\n INDEX(items by_sku) */ /* other */ id FROM items -- tail",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, keyOf(t, test.reference), keyOf(t, test.candidate))
		})
	}
}

func TestStatementsThatDifferDoNotPair(t *testing.T) {
	for _, test := range []struct {
		name                 string
		reference, candidate string
	}{
		{name: "Values", reference: "SELECT id FROM items WHERE id = 1", candidate: "SELECT id FROM items WHERE id = 2"},
		{name: "Decimals", reference: "SELECT 1.50", candidate: "SELECT 1.5"},
		{name: "Strings", reference: "SELECT 'fig'", candidate: "SELECT 'Fig'"},
		{name: "StringSpacing", reference: "SELECT 'a  b'", candidate: "SELECT 'a b'"},
		{name: "CommentInString", reference: "SELECT 'a/*b*/'", candidate: "SELECT 'a'"},
		{name: "Null", reference: "SELECT NULL", candidate: "SELECT 'NULL'"},
		{name: "Hex", reference: "SELECT 0x0A", candidate: "SELECT 10"},
		{name: "Negation", reference: "SELECT 1--1", candidate: "SELECT 1"},
		{name: "QuotedName", reference: "SELECT `a``b` FROM t", candidate: "SELECT `a` `b` FROM t"},
		{name: "Names", reference: "SELECT id FROM items", candidate: "SELECT id FROM Items"},
		{name: "Hints", reference: "SELECT /*+ MAX_EXECUTION_TIME(10) */ id FROM items", candidate: "SELECT id FROM items"},
		{name: "Locks", reference: "SELECT id FROM items FOR UPDATE", candidate: "SELECT id FROM items"},
		{name: "UnknownHints", reference: "SELECT /*+ NO_ICP(items) */ id FROM items", candidate: "SELECT id FROM items"},
		{name: "OtherUnknownHints", reference: "SELECT /*+ NO_ICP(items) */ id FROM items", candidate: "SELECT /*+ BKA(items) */ id FROM items"},
		{name: "UnknownHintsStrings", reference: "SELECT /*+ NO_ICP('a  b') */ 1", candidate: "SELECT /*+ NO_ICP('a b') */ 1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.NotEqual(t, keyOf(t, test.reference), keyOf(t, test.candidate))
		})
	}
}

func TestStatementsThatDoNotParseAreNotPaired(t *testing.T) {
	session := exact.New().NewSession()
	unparsed := statement("SELEKT 1")
	offer, err := session.Reference(t.Context(), unparsed, normaliser.OK{})
	assert.NoError(t, err)
	assert.Equal(t, 0, len(offer.Units))
	_, err = session.Candidate(t.Context(), unparsed, nil)
	reason := unparsed.(normaliser.UnparsedQuery).Reason
	assert.Equal(t, error(normaliser.UnsupportedError{Route: "statement", Reason: reason}), err)
}

func TestFailedUseStatementsKeepTheDatabase(t *testing.T) {
	session := exact.New().NewSession()

	_, err := session.Reference(t.Context(), normaliser.UseDatabase{Name: "shop"}, normaliser.OK{})
	assert.NoError(t, err)
	_, err = session.Reference(t.Context(), statement("USE missing"), normaliser.Error{Code: 1049})
	assert.NoError(t, err)
	offer, err := session.Reference(t.Context(), statement("SELECT 1"), normaliser.OK{})
	assert.NoError(t, err)
	assert.Equal(t, normaliser.Key{Database: "shop", Statement: "SELECT 1"}, offer.Units[0].Key)
}

// keyOf is the key a reference statement offers its reply under.
func keyOf(t *testing.T, sql string) normaliser.Key {
	t.Helper()
	offer, err := exact.New().NewSession().Reference(t.Context(), statement(sql), normaliser.OK{})
	assert.NoError(t, err)
	assert.Equal(t, 1, len(offer.Units))
	return offer.Units[0].Key
}

// statement is the first statement of a text command as the proxy hands it over, parsed.
func statement(sql string) normaliser.Command { //nolint:ireturn // Commands are a sum type.
	return normaliser.NewParser().Parse(sql)[0]
}
