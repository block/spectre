package authz_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/httpservice/authz"
	"github.com/block/spectre/internal/logger"
)

const callerPolicy = `
import { parseSPIFFE, parseXFCC, type Request } from "spectre.authz";

export default function authorize(request: Request): boolean {
	if (request.method !== "POST" || !request.path.startsWith("/spectre.v1.SpectreService/")) {
		return false;
	}
	// The sidecar appends its immediate peer's certificate, so trust only the last one.
	const certificates = parseXFCC(request.headers["x-forwarded-client-cert"]);
	const peer = certificates.length === 0 ? undefined : certificates[certificates.length - 1].uri;
	const id = peer === undefined ? undefined : parseSPIFFE(peer);
	return id?.namespace === "spectre" && id.serviceAccount === "status";
}
`

func writePolicy(t *testing.T, name, source string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	assert.NoError(t, os.WriteFile(path, []byte(source), 0o600))
	return path
}

func newHandler(t *testing.T, config authz.Config) http.Handler {
	t.Helper()
	handler, err := authz.New(t.Context(), config, http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	}))
	assert.NoError(t, err)
	return handler
}

func policyConfig(t *testing.T, source string) authz.Config {
	t.Helper()
	config := authz.NewConfig()
	config.Policy = writePolicy(t, "policy.ts", source)
	return config
}

func serve(handler http.Handler, method, path string, header http.Header) int {
	request := httptest.NewRequest(method, path, nil)
	request.Header = header
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response.Code
}

func TestPolicyDecidesEachRequest(t *testing.T) {
	handler := newHandler(t, policyConfig(t, callerPolicy))
	const procedure = "/spectre.v1.SpectreService/ClearDivergences"
	for _, test := range []struct {
		name   string
		method string
		path   string
		header http.Header
		status int
	}{
		{
			name:   "Allowed",
			method: http.MethodPost,
			path:   procedure,
			header: http.Header{"X-Forwarded-Client-Cert": {"By=spiffe://cluster.local/ns/spectre/sa/server;URI=spiffe://cluster.local/ns/spectre/sa/status"}},
			status: http.StatusNoContent,
		},
		{
			name:   "OtherCaller",
			method: http.MethodPost,
			path:   procedure,
			header: http.Header{"X-Forwarded-Client-Cert": {"URI=spiffe://cluster.local/ns/other/sa/default"}},
			status: http.StatusForbidden,
		},
		{
			name:   "ForgedEarlierElement",
			method: http.MethodPost,
			path:   procedure,
			header: http.Header{"X-Forwarded-Client-Cert": {"URI=spiffe://cluster.local/ns/spectre/sa/status,URI=spiffe://cluster.local/ns/other/sa/default"}},
			status: http.StatusForbidden,
		},
		{
			name:   "MalformedHeader",
			method: http.MethodPost,
			path:   procedure,
			header: http.Header{"X-Forwarded-Client-Cert": {`URI="spiffe://cluster.local/ns/spectre/sa/status`}},
			status: http.StatusForbidden,
		},
		{name: "NoCaller", method: http.MethodPost, path: procedure, header: http.Header{}, status: http.StatusForbidden},
		{
			name:   "OtherMethod",
			method: http.MethodGet,
			path:   procedure,
			header: http.Header{"X-Forwarded-Client-Cert": {"URI=spiffe://cluster.local/ns/spectre/sa/status"}},
			status: http.StatusForbidden,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.status, serve(handler, test.method, test.path, test.header))
		})
	}
}

func TestModuleFunctions(t *testing.T) {
	for _, test := range []struct {
		name string
		// check is a boolean expression over the request, whose XFCC header is xfcc.
		check string
		xfcc  []string
	}{
		{
			name:  "ParseXFCC",
			check: `JSON.stringify(parseXFCC(request.headers["x-forwarded-client-cert"])) === JSON.stringify([{hash: "aa", uri: "spiffe://a/first", dns: []}, {by: "spiffe://a/server", subject: "CN=b", dns: ["b.example"]}])`,
			xfcc:  []string{`Hash=aa;URI=spiffe://a/first`, `By=spiffe://a/server;Subject="CN=b";DNS=b.example`},
		},
		{name: "ParseXFCCOfString", check: `parseXFCC("URI=spiffe://a/b")[0].uri === "spiffe://a/b"`},
		{name: "ParseXFCCOfNoHeader", check: `parseXFCC(request.headers["x-forwarded-client-cert"]).length === 0`},
		{
			name:  "ParseSPIFFE",
			check: `JSON.stringify(parseSPIFFE("spiffe://cluster.local/ns/spectre/sa/server")) === JSON.stringify({trustDomain: "cluster.local", path: "/ns/spectre/sa/server", namespace: "spectre", serviceAccount: "server"})`,
		},
		{name: "ParseSPIFFEOfOtherURI", check: `parseSPIFFE("https://example.org/a") === undefined`},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := "import { parseSPIFFE, parseXFCC, type Request } from \"spectre.authz\";\n" +
				"export default (request: Request): boolean => " + test.check + ";\n"
			handler := newHandler(t, policyConfig(t, source))
			header := http.Header{}
			for _, value := range test.xfcc {
				header.Add("X-Forwarded-Client-Cert", value)
			}
			assert.Equal(t, http.StatusNoContent, serve(handler, http.MethodPost, "/", header))
		})
	}
}

