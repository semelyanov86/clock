package freedom

import (
	"encoding/json"
	"math"
	"strconv"
	"testing"
	"time"
)

func TestParseAuth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		in      string
		wantSID string
		wantErr bool
	}{
		{"success", `{"success":true,"logged":true,"SID":"abc123"}`, "abc123", false},
		{"method error", `{"error":"User is not found","code":7}`, "", true},
		{"common error", `{"errMsg":"Bad json","code":2}`, "", true},
		{"no sid", `{"success":true,"logged":true}`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sid, err := parseAuth(json.RawMessage(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if sid != tt.wantSID {
				t.Errorf("sid = %q, want %q", sid, tt.wantSID)
			}
		})
	}
}

func TestParseUserPositions(t *testing.T) {
	t.Parallel()

	// Mirrors a live getUserPositions response: EUR and USD holdings, a free
	// bonus share (open_bal=0 → dropped), and EUR/USD cash. money_detailed carries
	// the account FX rates to RUB (EUR 85, USD 73); net_assets is the broker's own
	// total account equity in USD, which is what the app shows. profit_close is the
	// position's total P&L since purchase (the dynamics shown on the card).
	raw := `{
		"totals":{"currency":"USD","total_trade_positions":8000},
		"net_assets":{"currency":"USD","net_assets":8000},
		"money_detailed":{"EUR":{"currency":"EUR","rate":85},"USD":{"currency":"USD","rate":73}},
		"pos":[
			{"i":"XEON.EU","name2":"Xtrackers","q":39,"market_value":5823.09,"mkt_price":149.28,"close_price":149.28,"open_bal":5812.88,"profit_close":10.21,"curr":"EUR","base_currency":"EUR","currval":85},
			{"i":"VUAA.EU","name2":"Vanguard","q":9,"market_value":1303.2,"mkt_price":144.8,"close_price":137.62,"open_bal":1249.62,"profit_close":53.58,"curr":"USD","base_currency":"USD","currval":73},
			{"i":"BB.US","name2":"BlackBerry","q":1,"market_value":9.1,"mkt_price":9.14,"close_price":9.41,"open_bal":0,"profit_close":5,"curr":"USD","currval":73}
		],
		"acc":[
			{"curr":"EUR","s":1.18,"currval":85},
			{"curr":"USD","s":89.63,"currval":73}
		]
	}`

	p, err := parseUserPositions(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parseUserPositions: %v", err)
	}
	if p.TotalCurrency != "€" {
		t.Errorf("currency = %q, want €", p.TotalCurrency)
	}
	// Bonus share dropped → 2 positions, sorted by EUR value (XEON first).
	if len(p.Positions) != 2 {
		t.Fatalf("positions = %d, want 2 (bonus share must be dropped)", len(p.Positions))
	}
	xeon := p.Positions[0]
	if xeon.Symbol != "XEON.EU" {
		t.Errorf("first symbol = %q, want XEON.EU", xeon.Symbol)
	}
	// XEON has no daily move (mkt_price==close_price) but a real P&L: the dynamics
	// must reflect profit_close/open_bal, not the (zero) day change.
	if wantPct := 10.21 / 5812.88 * 100; math.Abs(xeon.Delta.Pct-wantPct) > 0.001 {
		t.Errorf("XEON delta pct = %v, want %v (total P&L, not day change)", xeon.Delta.Pct, wantPct)
	}
	if math.Abs(xeon.Delta.Abs-10.21) > 0.001 {
		t.Errorf("XEON delta abs = %v, want profit_close 10.21", xeon.Delta.Abs)
	}
	// VUAA shown in its own currency ($) with a positive P&L.
	vuaa := p.Positions[1]
	if vuaa.Currency != "$" {
		t.Errorf("VUAA currency = %q, want $", vuaa.Currency)
	}
	if vuaa.Delta.Direction() != 1 {
		t.Errorf("VUAA should be up (profit_close 53.58 > 0)")
	}
	// Total comes from net_assets (8000 USD), converted to EUR — independent of
	// the per-position sum.
	if wantTotal := 8000.0 * 73.0 / 85.0; math.Abs(p.TotalValue-wantTotal) > 0.01 {
		t.Errorf("total = %v, want net_assets in EUR ~%v", p.TotalValue, wantTotal)
	}
	// Total dynamics = aggregate P&L in EUR (XEON 10.21 + VUAA 53.58*73/85).
	if wantPnL := 10.21 + 53.58*73.0/85.0; math.Abs(p.TotalDelta.Abs-wantPnL) > 0.01 {
		t.Errorf("total delta = %v, want aggregate P&L ~%v", p.TotalDelta.Abs, wantPnL)
	}
	// Weights are fractions of the invested positions and the largest leads.
	if xeon.Weight <= vuaa.Weight {
		t.Errorf("XEON weight should exceed VUAA: %v vs %v", xeon.Weight, vuaa.Weight)
	}
	if w := xeon.Weight; w <= 0 || w > 1 {
		t.Errorf("weight out of range: %v", w)
	}
}

