package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
)

func TestFrontBrent(t *testing.T) {
	t.Parallel()
	at := func(y int, m time.Month, d, h int) time.Time { return time.Date(y, m, d, h, 0, 0, 0, moscow) }
	tests := []struct {
		name string
		t    time.Time
		want string
	}{
		{"mid December trades January", at(2026, 12, 21, 12), "BRF7"},
		{"last day before the roll", at(2026, 12, 27, 23), "BRF7"},
		{"December roll to February", at(2026, 12, 28, 0), "BRG7"},
		{"new year keeps February", at(2027, 1, 2, 10), "BRG7"},
		{"short February rolls on the 25th", at(2027, 2, 25, 0), "BRJ7"},
		{"February before the roll", at(2027, 2, 24, 23), "BRH7"},
		{"30-day month rolls on the 27th", at(2027, 4, 27, 0), "BRM7"},
		{"November trades December", at(2027, 11, 10, 0), "BRZ7"},
		{"late November rolls over the year", at(2027, 11, 29, 0), "BRF8"},
		{"decade wraps", at(2029, 12, 30, 0), "BRG0"},
		{"roll follows Moscow time, not UTC", time.Date(2026, 12, 27, 21, 30, 0, 0, time.UTC), "BRG7"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := frontBrent(tt.t); got != tt.want {
				t.Errorf("frontBrent(%v) = %q, want %q", tt.t, got, tt.want)
			}
		})
	}
}

func TestBrentTickerAndFutureDetection(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, moscow)
	for in, want := range map[string]string{"BR": "BRF7", " br ": "BRF7", "BRNT.EU": "BRNT.EU", "BRG7": "BRG7", "": ""} {
		if got := brentTicker(in, now); got != want {
			t.Errorf("brentTicker(%q) = %q, want %q", in, got, want)
		}
	}
	for ticker, want := range map[string]bool{"BRF7": true, "brz6": true, "BR": false, "BRNT.EU": false, "BRA7": false, "BRFX": false, "BRF71": false} {
		if got := isBrentFuture(ticker); got != want {
			t.Errorf("isBrentFuture(%q) = %v, want %v", ticker, got, want)
		}
	}
}

func TestIndexLabel(t *testing.T) {
	t.Parallel()
	for ticker, want := range map[string][2]string{
		"SP500.IDX": {"S&P 500", "США"}, "dax.idx": {"DAX", "Германия"}, "NASDAQ.IDX": {"NASDAQ", "США"},
		"FTSE.IDX": {"FTSE 100", "Великобритания"}, "DJI30.IDX": {"DOW JONES", "США"}, "CAC.IDX": {"CAC", ""},
	} {
		if title, region := indexLabel(ticker); title != want[0] || region != want[1] {
			t.Errorf("indexLabel(%q) = %q, %q; want %q", ticker, title, region, want)
		}
	}
}

