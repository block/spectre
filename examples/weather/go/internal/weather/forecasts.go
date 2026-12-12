package weather

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/alecthomas/errors"
)

// maxForecastBytes bounds a provider response, which is small in practice.
const maxForecastBytes = 1 << 20

// Forecasts serves forecasts read from the forecast provider.
type Forecasts struct {
	baseURL *url.URL
	client  *http.Client
}

// NewForecasts reads forecasts from the provider at baseURL through transport.
func NewForecasts(baseURL *url.URL, transport http.RoundTripper) *Forecasts {
	return &Forecasts{baseURL: baseURL, client: &http.Client{Transport: transport}}
}

type providerResponse struct {
	Forecast providerForecast `json:"forecast"`
}

type providerForecast struct {
	Location string        `json:"location"`
	Days     []providerDay `json:"days"`
}

type providerDay struct {
	Date                 string              `json:"date"`
	High                 providerTemperature `json:"high"`
	Low                  providerTemperature `json:"low"`
	PrecipitationPercent float64             `json:"precipitation_percent"`
}

type providerTemperature struct {
	Degrees float64 `json:"degrees"`
}

type forecastResponse struct {
	Location string        `json:"location"`
	Days     []forecastDay `json:"days"`
}

type forecastDay struct {
	Date        string  `json:"date"`
	HighC       float64 `json:"high_c"`
	LowC        float64 `json:"low_c"`
	RainPercent float64 `json:"rain_percent"`
}

// GetForecast serves GET /v1/forecast.
func (f *Forecasts) GetForecast(writer http.ResponseWriter, request *http.Request) {
	location := request.URL.Query().Get("location")
	if location == "" {
		writeError(writer, http.StatusBadRequest, "location is required")
		return
	}
	provided, status, err := f.fetch(request, location)
	if err != nil {
		slog.ErrorContext(request.Context(), "Forecast provider request failed", "location", location, "error", err)
		writeError(writer, http.StatusBadGateway, "forecast provider unavailable")
		return
	}
	if status == http.StatusNotFound {
		writeError(writer, http.StatusNotFound, "unknown location")
		return
	}
	days := make([]forecastDay, 0, len(provided.Days))
	for _, day := range provided.Days {
		days = append(days, forecastDay{
			Date:        day.Date,
			HighC:       day.High.Degrees,
			LowC:        day.Low.Degrees,
			RainPercent: day.PrecipitationPercent,
		})
	}
	writeJSON(writer, http.StatusOK, forecastResponse{Location: provided.Location, Days: days})
}

// fetch reads the forecast for location, passing on the baggage of request.
func (f *Forecasts) fetch(request *http.Request, location string) (forecast providerForecast, status int, err error) {
	target := f.baseURL.JoinPath("v1", "forecasts", location)
	outgoing, err := http.NewRequestWithContext(request.Context(), http.MethodGet, target.String(), nil)
	if err != nil {
		return providerForecast{}, 0, errors.Wrap(err, "build forecast request")
	}
	for _, value := range request.Header.Values("Baggage") {
		outgoing.Header.Add("Baggage", value)
	}
	response, err := f.client.Do(outgoing)
	if err != nil {
		return providerForecast{}, 0, errors.Wrap(err, "send forecast request")
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return providerForecast{}, http.StatusNotFound, nil
	default:
		return providerForecast{}, 0, errors.Errorf("forecast provider returned %s", response.Status)
	}
	var decoded providerResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxForecastBytes)).Decode(&decoded); err != nil {
		return providerForecast{}, 0, errors.Wrap(err, "decode forecast response")
	}
	return decoded.Forecast, http.StatusOK, nil
}
