package script_test

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/schema"
)

const replacementScript = `
	spectre.egress.http("POST users.example/v1/user").replaces<v1.User, v1.Response>("POST users.example/v1/users", "POST users.example/v1/more").using<v1.User, v1.Response>(
		(request, claims) => ({ value: request.name, values: [claims[0](request).values[0], claims[1](request).values[0]] }),
	);
	spectre.egress.http("POST users.example/v1/list").replacedBy<v1.User, v1.Response>("POST users.example/v1/users").using<v1.Response, v1.Response>(
		(request, response, offers) => offers[0]({ name: response.value }, response),
	);
`

func TestDeclaresReplacements(t *testing.T) {
	program, handle, err := newProgram(t, replacementScript)
	assert.NoError(t, err)

	matches := rules.ActionMatch{Types: []schema.TypeRef{"test.v1.User", "test.v1.Response"}}
	assert.Equal(t, []egressRule{
		{`http("POST users.example/v1/user")`, false, rules.ActionCombine{
			Types: []schema.TypeRef{"test.v1.User", "test.v1.Response"}, UsingTypes: []schema.TypeRef{"test.v1.User", "test.v1.Response"},
			Sources: []string{"POST users.example/v1/users", "POST users.example/v1/more"},
		}},
		{`http("POST users.example/v1/list")`, false, rules.ActionSplit{
			Types: []schema.TypeRef{"test.v1.User", "test.v1.Response"}, UsingTypes: []schema.TypeRef{"test.v1.Response", "test.v1.Response"},
			Callback: 1, Targets: []string{"POST users.example/v1/users"},
		}},
		{`http("POST users.example/v1/users")`, false, matches},
		{`http("POST users.example/v1/more")`, false, matches},
		{`http("POST users.example/v1/users")`, false, matches},
	}, declaredEgress(program, handle))
}

func TestRejectsInvalidReplacements(t *testing.T) {
	const (
		rule     = `spectre.egress.http("POST users.example/v1/user")`
		replaces = rule + `.replaces<v1.User, v1.Response>("POST users.example/v1/users")`
	)
	for name, test := range map[string]struct {
		body    string
		typed   bool
		message string
	}{
		"ReplacesOneTypeArgument": {
			body:    rule + `.replaces<v1.User>("POST users.example/v1/users").using<v1.User, v1.Response>((request) => ({ value: "", values: [] }));`,
			typed:   true,
			message: "Expected 2 type arguments, but got 1.",
		},
		"UsingNoTypeArguments": {
			body:    replaces + `.using(() => ({ value: "", values: [] }));`,
			typed:   true,
			message: "spectre.EgressHTTPCombination.using needs 2 explicit type argument(s)",
		},
		"ClaimReturnsWrongType": {
			body:    replaces + `.using<v1.User, v1.Response>((request, claims) => claims[0](request).name);`,
			typed:   true,
			message: "Property 'name' does not exist",
		},
		"ReplacesArguments": {
			body:    `egress.http("POST users.example/v1/user").replaces("test.v1.User", "test.v1.Response");`,
			message: "spectre.EgressHTTPRule.replaces",
		},
		"UsingNotFunction": {
			body:    `egress.http("POST users.example/v1/user").replaces("test.v1.User", "test.v1.Response", "POST users.example/v1/users").using("test.v1.User", "test.v1.Response", 1);`,
			message: "spectre.EgressHTTPCombination.using requires a function",
		},
	} {
		t.Run(name, func(t *testing.T) {
			body := test.body
			if !test.typed {
				body = untyped + body
			}
			_, _, err := newProgram(t, body)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}