func TestChartSeries(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, moscow) } // Dec 18 = Friday
	bars := []model.PricePoint{
		{Time: day(17), Close: 10}, {Time: day(18), Close: 11},
		{Time: day(19), Close: 11}, {Time: day(20), Close: 11}, // weekend placeholders
		{Time: day(21), Close: 12},
	}
	monday := time.Date(2026, 12, 21, 20, 0, 0, 0, moscow)
	saturday := time.Date(2026, 12, 19, 12, 0, 0, 0, moscow)
	live := func(last float64) model.Instrument {
		return model.Instrument{Freshness: model.Freshness{Updated: monday}, Last: last}
	}
	tests := []struct {
		name string
		bars []model.PricePoint
		live model.Instrument
		now  time.Time
		want []float64
	}{
		{"weekend dropped, today's bar takes the live price", bars, live(12.5), monday, []float64{10, 11, 12.5}},
		{"live price follows yesterday's bar", bars[:2], live(11.4), day(22).Add(10 * time.Hour), []float64{10, 11, 11.4}},
		{"unmoved price before the open adds no point", bars[:2], live(11), day(22).Add(8 * time.Hour), []float64{10, 11}},
		{"weekend adds no point", bars[:2], live(11.4), saturday, []float64{10, 11}},
		{"stale quote is left out", bars, model.Instrument{Freshness: model.Freshness{Updated: monday, Stale: true}, Last: 99}, monday, []float64{10, 11, 12}},
		{"unavailable quote is left out", bars, model.Instrument{Last: 99}, monday, []float64{10, 11, 12}},
		{"one point is no chart", bars[:1], model.Instrument{}, monday, nil},
		{"one bar plus the live price is a chart", bars[:1], live(10.5), day(18).Add(12 * time.Hour), []float64{10, 10.5}},
		{"nothing", nil, model.Instrument{}, monday, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := chartSeries(tt.bars, tt.live, tt.now); !slices.Equal(got, tt.want) {
				t.Errorf("chartSeries = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestBarsSince(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 11, d, 0, 0, 0, 0, moscow) }
	bars := []model.PricePoint{{Time: day(20), Close: 1}, {Time: day(21), Close: 2}, {Time: day(23), Close: 3}}
	from := time.Date(2026, 11, 21, 18, 41, 0, 0, time.UTC) // 21:41 MSK on the 21st
	got := barsSince(bars, from)
	if len(got) != 2 || got[0].Close != 2 || got[1].Close != 3 {
		t.Errorf("barsSince = %+v, want the 21st onwards", got)
	}
	if got := barsSince(nil, from); len(got) != 0 {
		t.Errorf("barsSince(nil) = %+v", got)
	}
}

func TestDoMarketsIndicesAndBrentFuture(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 20, 0, 0, 0, moscow)
	cfg := config.Config{Freedom: config.Freedom{
		IndexSymbols: []string{"SP500.IDX", "DAX.IDX"},
		BrentSymbol:  "BR",
	}}
	src := &recordingQuotes{m: map[string]model.Instrument{
		"SP500.IDX": {Symbol: "SP500.IDX", Last: 7335.19, Currency: "$"},
		"DAX.IDX":   {Symbol: "DAX.IDX", Last: 25785.64, Currency: "€"},
		"BRF7":      {Symbol: "BRF7", Last: 90.53, Currency: "₽"},
	}}
	a := New(cfg, testLogger(), Deps{Quotes: src})
	a.now = func() time.Time { return now }
	a.doMarkets(t.Context())

	if got := src.symbols(); !slices.Equal(got, []string{"SP500.IDX", "DAX.IDX", "BRF7"}) {
		t.Errorf("requested %v", got)
	}
	snap := a.Snapshot(now)
	if len(snap.Indices) != 2 {
		t.Fatalf("indices = %+v", snap.Indices)
	}
	sp := snap.Indices[0]
	if sp.Symbol != "S&P 500" || sp.Name != "США" || sp.Ticker != "SP500.IDX" || sp.Currency != "" || sp.Last != 7335.19 {
		t.Errorf("S&P card = %+v", sp)
	}
	b := snap.Brent
	if b.Symbol != "BRENT" || b.Ticker != "BRF7" || b.Currency != "$" || b.Name != brentFutureName || b.Last != 90.53 {
		t.Errorf("Brent card = %+v", b)
	}
}

func TestDoHistoryFeedsTheCharts(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 20, 0, 0, 0, moscow) // Monday
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, moscow) }
	cfg := config.Config{
		Intervals: config.Intervals{Markets: time.Minute},
		Freedom:   config.Freedom{IndexSymbols: []string{"SP500.IDX", "DAX.IDX"}, BrentSymbol: "BR"},
	}
	hist := &fakeHistory{bars: map[string][]model.PricePoint{
		"SP500.IDX": {{Time: day(17), Close: 7000}, {Time: day(18), Close: 7300}, {Time: day(21), Close: 7310}},
		"BRF7":      {{Time: day(18), Close: 92}, {Time: day(21), Close: 91}},
	}, fail: map[string]bool{"DAX.IDX": true}}
	quotes := &recordingQuotes{m: map[string]model.Instrument{
		"SP500.IDX": {Last: 7335.19}, "DAX.IDX": {Last: 25785.64}, "BRF7": {Last: 90.53},
	}}
	a := New(cfg, testLogger(), Deps{Quotes: quotes, History: hist})
	a.now = func() time.Time { return now }
	a.doHistory(t.Context())
	a.doMarkets(t.Context())

	snap := a.Snapshot(now)
	if got := snap.Indices[0].History; !slices.Equal(got, []float64{7000, 7300, 7335.19}) {
		t.Errorf("S&P chart = %v, want the bars ending at the live price", got)
	}
	if got := snap.Indices[1].History; got != nil {
		t.Errorf("DAX chart = %v, want none after a failed fetch", got)
	}
	if got := snap.Brent.History; !slices.Equal(got, []float64{92, 90.53}) {
		t.Errorf("Brent chart = %v", got)
	}
	wantFrom := now.AddDate(0, -chartMonths, 0)
	for _, call := range hist.calls {
		if !call.from.Equal(wantFrom) || !call.to.Equal(now) {
			t.Errorf("%s range = %v..%v, want %v..%v", call.symbol, call.from, call.to, wantFrom, now)
		}
	}
	if got := hist.symbols(); !slices.Equal(got, []string{"SP500.IDX", "DAX.IDX", "BRF7"}) {
		t.Errorf("history requested for %v", got)
	}

	// A later failure keeps the last bars; a day later they are dropped.
	hist.fail = map[string]bool{"SP500.IDX": true}
	a.doHistory(t.Context())
	if snap := a.Snapshot(now.Add(time.Hour)); len(snap.Indices[0].History) == 0 {
		t.Error("a failed refresh dropped the S&P chart")
	}
	if snap := a.Snapshot(now.Add(model.MaxDataAge + time.Minute)); snap.Indices[0].History != nil {
		t.Errorf("day-old bars still charted: %v", snap.Indices[0].History)
	}
}

