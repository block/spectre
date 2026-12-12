package weather_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/block/spectre/examples/weather/go/internal/weather"
)

func TestGetForecast(t *testing.T) {
	provider := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/v1/forecasts/london":
			assert.Equal(t, []string{"spectre_request_id=srid_01abc"}, request.Header.Values("Baggage"))
			_, _ = writer.Write([]byte(`{"forecast": {"location": "london", "days": [
				{"date": "2026-10-01", "high": {"degrees": 17.5, "unit": "C"}, "low": {"degrees": 9, "unit": "C"}, "precipitation_percent": 80},
				{"date": "2026-10-02", "high": {"degrees": 15, "unit": "C"}, "low": {"degrees": 8.5, "unit": "C"}}
			]}}`))
		case "/v1/forecasts/broken":
			writer.WriteHeader(http.StatusInternalServerError)
		default:
			writer.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(provider.Close)
	baseURL, err := url.Parse(provider.URL)
	assert.NoError(t, err)
	forecasts := weather.NewForecasts(baseURL, http.DefaultTransport)
	tests := []struct {
		name     string
		query    string
		status   int
		expected string
	}{
		{name: "Known", query: "?location=london", status: http.StatusOK, expected: `{"location": "london", "days": [
			{"date": "2026-10-01", "high_c": 17.5, "low_c": 9, "rain_percent": 80},
			{"date": "2026-10-02", "high_c": 15, "low_c": 8.5, "rain_percent": 0}
		]}`},
		{name: "Unknown", query: "?location=atlantis", status: http.StatusNotFound, expected: `{"error": "unknown location"}`},
		{name: "Missing", status: http.StatusBadRequest, expected: `{"error": "location is required"}`},
		{name: "ProviderFails", query: "?location=broken", status: http.StatusBadGateway, expected: `{"error": "forecast provider unavailable"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/forecast"+test.query, nil)
			request.Header.Set("Baggage", "spectre_request_id=srid_01abc")
			recorder := httptest.NewRecorder()
			forecasts.GetForecast(recorder, request)
			assert.Equal(t, test.status, recorder.Code)
			assert.Equal(t, compact(t, test.expected), compact(t, recorder.Body.String()))
		})
	}
}

func compact(t *testing.T, body string) string {
	t.Helper()
	var compacted bytes.Buffer
	assert.NoError(t, json.Compact(&compacted, []byte(body)))
	return compacted.String()
}
