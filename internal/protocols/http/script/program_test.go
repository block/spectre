package script_test

import (
	"testing"
	"testing/fstest"

	"github.com/alecthomas/assert/v2"
	. "github.com/alecthomas/types/optional"

	"github.com/block/spectre/internal/comparison/javascript"
	"github.com/block/spectre/internal/comparison/rules"
	"github.com/block/spectre/internal/protocols/http/script"
	"github.com/block/spectre/internal/schema"
)

func TestDeclaresRulesAndEndpoints(t *testing.T) {
	program, handle, err := compile(t, fstest.MapFS{
		"weather.ts": scriptFile(`
			spectre.ingress.http("GET /v1/forecast").match<v1.Response>();
			spectre.ingress.http("GET /v2/forecast").match<v1.Response>();
			spectre.egress.http("GET weather.example/v1/forecast").match<v1.Response>();
		`),
	})
	assert.NoError(t, err)

	typed := rules.ActionMatch{Types: []schema.TypeRef{"test.v1.Response"}}
	assert.Equal(t, []rule{{`http("GET /v1/forecast")`, typed}, {`http("GET /v2/forecast")`, typed}}, declaredRules(program, handle))
	assert.Equal(t, []egressRule{{`http("GET weather.example/v1/forecast")`, false, typed}}, declaredEgress(program, handle))
}

func TestDeclaresTextAndBytesBodies(t *testing.T) {
	program, handle, err := newProgram(t, `
		spectre.ingress.http("GET /v1/download").match<spectre.Bytes>(({ status, body }) => ({ status, body: { size: body?.size ?? 0, sha256: "" } }));
		spectre.egress.http("PUT storage.example/{bucket}/{key...}").match<spectre.Bytes>();
		spectre.egress.http("POST storage.example/{bucket}/{key...}").match<spectre.Text>();
	`)
	assert.NoError(t, err)

	assert.Equal(t, []rules.Rule[script.IngressSelector]{{
		Selector: script.IngressSelector{Request: script.RequestPattern{Pattern: "GET /v1/download"}, Status: script.StatusAny{}},
		Action:   rules.ActionMatch{Types: []schema.TypeRef{javascript.BytesTypeName}, Normalise: Some(0)},
	}}, handle.Declared(program).Ingress.Rules)
	assert.Equal(t, []egressRule{
		{`http("PUT storage.example/{bucket}/{key...}")`, false, rules.ActionMatch{Types: []schema.TypeRef{javascript.BytesTypeName}}},
		{`http("POST storage.example/{bucket}/{key...}")`, false, rules.ActionMatch{Types: []schema.TypeRef{javascript.TextTypeName}}},
	}, declaredEgress(program, handle))
}

func TestMatchesNamedUnions(t *testing.T) {
	program, handle, err := newProgram(t, `
		type Local = v1.Square | v1.Circle;
		spectre.ingress.http("GET /v1/shape").match<v1.Shape>();
		spectre.ingress.http("GET /v1/local").match<Local>();
	`)
	assert.NoError(t, err)

	shape, err := program.Schema().Named("test.v1.Shape")
	assert.NoError(t, err)
	members := []*schema.ObjectType{objectType(t, program, "test.v1.Circle"), objectType(t, program, "test.v1.Square")}
	assert.Equal(t, schema.Type(&schema.UnionType{Name: Some(schema.TypeRef("test.v1.Shape")), Discriminant: "kind", Members: members}), shape)
	assert.Equal(t, []rule{
		{`http("GET /v1/shape")`, rules.ActionMatch{Types: []schema.TypeRef{"test.v1.Shape"}}},
		{`http("GET /v1/local")`, rules.ActionMatch{Types: []schema.TypeRef{"Local"}}},
	}, declaredRules(program, handle))
}

func TestDeclaresConnectError(t *testing.T) {
	program, _, err := newProgram(t, ``)
	assert.NoError(t, err)

	declared, err := program.Schema().Type(script.ConnectError)
	assert.NoError(t, err)
	assert.Equal(t, schema.TypeRef(script.ConnectError), declared.Name)
}

