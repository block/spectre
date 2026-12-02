package session

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/schema"
)

// The Settings interface that scripts see declares every compared setting with the type of its values.
func TestPayloadsDeclareEveryComparedSetting(t *testing.T) {
	loaded := payloadSchema(t)
	declared, err := loaded.Type("spectre.mysql.Settings")
	assert.NoError(t, err)
	rules := newTable()
	expected := []string{}
	for _, field := range declared.Fields {
		expected = append(expected, field.Name)
		how, listed := rules.compared[field.Name]
		assert.True(t, listed, field.Name)
		assert.True(t, field.Optional, field.Name)
		want := declaredType(rules, how)
		assert.True(t, want.Equal(field.Type), "%s is %s, not %s", field.Name, field.Type, want)
	}
	slices.Sort(expected)
	assert.Equal(t, slices.Sorted(slices.Values(rules.comparedNames())), expected)
}

// A context's JSON is a spectre.mysql.Context, so pairings decode against the declared type.
func TestContextJSONIsTheDeclaredContext(t *testing.T) {
	declared, err := payloadSchema(t).Type("spectre.mysql.Context")
	assert.NoError(t, err)
	context := Context{
		Settings: map[string]SettingValue{
			"foreign_key_checks": Flag(true), "sql_select_limit": Integer(18446744073709551615),
			"lc_time_names": Text("en_US"), "character_set_results": NullSetting{},
			"sql_mode": Modes{}, "time_zone": TimeZoneOffset{Minutes: -570},
		},
		Variables: map[string]Value{
			"a": SignedValue(-5), "b": UnsignedValue(18446744073709551615), "c": DecimalValue("2.50"), "d": DoubleValue(1e21),
			"e": StringValue{Value: "x", Collation: "utf8mb4_bin"}, "f": NullValue{},
		},
		Characteristics: Characteristics{Isolation: ReadCommitted, ReadOnly: true},
	}
	for name, zone := range map[string]SettingValue{"System": SystemTimeZone{}, "Named": NamedTimeZone("Australia/Sydney")} {
		t.Run(name, func(t *testing.T) {
			context.Settings["time_zone"] = zone
			data, err := json.Marshal(context)
			assert.NoError(t, err)
			_, err = schema.Decode(declared, data)
			assert.NoError(t, err)
		})
	}
	context.Settings["time_zone"] = TimeZoneOffset{Minutes: -570}
	data, err := json.Marshal(context)
	assert.NoError(t, err)
	assert.Equal(t, `{"settings":{"character_set_results":null,"foreign_key_checks":true,`+
		`"lc_time_names":"en_US","sql_mode":[],"sql_select_limit":18446744073709551615,`+
		`"time_zone":{"kind":"offset","minutes":-570}},"variables":{"a":{"type":"integer","value":-5},`+
		`"b":{"type":"integer","value":18446744073709551615},"c":{"type":"decimal","value":"2.50"},`+
		`"d":{"type":"double","value":1e+21},"e":{"type":"string","value":"x","collation":"utf8mb4_bin"},"f":null},`+
		`"characteristics":{"isolation":"READ-COMMITTED","readOnly":true,"consistentSnapshot":false}}`, string(data))
}

// Zones that differ only in case are the same zone, so they pair.
func TestNamedTimeZonesPairWithoutRegardToCase(t *testing.T) {
	data, err := json.Marshal(NamedTimeZone("Australia/Sydney"))
	assert.NoError(t, err)
	assert.Equal(t, `{"kind":"named","name":"australia/sydney"}`, string(data))
}

func payloadSchema(t *testing.T) *schema.Schema {
	t.Helper()
	payloads, err := os.ReadFile("../scripted/payloads.d.ts")
	assert.NoError(t, err)
	loaded, err := schema.ParseSources(t.Context(), nil, string(payloads))
	assert.NoError(t, err)
	return loaded
}

// declaredType is the schema type that a setting's values have in the payload declarations.
func declaredType(rules *table, how setting) schema.Type {
	var declared schema.Type
	switch how.kind {
	case boolean:
		declared = schema.BooleanType{}
	case integer:
		declared = schema.BigIntType{}
	case enum:
		declared = schema.EnumType{Literals: slices.Sorted(slices.Values(how.values))}
	case modes:
		literals := []string{}
		for _, mode := range rules.modes {
			if mode != "NOT_USED" {
				literals = append(literals, string(mode))
			}
		}
		slices.Sort(literals)
		declared = schema.ListType{Element: schema.EnumType{Literals: literals}}
	case timeZone:
		declared = &schema.UnionType{Name: Some(schema.TypeRef("spectre.mysql.TimeZone")), Members: []*schema.ObjectType{
			{Name: "spectre.mysql.NamedTimeZone"}, {Name: "spectre.mysql.SystemTimeZone"}, {Name: "spectre.mysql.TimeZoneOffset"},
		}}
	case text, characterSet, collation, locale:
		declared = schema.StringType{}
	}
	if how.nullable {
		return schema.NullableType{Type: declared}
	}
	return declared
}