// TestParseUserPositionsTotalFallback verifies the total falls back to a
// hand-sum of positions + cash when the broker omits net_assets/totals.
func TestParseUserPositionsTotalFallback(t *testing.T) {
	t.Parallel()

	raw := `{
		"money_detailed":{"EUR":{"currency":"EUR","rate":85},"USD":{"currency":"USD","rate":73}},
		"pos":[
			{"i":"XEON.EU","q":39,"market_value":5823.09,"open_bal":5812.88,"profit_close":10.21,"curr":"EUR"},
			{"i":"VUAA.EU","q":9,"market_value":1303.2,"open_bal":1249.62,"profit_close":53.58,"curr":"USD"}
		],
		"acc":[{"curr":"EUR","s":1.18},{"curr":"USD","s":89.63}]
	}`

	p, err := parseUserPositions(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parseUserPositions: %v", err)
	}
	wantTotal := 5823.09 + 1303.2*73.0/85.0 + 1.18 + 89.63*73.0/85.0
	if math.Abs(p.TotalValue-wantTotal) > 0.01 {
		t.Errorf("fallback total = %v, want hand-sum ~%v", p.TotalValue, wantTotal)
	}
}

func TestParseUserPositionsError(t *testing.T) {
	t.Parallel()

	if _, err := parseUserPositions(json.RawMessage(`{"error":"User is not found","code":7}`)); err == nil {
		t.Error("expected error for an error envelope")
	}
}

func TestExtractNews(t *testing.T) {
	t.Parallel()

	raw := `{"reviews":[{"title":"Hello","date":1700000000},{"header":"World"},{"foo":"bar"}]}`
	news, err := extractNews(json.RawMessage(raw), 9)
	if err != nil {
		t.Fatalf("extractNews: %v", err)
	}
	if len(news) != 2 {
		t.Fatalf("news = %d, want 2", len(news))
	}
	if news[0].Title != "Hello" || news[1].Title != "World" {
		t.Errorf("titles = %q, %q", news[0].Title, news[1].Title)
	}
	if news[0].Date.IsZero() {
		t.Error("first news date should be parsed from unix seconds")
	}
}