func TestDeclaresEgressRulesInOrder(t *testing.T) {
	program, handle, err := newProgram(t, `
		spectre.egress.http("GET weather.example/v1/forecast").map<v1.Response, v1.Response>((response) => response);
		spectre.egress.http("GET weather.example/v1/forecast").match<v1.Response>((request) => request);
		spectre.egress.http("GET weather.example/v1/users").optional().compare<v1.User>((reference, candidate) => reference.name === candidate.name);
		spectre.egress.http("GET weather.example/v1/health").ignore();
		spectre.egress.http("GET weather.example/v1/user").optional().replaces<v1.User, v1.User>("GET weather.example/v1/users").using<v1.User, v1.User>(
			(request, claims) => claims[0](request),
		);
	`)
	assert.NoError(t, err)

	assert.Equal(t, []egressRule{
		{`http("GET weather.example/v1/forecast")`, false, rules.ActionMap{Types: []schema.TypeRef{"test.v1.Response", "test.v1.Response"}}},
		{`http("GET weather.example/v1/forecast")`, false, rules.ActionMatch{Types: []schema.TypeRef{"test.v1.Response"}, Normalise: Some(0)}},
		{`http("GET weather.example/v1/users")`, true, rules.ActionCompare{Types: []schema.TypeRef{"test.v1.User"}, Callback: Some(0)}},
		{`http("GET weather.example/v1/health")`, false, rules.ActionIgnore{}},
		{`http("GET weather.example/v1/user")`, true, rules.ActionCombine{
			Types: []schema.TypeRef{"test.v1.User", "test.v1.User"}, UsingTypes: []schema.TypeRef{"test.v1.User", "test.v1.User"},
			Sources: []string{"GET weather.example/v1/users"},
		}},
		{`http("GET weather.example/v1/users")`, false, rules.ActionMatch{Types: []schema.TypeRef{"test.v1.User", "test.v1.User"}}},
	}, declaredEgress(program, handle))
}

func TestRegistersRulesInOrder(t *testing.T) {
	program, handle, err := newProgram(t, `
		spectre.ingress.http("GET /_status").ignore();
		spectre.ingress.http("/").status(500, 503).match<spectre.Text>(({ status }) => ({ status }));
		spectre.ingress.http((request) => request.path.startsWith("/v2/")).status((status) => status >= 400).ignore();
		const forecast = spectre.ingress.http("GET /v1/forecast");
		forecast.status(404).match<v1.User>();
		forecast.map<v1.Response, v1.Response>((response) => response);
		forecast.compare<v1.Response>((reference, candidate) => reference.status === candidate.status);
		spectre.ingress.http("GET /v1/anything").match<unknown>();
		spectre.ingress.http("/").responseHeader("x-served-by", "rails").requestHeader("x-synthetic", "true").status(502).responseHeader("Retry-After", (value) => value !== undefined).ignore();
		spectre.ingress.http("GET /v1/forecast").ignore();
	`)
	assert.NoError(t, err)

	assert.Equal(t, []rule{
		{`http("GET /_status")`, rules.ActionIgnore{}},
		{`http("/").status(500, 503)`, rules.ActionMatch{Types: []schema.TypeRef{javascript.TextTypeName}, Normalise: Some(0)}},
		{`http(<function>).status(<function>)`, rules.ActionIgnore{}},
		{`http("GET /v1/forecast").status(404)`, rules.ActionMatch{Types: []schema.TypeRef{"test.v1.User"}}},
		{`http("GET /v1/forecast")`, rules.ActionMap{Types: []schema.TypeRef{"test.v1.Response", "test.v1.Response"}, Callback: 0}},
		{`http("GET /v1/forecast")`, rules.ActionCompare{Types: []schema.TypeRef{"test.v1.Response"}, Callback: Some(0)}},
		{`http("GET /v1/anything")`, rules.ActionMatch{Types: []schema.TypeRef{javascript.UnknownTypeName}}},
		{`http("/").requestHeader("X-Synthetic", "true").status(502).responseHeader("Retry-After", <function>).responseHeader("X-Served-By", "rails")`, rules.ActionIgnore{}},
		{`http("GET /v1/forecast")`, rules.ActionIgnore{}},
	}, declaredRules(program, handle))
	evaluator, err := program.NewEvaluator(t.Context())
	assert.NoError(t, err)
	evaluator.Close()
}

