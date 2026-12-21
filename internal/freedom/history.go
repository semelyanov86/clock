package freedom

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// cmdHistory reads price bars (docs: quotes-get-hloc). Verified live on
// 2026-12-21 for indices (SP500.IDX, DAX.IDX) and MOEX futures (BRF7).
const cmdHistory = "getHloc"

// moscow is the zone getHloc reads its date range in and stamps its daily bars
// at (midnight, UTC+3, no daylight saving).
var moscow = time.FixedZone("MSK", 3*60*60)

// hlocDateLayout is getHloc's date format ("21.12.2026 00:00").
const hlocDateLayout = "02.01.2006 15:04"

// historyParams are getHloc's parameters as the official SDK sends them:
// count -1 returns every bar of the range, timeframe is in minutes.
type historyParams struct {
	ID           string `json:"id"`
	Count        int    `json:"count"`
	Timeframe    int    `json:"timeframe"`
	DateFrom     string `json:"date_from"`
	DateTo       string `json:"date_to"`
	IntervalMode string `json:"intervalMode"`
}

// History reads the daily bars of symbol from from to to via getHloc, oldest
// first. While the market is open the last bar is today's, its close being the
// latest price.
func (c *Client) History(ctx context.Context, symbol string, from, to time.Time) ([]model.PricePoint, error) {
	symbol = strings.TrimSpace(symbol)
	if symbol == "" {
		return nil, errors.New("no history symbol")
	}
	if !from.Before(to) {
		return nil, errors.New("history range is empty")
	}
	raw, err := c.call(ctx, cmdHistory, historyParams{
		ID:           symbol,
		Count:        -1,
		Timeframe:    24 * 60,
		DateFrom:     from.In(moscow).Format(hlocDateLayout),
		DateTo:       to.In(moscow).Format(hlocDateLayout),
		IntervalMode: "OpenRay",
	})
	if err != nil {
		return nil, c.scrub(err)
	}
	points, err := parseHistory(raw, symbol)
	return points, c.scrub(err)
}

// hlocResponse is the part of a getHloc answer the chart needs: per symbol,
// the bars as [high, low, open, close] and their start times in Unix seconds.
type hlocResponse struct {
	Hloc    map[string][][]flexFloat `json:"hloc"`
	XSeries map[string][]flexFloat   `json:"xSeries"`
}

// parseHistory extracts the closes of symbol's bars. A bar without a positive
// close or time is skipped; bars and times that do not pair up are an error,
// because the chart would put prices on the wrong days.
func parseHistory(raw json.RawMessage, symbol string) ([]model.PricePoint, error) {
	var r hlocResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, fmt.Errorf("decode %s: %w", cmdHistory, err)
	}
	bars, times := lookupSymbol(r.Hloc, symbol), lookupSymbol(r.XSeries, symbol)
	if len(bars) == 0 {
		return nil, fmt.Errorf("%s: no bars for %s", cmdHistory, symbol)
	}
	if len(bars) != len(times) {
		return nil, fmt.Errorf("%s: %d bars but %d times for %s", cmdHistory, len(bars), len(times), symbol)
	}
	out := make([]model.PricePoint, 0, len(bars))
	for i, bar := range bars {
		const closeIdx = 3
		if len(bar) <= closeIdx || !bar[closeIdx].positive() || !times[i].positive() {
			continue
		}
		out = append(out, model.PricePoint{Time: time.Unix(int64(times[i].V), 0).UTC(), Close: bar[closeIdx].V})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no usable bars for %s", cmdHistory, symbol)
	}
	slices.SortStableFunc(out, func(a, b model.PricePoint) int { return a.Time.Compare(b.Time) })
	return slices.CompactFunc(out, func(a, b model.PricePoint) bool { return a.Time.Equal(b.Time) }), nil
}

// lookupSymbol returns m's entry for symbol, matching case-insensitively when
// the gateway spelled the key differently from the request.
func lookupSymbol[V any](m map[string]V, symbol string) V {
	if v, ok := m[symbol]; ok {
		return v
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, cmp.Compare) // deterministic when two keys differ only in case
	for _, k := range keys {
		if strings.EqualFold(k, symbol) {
			return m[k]
		}
	}
	var zero V
	return zero
}
