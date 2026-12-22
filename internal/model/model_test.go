package model

import (
	"math"
	"testing"
	"time"
)

func TestDeltaDirection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		delta Delta
		want  Direction
	}{
		{"rise", Delta{Abs: 1.2, Pct: 0.8}, Up},
		{"fall", Delta{Abs: -1.2, Pct: -0.8}, Down},
		{"unchanged", Delta{}, Flat},
		{
			// XEON.EU on a closed session: ltp 149.918 against a close of 149.919.
			// It prints as −0.00%, so it must not be painted as a fall.
			name:  "a move that rounds to zero is flat",
			delta: Delta{Abs: -0.001, Pct: -0.00067},
			want:  Flat,
		},
		{"just past the rounding threshold", Delta{Pct: -0.006}, Down},
		{
			// Legacy quote shape: no percentage reported, only the absolute.
			name:  "absolute only",
			delta: Delta{Abs: 6.98},
			want:  Up,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.delta.Direction(); got != tt.want {
				t.Errorf("Direction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCurrencySymbol(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"EUR": "€", "eur": "€", " USD ": "$", "RUB": "₽", "RUR": "₽",
		"CNY": "¥", "CNH": "¥", "GBP": "£", "": "", "CHF": "CHF",
	}
	for in, want := range tests {
		if got := CurrencySymbol(in); got != want {
			t.Errorf("CurrencySymbol(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestDescribeWMO pins the codes Open-Meteo sends to a category and a label;
// code 0 is a real "clear" reading, which is why missing weather must never
// be stored as a zero code (see Freshness).
func TestDescribeWMO(t *testing.T) {
	t.Parallel()
	tests := []struct {
		code  int
		cat   WeatherCategory
		label string
	}{
		{0, WeatherClear, "Ясно"}, {1, WeatherPartly, "Малооблачно"}, {2, WeatherPartly, "Облачно"},
		{3, WeatherCloudy, "Пасмурно"}, {45, WeatherFog, "Туман"}, {53, WeatherRain, "Морось"},
		{57, WeatherRain, "Ледяная морось"}, {63, WeatherRain, "Дождь"}, {67, WeatherRain, "Ледяной дождь"},
		{73, WeatherSnow, "Снег"}, {77, WeatherSnow, "Снежные зёрна"}, {81, WeatherRain, "Ливень"},
		{86, WeatherSnow, "Снегопад"}, {95, WeatherThunder, "Гроза"}, {99, WeatherThunder, "Гроза с градом"},
		{-1, WeatherCloudy, "—"}, {42, WeatherCloudy, "—"},
	}
	for _, tt := range tests {
		cat, label := DescribeWMO(tt.code)
		if cat != tt.cat || label != tt.label {
			t.Errorf("DescribeWMO(%d) = %v %q, want %v %q", tt.code, cat, label, tt.cat, tt.label)
		}
	}
}

func TestAvailability(t *testing.T) {
	t.Parallel()
	if (Freshness{}).Available() || !(Freshness{Updated: time.Unix(1, 0)}).Available() {
		t.Error("Freshness.Available")
	}
	if (ProviderUsage{Stale: true}).Available() || !(ProviderUsage{Secondary: UsageWindow{Valid: true}}).Available() {
		t.Error("ProviderUsage.Available")
	}
}

// TestSampleSnapshotIsComplete keeps the fake preview representative: every
// block is fresh, weights add up, and the FX row is quoted in rubles.
func TestSampleSnapshotIsComplete(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	s := SampleSnapshot(now)
	if !s.Weather.Available() || !s.Portfolio.Available() || !s.Portfolio.TotalDeltaKnown || !s.Brent.Available() {
		t.Fatal("sample blocks must be fresh")
	}
	weights := 0.0
	for _, p := range s.Portfolio.Positions {
		weights += p.Weight
	}
	if weights < 0.99 || weights > 1.01 {
		t.Errorf("sample weights add up to %v", weights)
	}
	for _, inst := range append(append([]Instrument{}, s.ETFs...), s.FX...) {
		if !inst.Available() || inst.Stale {
			t.Errorf("sample instrument %s not fresh", inst.Symbol)
		}
	}
	for _, fx := range s.FX {
		if fx.Currency != "₽" {
			t.Errorf("sample FX %s quoted in %q", fx.Symbol, fx.Currency)
		}
	}
	if f := s.Finances; !f.Available() || len(f.Accounts) == 0 || math.Abs(f.Earned-f.Spent-f.Balance) > 0.005 ||
		math.Abs(f.Spent-f.PrevSpent-f.SpentDelta.Abs) > 0.005 {
		t.Errorf("sample finances are missing or do not add up: %+v", f)
	}
	if len(s.News) == 0 || len(s.Quotes) == 0 || !s.Claude.Available() {
		t.Error("sample lacks news, quotes or usage")
	}
}

// TestDeltaWithMissingParts pins the review's D16/D18 finding: a change the
// source did not report is neither up, down nor a confirmed flat day.
func TestDeltaWithMissingParts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		d         Delta
		wantKnown bool
		wantDir   Direction
	}{
		{"both reported, up", Delta{Abs: 1, Pct: 1}, true, Up},
		{"reported flat", Delta{}, true, Flat},
		{"only absolute, up", Delta{Abs: 0.4, PctMissing: true}, true, Up},
		{"only absolute, down", Delta{Abs: -0.4, PctMissing: true}, true, Down},
		{"only absolute, zero", Delta{PctMissing: true}, true, Flat},
		{"only percentage", Delta{Pct: -2, AbsMissing: true}, true, Down},
		{"nothing reported", Delta{Abs: 5, PctMissing: true, AbsMissing: true}, false, Flat},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.d.Known(); got != tt.wantKnown {
				t.Errorf("Known() = %v, want %v", got, tt.wantKnown)
			}
			if got := tt.d.Direction(); got != tt.wantDir {
				t.Errorf("Direction() = %v, want %v", got, tt.wantDir)
			}
		})
	}
}
