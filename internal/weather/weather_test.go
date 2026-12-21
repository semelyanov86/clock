package weather

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const sampleResponse = `{
  "current": {
    "time":"2026-06-07T13:00",
    "temperature_2m":18.1,
    "apparent_temperature":16.4,
    "relative_humidity_2m":64,
    "wind_speed_10m":13.9,
    "weather_code":80
  },
  "hourly": {
    "time":["2026-06-07T11:00","2026-06-07T12:00","2026-06-07T13:00","2026-06-07T14:00","2026-06-07T15:00","2026-06-07T16:00"],
    "temperature_2m":[11,12,13,14,15,16],
    "weather_code":[1,1,1,2,3,61]
  },
  "daily": {
    "time":["2026-06-07","2026-06-08","2026-06-09","2026-06-10"],
    "weather_code":[1,2,3,95],
    "temperature_2m_max":[20,21,22,23],
    "temperature_2m_min":[10,11,12,13]
  }
}`

func TestFetch(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(sampleResponse))
	}))
	defer srv.Close()

	c, err := New(53.55, 9.99, "Europe/Berlin", "Гамбург", 5*time.Second, WithBaseURL(srv.URL))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w, err := c.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}

	if w.City != "Гамбург" {
		t.Errorf("city = %q", w.City)
	}
	if w.Now.TempC != 18.1 || w.Now.Humidity != 64 || w.Now.Code != 80 {
		t.Errorf("now = %+v", w.Now)
	}
	if w.Now.WindKmh != 13.9 {
		t.Errorf("weather details = %+v", w.Now)
	}
	if len(w.Hours) != 3 {
		t.Fatalf("hours = %d, want 3", len(w.Hours))
	}
	if got := w.Hours[0].Time.Hour(); got != 14 {
		t.Errorf("first forecast hour = %d, want 14", got)
	}
	if w.Hours[2].TempC != 16 {
		t.Errorf("third hour temp = %v, want 16", w.Hours[2].TempC)
	}
	if len(w.Days) != 3 {
		t.Fatalf("days = %d, want 3 (today skipped)", len(w.Days))
	}
	if w.Days[0].Date.Day() != 8 {
		t.Errorf("first day = %d, want 8 (tomorrow)", w.Days[0].Date.Day())
	}
	if w.Days[0].MaxC != 21 || w.Days[0].MinC != 11 {
		t.Errorf("first day temps = %v/%v, want 21/11", w.Days[0].MaxC, w.Days[0].MinC)
	}
}

func serve(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := New(53.5511, 9.9937, "Europe/Berlin", "Гамбург", 5*time.Second, WithBaseURL(srv.URL))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// TestFetchRejectsIncompleteData pins D18: an empty or partial document is an
// error, never a 0 °C reading.
func TestFetchRejectsIncompleteData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"empty object", 200, `{}`},
		{"null temperature", 200, `{"current":{"time":"2026-06-07T13:00","temperature_2m":null,"apparent_temperature":1,"relative_humidity_2m":1,"wind_speed_10m":1,"weather_code":1}}`},
		{"missing code", 200, `{"current":{"time":"2026-06-07T13:00","temperature_2m":1,"apparent_temperature":1,"relative_humidity_2m":1,"wind_speed_10m":1}}`},
		{"bad time", 200, `{"current":{"time":"later","temperature_2m":1,"apparent_temperature":1,"relative_humidity_2m":1,"wind_speed_10m":1,"weather_code":1}}`},
		{"not json", 200, `<html>`},
		{"http 500", 500, sampleResponse},
		{"redirect not followed", 302, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if w, err := serve(t, tt.status, tt.body).Fetch(t.Context()); err == nil {
				t.Fatalf("want an error, got %+v", w)
			}
		})
	}
}

func TestFetchKeepsRealZeroAndSkipsGaps(t *testing.T) {
	t.Parallel()
	body := `{
	  "current":{"time":"2026-01-07T13:00","temperature_2m":0,"apparent_temperature":-3.5,"relative_humidity_2m":0,"wind_speed_10m":0,"weather_code":0},
	  "hourly":{"time":["2026-01-07T14:00","2026-01-07T15:00","2026-01-07T16:00","2026-01-07T17:00"],
	            "temperature_2m":[1,null,3,4],"weather_code":[1,1,null,2]},
	  "daily":{"time":["2026-01-07","2026-01-08","2026-01-09"],"weather_code":[1,null,3],
	           "temperature_2m_max":[2,3,4],"temperature_2m_min":[0,1,2]}
	}`
	w, err := serve(t, 200, body).Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if w.Now.TempC != 0 || w.Now.FeelsC != -3.5 {
		t.Errorf("real zero lost: %+v", w.Now)
	}
	if len(w.Hours) != 2 || w.Hours[0].Time.Hour() != 14 || w.Hours[1].Time.Hour() != 17 {
		t.Errorf("hours = %+v, want 14:00 and 17:00 (gaps skipped)", w.Hours)
	}
	if len(w.Days) != 1 || w.Days[0].Date.Day() != 9 {
		t.Errorf("days = %+v, want only the 9th", w.Days)
	}
}

func TestFetchErrorOmitsCoordinates(t *testing.T) {
	t.Parallel()
	c, err := New(53.5511, 9.9937, "Europe/Berlin", "x", time.Second, WithBaseURL("http://127.0.0.1:1/forecast"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Fetch(t.Context())
	if err == nil {
		t.Skip("port 1 unexpectedly answered")
	}
	if strings.Contains(err.Error(), "53.5511") || strings.Contains(err.Error(), "latitude") {
		t.Errorf("error leaks coordinates: %v", err)
	}
}

func TestNewRejectsBadTimezone(t *testing.T) {
	t.Parallel()
	if _, err := New(0, 0, "Mars/Phobos", "x", time.Second); err == nil {
		t.Error("want an error for an unknown timezone")
	}
}