func TestRejectsUncheckedRegistrations(t *testing.T) {
	for name, test := range map[string]struct {
		files   fstest.MapFS
		message string
	}{
		"MissingTypeArgument": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("GET /v1/forecast").match();`)},
			message: "scripts/test.ts:1:72: spectre.IngressHTTPRule.match needs 1 explicit type argument(s)",
		},
		"IgnoreTypeArgument": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("GET /_status").ignore<v1.Response>();`)},
			message: "Expected 0 type arguments, but got 1.",
		},
		"UnknownEgress": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.egress.http("GET weather.example/v1/forecast").match<unknown>();`)},
			message: "only ingress rules may compare bodies as unknown",
		},
		"UnionEgress": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.egress.http("GET weather.example/v1/shape").match<v1.Shape>();`)},
			message: "expected an object type, found test.v1.Shape",
		},
		"UnnamedUnionBody": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("GET /v1/shape").match<v1.Circle | v1.Square>();`)},
			message: "object types must be declared by name",
		},
		"DuplicateScriptUnionName": {
			files: fstest.MapFS{
				"a.ts": scriptFile(`type Same = v1.Circle | v1.Square; spectre.ingress.http("GET /a").match<Same>();`),
				"b.ts": scriptFile(`type Same = v1.Square | v1.Circle; spectre.ingress.http("GET /b").match<Same>();`),
			},
			message: `types declared at scripts/a.ts:1:`,
		},
		"ScalarBody": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("GET /root").match<string>();`)},
			message: "spectre.IngressHTTPRule.match type argument string: object types must be declared by name",
		},
		"MapReturnsWrongBody": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("/").map<v1.Response, v1.Response>(() => ({ body: { value: 1 } }));`)},
			message: "is not assignable to type",
		},
		"CompareReturnsNumber": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("/").compare<v1.Response>(() => 1);`)},
			message: "error TS",
		},
		"NormaliserReturnsWrongBody": {
			files:   fstest.MapFS{"test.ts": scriptFile(`spectre.ingress.http("/").match<v1.Response>(() => ({ body: { value: 1 } }));`)},
			message: "is not assignable to parameter of type '(response: Response<Response>) => Response<Response>'",
		},
		"DuplicateScriptTypeName": {
			files: fstest.MapFS{
				"a.ts": scriptFile(`export interface Same { value: string } spectre.egress.http("GET a.example/x").match<Same>();`),
				"b.ts": scriptFile(`interface Same { value: string } spectre.egress.http("GET b.example/y").match<Same>();`),
			},
			message: `types declared at scripts/a.ts:1:`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := compile(t, test.files)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

func TestRejectsInvalidEndpointDeclarations(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		message string
	}{
		"NoPattern":        {body: `egress.http();`, message: "spectre.egress.http requires a pattern"},
		"EmptyPattern":     {body: `egress.http("");`, message: "spectre.egress.http pattern must be a non-empty string"},
		"NonStringPattern": {body: `egress.http(1);`, message: "spectre.egress.http pattern must be a non-empty string"},
		"Function":         {body: `egress.http(() => true);`, message: "spectre.egress.http pattern must be a non-empty string"},
		"MatchNoType":      {body: `egress.http("GET weather.example/v1/forecast").match();`, message: "spectre.EgressHTTPRule.match type must be a non-empty string"},
		"MatchEmptyType":   {body: `egress.http("GET weather.example/v1/forecast").match("");`, message: "spectre.EgressHTTPRule.match type must be a non-empty string"},
		"OptionalWithArgs": {body: `egress.http("GET weather.example/v1/forecast").optional(true);`, message: "spectre.EgressHTTPRule.optional takes no arguments"},
		"EgressWithoutHost": {
			body:    `spectre.egress.http("GET /v1/forecast").match<v1.Response>();`,
			message: `spectre.egress.http: pattern "GET /v1/forecast" must have the form "<METHOD> <host>/<path>"`,
		},
		"EgressWithoutMethod": {
			body:    `spectre.egress.http("weather.example/v1/forecast").match<v1.Response>();`,
			message: `must have the form "<METHOD> <host>/<path>"`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := newProgram(t, untyped+test.body)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

func TestRejectsInvalidRules(t *testing.T) {
	for name, test := range map[string]struct {
		body    string
		message string
	}{
		"NoSelector":       {body: `ingress.http();`, message: "spectre.ingress.http requires a pattern or a function"},
		"EmptyPattern":     {body: `ingress.http("");`, message: "spectre.ingress.http pattern must be a non-empty string"},
		"NonStringPattern": {body: `ingress.http(1);`, message: "spectre.ingress.http pattern must be a non-empty string"},
		"Host": {
			body:    `ingress.http("GET weather.example/v1/forecast");`,
			message: `spectre.ingress.http pattern "GET weather.example/v1/forecast" must have the form "[<METHOD> ]/<path>"`,
		},
		"NoPath":            {body: `ingress.http("GET");`, message: `must have the form "[<METHOD> ]/<path>"`},
		"MatchNoType":       {body: `ingress.http("/").match();`, message: "spectre.IngressHTTPRule.match type must be a non-empty string"},
		"MatchEmptyType":    {body: `ingress.http("/").match("");`, message: "spectre.IngressHTTPRule.match type must be a non-empty string"},
		"MatchNotFunction":  {body: `ingress.http("/").match("test.v1.Response", 1);`, message: "spectre.IngressHTTPRule.match requires a function"},
		"MatchThreeArgs":    {body: `ingress.http("/").match("test.v1.Response", () => ({}), 1);`, message: "spectre.IngressHTTPRule.match requires a function"},
		"MapNoFunction":     {body: `ingress.http("/").map("test.v1.Response", "test.v1.Response");`, message: "spectre.IngressHTTPRule.map requires a function"},
		"CompareNoFunction": {body: `ingress.http("/").compare("test.v1.Response");`, message: "spectre.IngressHTTPRule.compare requires a function"},
		"IgnoreArgument":    {body: `ingress.http("/").ignore(1);`, message: "spectre.IngressHTTPRule.ignore takes no arguments"},
		"StatusNone":        {body: `ingress.http("/").status();`, message: "spectre.IngressHTTPRule.status requires status codes or a function"},
		"StatusBelowRange":  {body: `ingress.http("/").status(99);`, message: "spectre.IngressHTTPRule.status code 99 must be an integer from 100 to 599"},
		"StatusAboveRange":  {body: `ingress.http("/").status(600);`, message: "must be an integer from 100 to 599"},
		"StatusFraction":    {body: `ingress.http("/").status(200.5);`, message: "must be an integer from 100 to 599"},
		"StatusString":      {body: `ingress.http("/").status("200");`, message: "must be an integer from 100 to 599"},
		"StatusRepeated":    {body: `ingress.http("/").status(500, 500);`, message: "spectre.IngressHTTPRule.status code 500 is repeated"},
		"StatusTwice":       {body: `ingress.http("/").status(500).status(503);`, message: "spectre.IngressHTTPRule.status is already set for this rule"},
		"StatusMixed":       {body: `ingress.http("/").status(() => true, 500);`, message: "takes either status codes or one function"},
		"HeaderNoValue":     {body: `ingress.http("/").responseHeader("Accept");`, message: "spectre.IngressHTTPRule.responseHeader requires a header name and a value or a function"},
		"HeaderEmptyName":   {body: `ingress.http("/").responseHeader("", "x");`, message: "spectre.IngressHTTPRule.responseHeader header name must be a non-empty string"},
		"HeaderBadName":     {body: `ingress.http("/").responseHeader("Content Type", "x");`, message: `spectre.IngressHTTPRule.responseHeader header name "Content Type" is not valid`},
		"HeaderNotString":   {body: `ingress.http("/").responseHeader("Accept", 1);`, message: "spectre.IngressHTTPRule.responseHeader value must be a string or a function"},
		"RequestHeaderTwice": {
			body:    `ingress.http("/").requestHeader("Accept", "a").requestHeader("ACCEPT", "b");`,
			message: `spectre.IngressHTTPRule.requestHeader header "Accept" is already set for this rule`,
		},
		"RequestHeaderBadName": {body: `ingress.http("/").requestHeader("a:b", "x");`, message: `spectre.IngressHTTPRule.requestHeader header name "a:b" is not valid`},
		"HeaderTwice":          {body: `ingress.http("/").responseHeader("Accept", "a").responseHeader("accept", () => true);`, message: `spectre.IngressHTTPRule.responseHeader header "Accept" is already set for this rule`},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := newProgram(t, untyped+test.body)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

func TestAcceptsRulesWithTheSameSelectors(t *testing.T) {
	_, _, err := newProgram(t, untyped+`
		ingress.http("/").status(500).ignore();
		ingress.http("/").status(500, 503).ignore();
		ingress.http("/").status(() => true).ignore();
		ingress.http("/").status(() => false).ignore();
		ingress.http(() => true).ignore();
		ingress.http(() => false).ignore();
		ingress.http("/").responseHeader("Accept", "a").ignore();
		ingress.http("/").responseHeader("Accept", "b").ignore();
		ingress.http("/").responseHeader("Accept", "a").responseHeader("Vary", "c").ignore();
		ingress.http("/").responseHeader("Accept", () => true).ignore();
		ingress.http("/").responseHeader("Accept", () => false).ignore();
		ingress.http("/").requestHeader("Accept", "a").ignore();
		ingress.http("/").requestHeader("Accept", "a").responseHeader("Accept", "a").ignore();
		ingress.http("/").requestHeader("Accept", "a").responseHeader("Accept", "a").ignore();
		ingress.http("/").status(500).ignore();
	`)
	assert.NoError(t, err)
}