func TestParseQuote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		symbol   string
		raw      string
		wantOK   bool
		wantLast float64
		wantCurr string
		wantName string
		wantAbs  float64
		wantPct  float64
	}{
		{
			// Legacy shape: no ClosePrice, falls back to the API chg/pcp fields.
			name: "legacy chg/pcp fallback", symbol: "XEON.EU",
			raw:      `{"c":"XEON.EU","short_name":"Xtrackers","ltp":160.58,"chg":0.06,"pcp":0.04,"x_curr":"EUR"}`,
			wantOK:   true,
			wantLast: 160.58, wantCurr: "€", wantName: "Xtrackers", wantAbs: 0.06, wantPct: 0.04,
		},
		{
			// Real getSecurityInfo shape: last in ltp, prev close in ClosePrice,
			// currency in base_currency, and no pcp — the delta is computed.
			name: "ltp vs ClosePrice", symbol: "VUAA.EU",
			raw:      `{"c":"VUAA.EU","name":"Vanguard S&P 500","ltp":144.6,"ClosePrice":137.62,"chg":6.98,"base_currency":"USD"}`,
			wantOK:   true,
			wantLast: 144.6, wantCurr: "$", wantName: "Vanguard S&P 500", wantAbs: 6.98, wantPct: 5.0719,
		},
		{
			// FX pair, live shape on 2026-08-16: ClosePrice is a 2023 leftover
			// (80.1 against a live 97.70) and chg is derived from it, so both are
			// ignored in favour of the feed's own pcp.
			name: "fx pair ignores stale ClosePrice", symbol: "EUR/RUR",
			raw: `{"c":"EUR/RUR","name":"Euro - Russian ruble","ltp":97.697425,"ClosePrice":80.1,` +
				`"chg":17.597425,"pcp":0.59,"base_currency":"EUR","x_curr":"RUR"}`,
			wantOK:   true,
			wantLast: 97.697425, wantCurr: "₽", wantName: "Euro - Russian ruble",
			wantAbs: 0.5729, wantPct: 0.59,
		},
		{
			// Session closed: the feed rolls ClosePrice to the last trade, which
			// would flatten a real −1.13% day to 0.00%. pcp still carries the move,
			// and chg agrees with it, so the reported absolute is kept.
			name: "closed session keeps the day move", symbol: "BRNT.EU",
			raw: `{"c":"BRNT.EU","name":"Brent","ltp":69.465,"ClosePrice":69.465,` +
				`"chg":-0.8,"pcp":-1.13,"base_currency":"EUR","x_curr":"EUR"}`,
			wantOK:   true,
			wantLast: 69.465, wantCurr: "€", wantName: "Brent",
			wantAbs: -0.8, wantPct: -1.13,
		},
		{
			name: "no price is not ok", symbol: "EMPTY",
			raw: `{"c":"EMPTY"}`, wantOK: false,
		},
		{
			// A reported 0 % is a real flat day: the stale ClosePrice must not
			// replace it (EUR/RUR would otherwise show a fake +22 %).
			name: "reported zero pcp is kept", symbol: "EUR/RUR",
			raw:    `{"c":"EUR/RUR","ltp":97.7,"ClosePrice":80.1,"chg":17.6,"pcp":0,"x_curr":"RUR"}`,
			wantOK: true, wantLast: 97.7, wantCurr: "₽", wantName: "EUR/RUR", wantAbs: 0, wantPct: 0,
		},
		{
			name: "pcp as string zero is kept", symbol: "XEON.EU",
			raw:    `{"ltp":"149.9","ClosePrice":"140","pcp":"0","x_curr":"EUR"}`,
			wantOK: true, wantLast: 149.9, wantCurr: "€", wantName: "XEON.EU", wantAbs: 0, wantPct: 0,
		},
		{
			// A cosmetic field of the wrong type must not zero the price decoded
			// alongside it (json.Unmarshal used to stop on the type error).
			name: "wrong-typed name keeps the price", symbol: "XEON.EU",
			raw:    `{"name":{"ru":"x"},"short_name":12,"ltp":149.92,"pcp":0.05,"x_curr":"EUR"}`,
			wantOK: true, wantLast: 149.92, wantCurr: "€", wantName: "XEON.EU", wantAbs: 0.0749, wantPct: 0.05,
		},
		{
			name: "wrapped in result", symbol: "IBCI.EU",
			raw:    `{"result":{"ltp":12.5,"pcp":-1,"base_currency":"EUR"}}`,
			wantOK: true, wantLast: 12.5, wantCurr: "€", wantName: "IBCI.EU", wantAbs: -0.1263, wantPct: -1,
		},
		{
			name: "NaN price string rejected", symbol: "BAD",
			raw: `{"ltp":"NaN"}`, wantOK: false,
		},
		{
			name: "negative price rejected", symbol: "BAD",
			raw: `{"ltp":-5}`, wantOK: false,
		},
		{
			name: "out of range number rejected", symbol: "BAD",
			raw: `{"ltp":1e999}`, wantOK: false,
		},
		{
			name: "api error envelope", symbol: "BAD",
			raw: `{"error":"Unknown ticker","code":12}`, wantOK: false,
		},
		{
			name: "not json", symbol: "BAD",
			raw: `<html>`, wantOK: false,
		},
		{
			name: "infinite pcp ignored, close used", symbol: "X",
			raw:    `{"ltp":110,"pcp":"Infinity","ClosePrice":100}`,
			wantOK: true, wantLast: 110, wantName: "X", wantAbs: 10, wantPct: 10,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inst, err := parseQuote(tt.symbol, json.RawMessage(tt.raw))
			if ok := err == nil; ok != tt.wantOK {
				t.Fatalf("err = %v, want ok %v", err, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if inst.Last != tt.wantLast || inst.Currency != tt.wantCurr || inst.Name != tt.wantName {
				t.Errorf("inst = %+v", inst)
			}
			if math.Abs(inst.Delta.Abs-tt.wantAbs) > 0.001 {
				t.Errorf("delta abs = %v, want %v", inst.Delta.Abs, tt.wantAbs)
			}
			if math.Abs(inst.Delta.Pct-tt.wantPct) > 0.001 {
				t.Errorf("delta pct = %v, want %v", inst.Delta.Pct, tt.wantPct)
			}
		})
	}
}