func TestFailingPolicyDenies(t *testing.T) {
	for _, test := range []struct {
		name   string
		source string
	}{
		{name: "Throws", source: `export default function authorize(): boolean { throw new Error("broken"); }`},
		{name: "RunsTooLong", source: `export default function authorize(): boolean { for (;;) {} }`},
		{name: "ReturnsNonBoolean", source: `export default function authorize(): boolean { return "yes" as unknown as boolean; }`},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := policyConfig(t, test.source)
			config.Timeout = 10 * time.Millisecond
			handler := newHandler(t, config)
			// A runtime that ran out of time is replaced, so later requests still run the policy.
			for range 2 {
				assert.Equal(t, http.StatusForbidden, serve(handler, http.MethodPost, "/", http.Header{}))
			}
		})
	}
}

func TestDenialIsLogged(t *testing.T) {
	for _, test := range []struct {
		name     string
		source   string
		expected map[string]string
	}{
		{name: "False", source: `export default (): boolean => false;`, expected: map[string]string{}},
		{
			name:     "Deny",
			source:   "import { deny } from \"spectre.authz\";\nexport default () => deny(\"no caller certificate\");",
			expected: map[string]string{"reason": "no caller certificate"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			ctx := logger.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&output, nil)))
			handler := newHandler(t, policyConfig(t, test.source))
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/spectre.v1.SpectreService/ClearDivergences", nil)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			// The reason is only for the server's operators, so the client never sees it.
			assert.Equal(t, http.StatusForbidden, response.Code)
			assert.Equal(t, "Forbidden\n", response.Body.String())
			var record map[string]string
			assert.NoError(t, json.Unmarshal(output.Bytes(), &record))
			delete(record, "time")
			expected := map[string]string{
				"level":  "WARN",
				"msg":    "Request denied by authorization policy",
				"method": http.MethodPost,
				"path":   "/spectre.v1.SpectreService/ClearDivergences",
			}
			maps.Copy(expected, test.expected)
			assert.Equal(t, expected, record)
		})
	}
}

func TestWithoutPolicyAllowsEverything(t *testing.T) {
	handler := newHandler(t, authz.NewConfig())
	assert.Equal(t, http.StatusNoContent, serve(handler, http.MethodPost, "/spectre.v1.SpectreService/ClearDivergences", http.Header{}))
}

func TestInvalidPolicyFailsToLoad(t *testing.T) {
	for _, test := range []struct {
		name   string
		file   string
		source string
		// missing names a policy file that does not exist.
		missing bool
		err     string
	}{
		{name: "Missing", file: "policy.ts", missing: true, err: "read authorization policy"},
		{name: "NotTypeScript", file: "policy.rego", source: "package spectre.authz", err: "is not a .ts TypeScript module"},
		{name: "SyntaxError", file: "policy.ts", source: "export default function (", err: "check authorization policy"},
		{name: "WrongSignature", file: "policy.ts", source: `export default (): string => "yes";`, err: "check authorization policy"},
		{name: "ReturnsPlainObject", file: "policy.ts", source: `export default () => ({ reason: "no" });`, err: "check authorization policy"},
		{
			name:   "ImportsOtherModule",
			file:   "policy.ts",
			source: "import { helper } from \"./helper\";\nexport default (): boolean => helper();",
			err:    "check authorization policy",
		},
		{name: "NoDefaultExport", file: "policy.ts", source: `export function authorize(): boolean { return true; }`, err: "has no default export"},
		{
			name:   "ThrowsWhenLoaded",
			file:   "policy.ts",
			source: "throw new Error(\"broken\");\nexport default (): boolean => true;",
			err:    "evaluate authorization policy",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			config := authz.NewConfig()
			config.Policy = filepath.Join(t.TempDir(), test.file)
			if !test.missing {
				config.Policy = writePolicy(t, test.file, test.source)
			}
			_, err := authz.New(t.Context(), config, http.NotFoundHandler())
			assert.Error(t, err)
			assert.Contains(t, err.Error(), test.err)
		})
	}
}
