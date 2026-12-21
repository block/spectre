package script_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

func TestRejectsInvalidScripts(t *testing.T) {
	for name, test := range map[string]struct {
		scripts map[string]string
		message string
	}{
		"IngressHost": {
			scripts: map[string]string{"weather.ts": module(`spectre.ingress.http("GET weather.example/v1/forecast").match<v1.Response>();`)},
			message: `must have the form "[<METHOD> ]/<path>"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			scripts, _, err := newScripts(t, test.scripts)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
			assert.Equal(t, (*comparison.Scripts)(nil), scripts)
		})
	}
}

func TestRejectsEndpointsAbsentFromSchema(t *testing.T) {
	for name, test := range map[string]struct {
		typeName string
		pattern  string
	}{
		"Missing":   {typeName: "test.v1.Missing", pattern: "GET weather.example/v1/forecast"},
		"Operation": {typeName: "test.v1.Service.Get", pattern: "GET weather.example/v1/forecast"},
		"NotAName":  {typeName: "not a name", pattern: "GET weather.example/v1/forecast"},
	} {
		t.Run(name, func(t *testing.T) {
			// The cast skips type checking, so the type reaches the schema check.
			_, _, err := newScripts(t, map[string]string{
				"weather.ts": module(`(spectre.egress.http("` + test.pattern + `").match as any)("` + test.typeName + `");`),
			})
			assert.Error(t, err)
			assert.Contains(t, err.Error(), `resolve endpoint "`+test.pattern+`"`)
			assert.Contains(t, err.Error(), `type "`+test.typeName+`" is not declared`)
		})
	}
}

func TestRejectsRulesAbsentFromSchema(t *testing.T) {
	// The cast skips type checking, so the type reaches the schema check.
	_, _, err := newScripts(t, map[string]string{
		"weather.ts": module(`(spectre.ingress.http("GET /v1/forecast").match as any)("test.v1.Missing");`),
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "spectre.IngressHTTPRule.match")
	assert.Contains(t, err.Error(), `type "test.v1.Missing" is not declared`)
}

func TestLoadsRulesFromEveryScript(t *testing.T) {
	scripts, handle, err := newScripts(t, map[string]string{
		"users/user.ts": module(`spectre.egress.http("GET weather.example/v1/forecast").match<v1.Query>();`),
		"weather.ts": module(`
			spectre.ingress.http("GET /v1/forecast").match<v1.Response>();
			spectre.ingress.http("GET /_status").ignore();
		`),
		"README.md": "Not a script.",
	})
	assert.NoError(t, err)

	endpoints := []string{}
	for _, endpoint := range scripts.Endpoints() {
		endpoints = append(endpoints, fmt.Sprintf("%s %s %q %q", endpoint.Direction(), endpoint.Protocol(), endpoint.Pattern(), endpoint.Type()))
	}
	assert.Equal(t, []string{`egress http "GET weather.example/v1/forecast" "test.v1.Query"`}, endpoints)
	declared := []rule{}
	for _, value := range handle.Declared(scripts.Program()).Ingress.Rules {
		declared = append(declared, rule{value.Selector.String(), value.Action})
	}
	assert.Equal(t, []rule{
		{`http("GET /v1/forecast")`, rules.ActionMatch{Types: []schema.TypeRef{"test.v1.Response"}}},
		{`http("GET /_status")`, rules.ActionIgnore{}},
	}, declared)
}

func TestSelectsTheFirstRuleThatSelectsAResponse(t *testing.T) {
	scripts, handle := loadScripts(t, `
		spectre.ingress.http("/").status(500).match<spectre.Text>();
		spectre.ingress.http((request) => request.path.startsWith("/v2/")).status((status) => status >= 400).ignore();
		spectre.ingress.http("/").status(503).responseHeader("Retry-After", (value) => value !== undefined).responseHeader("x-served-by", "rails").ignore();
		spectre.ingress.http("/").responseHeader("Content-Type", (type) => type?.startsWith("text/html") ?? false).match<spectre.Text>();
		spectre.ingress.http("/v3/").requestHeader("X-Synthetic", "true").requestHeader("Accept", (value) => value === undefined).ignore();
		spectre.ingress.http("GET /v1/forecast").match<v1.Response>();
	`)
	declared := handle.Declared(scripts.Program()).Ingress.Rules
	v3 := func(header http.Header) script.Request {
		return script.Request{Method: "GET", Path: "/v3/forecast", Header: header}
	}
	v2, v1 := script.Request{Method: "GET", Path: "/v2/forecast"}, script.Request{Method: "GET", Path: "/v1/forecast"}
	html := http.Header{"Content-Type": {"text/html; charset=utf-8"}}
	retry := http.Header{"Retry-After": {"5"}, "X-Served-By": {"rails"}}
	for name, test := range map[string]struct {
		rules    []script.Rule
		request  script.Request
		response script.Response
		expected Option[script.Rule]
	}{
		"Status":          {rules: declared, request: v2, response: script.Response{Status: 500}, expected: Some(declared[0])},
		"Functions":       {rules: declared, request: v2, response: script.Response{Status: 404}, expected: Some(declared[1])},
		"Headers":         {rules: declared, request: v1, response: script.Response{Status: 503, Header: retry}, expected: Some(declared[2])},
		"HeaderAbsent":    {rules: declared, request: v1, response: script.Response{Status: 503, Header: http.Header{"X-Served-By": {"rails"}}}, expected: Some(declared[5])},
		"HeaderDiffers":   {rules: declared, request: v1, response: script.Response{Status: 503, Header: http.Header{"Retry-After": {"5"}, "X-Served-By": {"go"}}}, expected: Some(declared[5])},
		"HeaderJoined":    {rules: declared, request: v1, response: script.Response{Status: 503, Header: http.Header{"Retry-After": {"5"}, "X-Served-By": {"rails", "go"}}}, expected: Some(declared[5])},
		"HeaderFunction":  {rules: declared, request: v1, response: script.Response{Status: 200, Header: html}, expected: Some(declared[3])},
		"RequestHeaders":  {rules: declared[4:], request: v3(http.Header{"X-Synthetic": {"true"}}), response: script.Response{Status: 200}, expected: Some(declared[4])},
		"RequestValue":    {rules: declared[4:5], request: v3(http.Header{"X-Synthetic": {"false"}}), response: script.Response{Status: 200}, expected: None[script.Rule]()},
		"RequestFunction": {rules: declared[4:5], request: v3(http.Header{"X-Synthetic": {"true"}, "Accept": {"*/*"}}), response: script.Response{Status: 200}, expected: None[script.Rule]()},
		"RequestRejected": {rules: declared, request: v1, response: script.Response{Status: 404}, expected: Some(declared[5])},
		"StatusRejected":  {rules: declared[:2], request: v2, response: script.Response{Status: 200}, expected: None[script.Rule]()},
		"NoRules":         {request: script.Request{Method: "GET", Path: "/"}, response: script.Response{Status: 200}, expected: None[script.Rule]()},
	} {
		t.Run(name, func(t *testing.T) {
			selected, err := script.SelectRules(t.Context(), scripts, handle, test.rules, test.request, test.response)
			assert.NoError(t, err)
			assert.Equal(t, script.Selected{Deciding: test.expected}, selected)
		})
	}
}

func TestSelectsMapRulesBeforeTheDecidingRule(t *testing.T) {
	scripts, handle := loadScripts(t, `
		spectre.ingress.http("/").map<v1.Response, v1.Response>((response) => response);
		spectre.ingress.http("/").status(500).map<v1.Response, v1.Response>((response) => response);
		spectre.ingress.http("/").status(404).compare<v1.Response>(() => true);
		spectre.ingress.http("/").match<v1.Response>();
	`)
	declared := handle.Declared(scripts.Program()).Ingress.Rules
	request := script.Request{Method: "GET", Path: "/"}
	for name, test := range map[string]struct {
		status   int
		expected script.Selected
	}{
		"Matched":  {status: 200, expected: script.Selected{Maps: []rules.ActionMap{declared[0].Action.(rules.ActionMap)}, Deciding: Some(declared[3])}},
		"Compared": {status: 404, expected: script.Selected{Maps: []rules.ActionMap{declared[0].Action.(rules.ActionMap)}, Deciding: Some(declared[2])}},
		"Mapped twice": {status: 500, expected: script.Selected{
			Maps:     []rules.ActionMap{declared[0].Action.(rules.ActionMap), declared[1].Action.(rules.ActionMap)},
			Deciding: Some(declared[3]),
		}},
	} {
		t.Run(name, func(t *testing.T) {
			selected, err := script.SelectRules(t.Context(), scripts, handle, declared, request, script.Response{Status: test.status})
			assert.NoError(t, err)
			assert.Equal(t, test.expected, selected)
		})
	}
}

func TestReportsFailingSelectorFunctions(t *testing.T) {
	scripts, handle := loadScripts(t, `
		spectre.ingress.http("/").status(() => "yes" as unknown as boolean).ignore();
		spectre.ingress.http(() => { throw new Error("no"); }).ignore();
	`)
	declared := handle.Declared(scripts.Program()).Ingress.Rules
	_, err := script.SelectRules(t.Context(), scripts, handle, declared[:1], script.Request{Method: "GET", Path: "/"}, script.Response{Status: 500})
	assert.EqualError(t, err, `JavaScript selector of rule http("/").status(<function>) returned a value that is not a boolean`)
	_, err = script.SelectRules(t.Context(), scripts, handle, declared[1:], script.Request{Method: "GET", Path: "/"}, script.Response{Status: 500})
	assert.EqualError(t, err, `JavaScript selector of rule http(<function>) threw an exception`)
}