func TestFlexFloat(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in       string
		want     float64
		set, bad bool
	}{
		{in: `12.5`, want: 12.5, set: true},
		{in: `"12.5"`, want: 12.5, set: true},
		{in: `" 7 "`, want: 7, set: true},
		{in: `0`, want: 0, set: true},
		{in: `"0"`, want: 0, set: true},
		{in: `null`},
		{in: `""`},
		{in: `"  "`},
		{in: `"abc"`, set: true, bad: true},
		{in: `"NaN"`, set: true, bad: true},
		{in: `"-Inf"`, set: true, bad: true},
		{in: `1e999`, set: true, bad: true},
		{in: `{}`, set: true, bad: true},
		{in: `[1]`, set: true, bad: true},
		{in: `true`, set: true, bad: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			var v struct {
				F flexFloat `json:"f"`
			}
			if err := json.Unmarshal([]byte(`{"f":`+tt.in+`}`), &v); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			if v.F.Set != tt.set || v.F.Bad != tt.bad || (tt.set && !tt.bad && v.F.V != tt.want) {
				t.Errorf("flexFloat(%s) = %+v, want V=%v Set=%v Bad=%v", tt.in, v.F, tt.want, tt.set, tt.bad)
			}
		})
	}
	var missing struct {
		F flexFloat `json:"f"`
	}
	if err := json.Unmarshal([]byte(`{}`), &missing); err != nil || missing.F.Set {
		t.Errorf("missing field = %+v, %v; want unset", missing.F, err)
	}
}

// TestParseUserPositionsCurrencyHonesty pins D10: a total is labelled with the
// currency it is actually in, and the P&L is reported unknown rather than mixed.
func TestParseUserPositionsCurrencyHonesty(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		raw           string
		wantCurrency  string
		wantTotal     float64
		wantDeltaOK   bool
		wantWeightsOK bool
	}{
		{
			name: "no EUR rate keeps USD",
			raw: `{"net_assets":{"currency":"USD","net_assets":8000},
				"money_detailed":{"USD":{"rate":73}},
				"pos":[{"i":"VUAA.EU","q":9,"market_value":1303.2,"open_bal":1249.62,"profit_close":53.58,"curr":"USD"}]}`,
			wantCurrency: "$", wantTotal: 8000, wantDeltaOK: true, wantWeightsOK: true,
		},
		{
			name: "EUR position without rate: total in USD, delta unknown",
			raw: `{"net_assets":{"currency":"USD","net_assets":8000},
				"money_detailed":{"USD":{"rate":73}},
				"pos":[{"i":"VUAA.EU","q":9,"market_value":1303.2,"open_bal":1249.62,"profit_close":53.58,"curr":"USD"},
				       {"i":"XEON.EU","q":3,"market_value":450,"open_bal":440,"profit_close":10,"curr":"EUR"}]}`,
			wantCurrency: "$", wantTotal: 8000, wantDeltaOK: false, wantWeightsOK: false,
		},
		{
			name: "RUR account converts through RUB",
			raw: `{"net_assets":{"currency":"RUR","net_assets":97000},
				"money_detailed":{"EUR":{"rate":97}},
				"pos":[{"i":"SBER","q":10,"market_value":3000,"open_bal":2500,"profit_close":500,"curr":"RUR"}]}`,
			wantCurrency: "€", wantTotal: 1000, wantDeltaOK: true, wantWeightsOK: true,
		},
		{
			name: "zero and negative rates are ignored",
			raw: `{"net_assets":{"currency":"USD","net_assets":100},
				"money_detailed":{"USD":{"rate":0},"EUR":{"rate":-85}},
				"pos":[]}`,
			wantCurrency: "$", wantTotal: 100, wantDeltaOK: true, wantWeightsOK: true,
		},
		{
			name: "explicit zero net assets is a real zero",
			raw: `{"net_assets":{"currency":"EUR","net_assets":0},"totals":{"currency":"EUR","total_trade_positions":500},
				"money_detailed":{"EUR":{"rate":90}},"pos":[]}`,
			wantCurrency: "€", wantTotal: 0, wantDeltaOK: true, wantWeightsOK: true,
		},
		{
			name:         "totals used when net_assets block is absent",
			raw:          `{"totals":{"currency":"EUR","total_trade_positions":500},"money_detailed":{"EUR":{"rate":90}},"pos":[]}`,
			wantCurrency: "€", wantTotal: 500, wantDeltaOK: true, wantWeightsOK: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := parseUserPositions(json.RawMessage(tt.raw))
			if err != nil {
				t.Fatalf("parseUserPositions: %v", err)
			}
			if p.TotalCurrency != tt.wantCurrency || math.Abs(p.TotalValue-tt.wantTotal) > 0.01 {
				t.Errorf("total = %v %q, want %v %q", p.TotalValue, p.TotalCurrency, tt.wantTotal, tt.wantCurrency)
			}
			if p.TotalDeltaKnown != tt.wantDeltaOK {
				t.Errorf("TotalDeltaKnown = %v, want %v", p.TotalDeltaKnown, tt.wantDeltaOK)
			}
			for _, pos := range p.Positions {
				if (pos.Weight > 0) != tt.wantWeightsOK {
					t.Errorf("%s weight = %v, wantWeightsOK %v", pos.Symbol, pos.Weight, tt.wantWeightsOK)
				}
			}
		})
	}
}

