package logging_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/internal/httpservice/logging"
	"github.com/block/spectre/internal/logger"
)

func TestLogsRequests(t *testing.T) {
	for _, test := range []struct {
		name   string
		status int
	}{
		{name: "ImplicitOK", status: http.StatusOK},
		{name: "ExplicitStatus", status: http.StatusNoContent},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			ctx := logger.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
			handler := logging.New(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
				if test.status == http.StatusOK {
					_, err := writer.Write([]byte("ok"))
					assert.NoError(t, err)
					return
				}
				writer.WriteHeader(test.status)
			}), "received", logging.Path)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/users?id=1", nil))

			var record map[string]any
			assert.NoError(t, json.Unmarshal(output.Bytes(), &record))
			assert.Equal(t, "DEBUG", record["level"])
			assert.Equal(t, "HTTP request", record["msg"])
			assert.Equal(t, "received", record["event"])
			assert.Equal(t, http.MethodPost, record["method"])
			assert.Equal(t, "/users", record["pattern"])
			status, hasStatus := record["status"].(float64)
			assert.True(t, hasStatus)
			assert.Equal(t, float64(test.status), status)
			_, hasDuration := record["duration"].(float64)
			assert.True(t, hasDuration)
		})
	}
}

func TestPreservesFlushing(t *testing.T) {
	response := httptest.NewRecorder()
	handler := logging.New(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.(http.Flusher).Flush()
	}), "received", logging.Path)
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/stream", nil))
	assert.True(t, response.Flushed)
	assert.Equal(t, http.StatusOK, response.Code)
}

func TestLogsOnlyMatchedPattern(t *testing.T) {
	for _, test := range []struct {
		name     string
		pattern  string
		matched  bool
		expected any
	}{
		{name: "Matched", pattern: "GET /forecasts/{city}", matched: true, expected: "GET /forecasts/{city}"},
		{name: "Unmatched"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var output bytes.Buffer
			ctx := logger.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
			handler := logging.New(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}), "received",
				func(*http.Request) (string, bool) { return test.pattern, test.matched })
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/forecasts/LONDON", nil))

			assert.NotContains(t, output.String(), "LONDON")
			var record map[string]any
			assert.NoError(t, json.Unmarshal(output.Bytes(), &record))
			assert.Equal(t, test.expected, record["pattern"])
		})
	}
}