func TestSetHistoryDropsExpiredTickers(t *testing.T) {
	t.Parallel()
	s := newStore(config.Intervals{})
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	bars := []model.PricePoint{{Time: t0, Close: 1}}
	s.setHistory("BRF7", bars, t0)
	s.setHistory("SP500.IDX", bars, t0.Add(model.MaxDataAge))
	s.setHistory("BRG7", bars, t0.Add(model.MaxDataAge+time.Minute))
	if _, ok := s.history["BRF7"]; ok {
		t.Error("a rolled-over ticker older than a day is still held")
	}
	if _, ok := s.history["SP500.IDX"]; !ok {
		t.Error("a ticker within a day was dropped")
	}
}

func TestDoHistoryWithoutSource(t *testing.T) {
	t.Parallel()
	a := New(config.Config{Freedom: config.Freedom{IndexSymbols: []string{"SP500.IDX"}}}, testLogger(), Deps{})
	a.doHistory(t.Context()) // must not panic
	if snap := a.Snapshot(time.Now()); len(snap.Indices) != 0 {
		t.Errorf("indices without any source = %+v", snap.Indices)
	}
}

// recordingQuotes answers from a fixed map and records the requested symbols.
type recordingQuotes struct {
	mu  sync.Mutex
	m   map[string]model.Instrument
	got []string
}

func (f *recordingQuotes) Quotes(_ context.Context, symbols []string) (map[string]model.Instrument, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = slices.Clone(symbols)
	out := make(map[string]model.Instrument, len(f.m))
	for k, v := range f.m {
		out[k] = v
	}
	return out, nil
}

func (f *recordingQuotes) symbols() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got)
}

type historyCall struct {
	symbol   string
	from, to time.Time
}

// fakeHistory answers getHloc-style requests from a map, failing the symbols
// listed in fail.
type fakeHistory struct {
	mu    sync.Mutex
	bars  map[string][]model.PricePoint
	fail  map[string]bool
	calls []historyCall
}

func (f *fakeHistory) History(_ context.Context, symbol string, from, to time.Time) ([]model.PricePoint, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, historyCall{symbol: symbol, from: from, to: to})
	if f.fail[symbol] {
		return nil, errors.New("gateway down")
	}
	return slices.Clone(f.bars[symbol]), nil
}

func (f *fakeHistory) symbols() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.symbol)
	}
	return out
}