// TestParseUserPositionsRejectsMissingData pins D11: a missing or malformed
// figure is an error, never a zero balance.
func TestParseUserPositionsRejectsMissingData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, raw string
	}{
		{"empty object", `{}`},
		{"empty arrays only", `{"pos":[],"acc":[]}`},
		{"not json", `<html>`},
		{"malformed net assets", `{"net_assets":{"currency":"USD","net_assets":"n/a"},"pos":[]}`},
		{"net assets without currency", `{"net_assets":{"net_assets":10},"pos":[]}`},
		{"position without profit", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"i":"A","q":1,"market_value":5,"open_bal":4,"curr":"EUR"}]}`},
		{"position without cost basis", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"i":"A","q":1,"market_value":5,"profit_close":1,"curr":"EUR"}]}`},
		{"position without value", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"i":"A","q":1,"open_bal":4,"profit_close":1,"curr":"EUR"}]}`},
		{"position without currency", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"i":"A","q":1,"market_value":5,"open_bal":4,"profit_close":1}]}`},
		{"position without ticker", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"q":1,"market_value":5,"open_bal":4,"profit_close":1,"curr":"EUR"}]}`},
		{"NaN quantity", `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[{"i":"A","q":"NaN","market_value":5,"open_bal":4,"profit_close":1,"curr":"EUR"}]}`},
		{"hand-sum without rate", `{"pos":[{"i":"A","q":1,"market_value":5,"open_bal":4,"profit_close":1,"curr":"USD"}]}`},
		{"hand-sum with bad cash", `{"money_detailed":{"EUR":{"rate":90}},"acc":[{"curr":"EUR","s":"x"}]}`},
		{"error envelope", `{"errMsg":"Bad json","code":2}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if p, err := parseUserPositions(json.RawMessage(tt.raw)); err == nil {
				t.Fatalf("want an error, got %+v", p)
			}
		})
	}
}

func TestExtractNewsShapes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		raw     string
		want    int
		wantErr bool
	}{
		{name: "nested list", raw: `{"data":{"items":[{"title":"A"},{"title":"B"}]}}`, want: 2},
		{name: "empty list is valid", raw: `{"reviews":[]}`, want: 0},
		{name: "limit applied", raw: `{"list":[{"title":"1"},{"title":"2"},{"title":"3"}]}`, want: 2},
		{name: "unknown shape", raw: `{"something":{"else":1}}`, wantErr: true},
		{name: "items without titles", raw: `{"reviews":[{"foo":1},{"bar":2}]}`, wantErr: true},
		{name: "error envelope", raw: `{"error":"denied","code":5}`, wantErr: true},
		{name: "not json", raw: `oops`, wantErr: true},
		{name: "null list", raw: `{"reviews":null}`, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := extractNews(json.RawMessage(tt.raw), 2)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if !tt.wantErr && len(got) != tt.want {
				t.Errorf("got %d items, want %d", len(got), tt.want)
			}
		})
	}
}

func TestParseFlexibleTime(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		in   []json.RawMessage
		want time.Time
	}{
		{"unix number", []json.RawMessage{json.RawMessage(strconv.FormatInt(want.Unix(), 10))}, want},
		{"unix string", []json.RawMessage{json.RawMessage(`"` + strconv.FormatInt(want.Unix(), 10) + `"`)}, want},
		{"rfc3339", []json.RawMessage{json.RawMessage(`"2026-12-01T10:00:00Z"`)}, want},
		{"sql", []json.RawMessage{json.RawMessage(`"2026-12-01 10:00:00"`)}, want},
		{"fallback to second", []json.RawMessage{json.RawMessage(`null`), json.RawMessage(`"2026-12-01"`)}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{"garbage", []json.RawMessage{json.RawMessage(`"soon"`)}, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := parseFlexibleTime(tt.in...); !got.Equal(tt.want) {
				t.Errorf("parseFlexibleTime = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCurrencySymbol(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"EUR": "€", "usd": "$", "RUR": "₽", "RUB": "₽", "CNY": "¥", "GBP": "£", "": "", "CHF": "CHF"} {
		if got := currencySymbol(in); got != want {
			t.Errorf("currencySymbol(%q) = %q, want %q", in, got, want)
		}
	}
}
