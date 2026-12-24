package freedom

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/semelyanov86/clock/internal/model"
)

// flexFloat decodes a JSON number that the API may return as a number or a
// numeric string (Tradernet mixes both encodings). It records whether a value
// was present at all and whether that value was usable, so a missing or
// malformed figure is never mistaken for a real zero: null and "" are "absent";
// a non-numeric string, NaN, ±Inf, an out-of-range number, an object, an array
// or a boolean are "bad". Decoding itself never fails, so one odd field does
// not abort the whole document — the caller decides which fields it requires.
type flexFloat struct {
	V   float64
	Set bool // a value was present (not missing, null or "")
	Bad bool // the present value is not a finite number
}

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	*f = flexFloat{}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" || string(b) == `""` {
		return nil
	}
	f.Set = true
	text := string(b)
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			// Recorded as Bad rather than returned: one malformed field must not
			// abort decoding of the rest of the document.
			f.Bad = true
			return nil
		}
		text = strings.TrimSpace(s)
		if text == "" {
			f.Set = false
			return nil
		}
	}
	v, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		f.Bad = true // see above: recorded, not returned
		return nil
	}
	f.V = v
	return nil
}

// ok reports whether a usable finite value was present.
func (f flexFloat) ok() bool { return f.Set && !f.Bad }

// positive reports whether a usable value greater than zero was present.
func (f flexFloat) positive() bool { return f.ok() && f.V > 0 }

// APIError is a failure the gateway reported in the response body. Message is
// the broker's text only when it is plain words (safeMessage); text that could
// carry a login, a session id or another identifier is withheld, because the
// error ends up in the journal.
type APIError struct {
	Code    int
	Message string
}

func (e *APIError) Error() string {
	switch {
	case e.Code != 0 && e.Message != "":
		return fmt.Sprintf("api error %d: %s", e.Code, e.Message)
	case e.Code != 0:
		return fmt.Sprintf("api error %d", e.Code)
	case e.Message != "":
		return "api error: " + e.Message
	default:
		return "api error"
	}
}

// apiError builds the error for a gateway-reported failure.
func apiError(msg string, code int) error {
	return &APIError{Code: code, Message: safeMessage(msg)}
}

// plainWords matches a message made of letters, spaces and light punctuation
// only: no digits, '=', '@', ':', '/' or '_', which identifiers, logins,
// session ids and URLs need.
var plainWords = regexp.MustCompile(`^[\p{L}\p{M}][\p{L}\p{M} ,.!?'’()«»"\-]*$`)

// maxMessageRunes bounds a broker message kept in an error.
const maxMessageRunes = 120

// safeMessage keeps a gateway message that is plain words and short, such as
// "Wrong login or password", and withholds anything else.
func safeMessage(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return ""
	}
	if utf8.RuneCountInString(msg) > maxMessageRunes || !plainWords.MatchString(msg) {
		return "[message withheld]"
	}
	return msg
}

// userPos is one holding from getUserPositions. Values are in the position's
// own currency (curr/base_currency). The per-row currval rate is deliberately
// not decoded: it is inconsistent across rows (see buildRates).
type userPos struct {
	Ticker      string    `json:"i"`
	Name        string    `json:"name"`
	Name2       string    `json:"name2"`
	Qty         flexFloat `json:"q"`
	MarketValue flexFloat `json:"market_value"` // value in the position currency
	MktPrice    flexFloat `json:"mkt_price"`    // current price
	ClosePrice  flexFloat `json:"close_price"`  // previous close
	OpenBal     flexFloat `json:"open_bal"`     // cost basis; 0 ⇒ free bonus share
	ProfitClose flexFloat `json:"profit_close"` // total P&L since purchase (own currency)
	Curr        string    `json:"curr"`
	BaseCurr    string    `json:"base_currency"`
}

// userAcc is one cash balance from getUserPositions.
type userAcc struct {
	Curr string    `json:"curr"`
	S    flexFloat `json:"s"` // cash amount in curr
}

// moneyDetail is one per-currency block from money_detailed; rate is that
// currency's canonical account exchange rate to RUB.
type moneyDetail struct {
	Currency string    `json:"currency"`
	Rate     flexFloat `json:"rate"` // currency → RUB
}

// netAssets is the broker's authoritative total account equity (the figure the
// Freedom24 app shows), denominated in the account's tariff currency.
type netAssets struct {
	Currency  string    `json:"currency"`
	NetAssets flexFloat `json:"net_assets"`
}

// totals mirrors net_assets: total_trade_positions equals net_assets and serves
// as a fallback when the net_assets block is absent.
type totals struct {
	Currency            string    `json:"currency"`
	TotalTradePositions flexFloat `json:"total_trade_positions"`
}

type userPositionsResponse struct {
	Pos           []userPos              `json:"pos"`
	Acc           []userAcc              `json:"acc"`
	Totals        *totals                `json:"totals"`
	NetAssets     *netAssets             `json:"net_assets"`
	MoneyDetailed map[string]moneyDetail `json:"money_detailed"`
	Error         string                 `json:"error"`
	ErrMsg        string                 `json:"errMsg"`
}

// displayCurrency is the currency the portfolio total is shown in when the
// account figures can be converted to it.
const displayCurrency = "EUR"

// normCurrency upper-cases a currency code and folds Tradernet's RUR into RUB.
func normCurrency(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "RUR" {
		return "RUB"
	}
	return code
}

// rubRates maps a normalised currency code to its rate in RUB. RUB itself is
// always 1; every other entry is a finite, positive account rate.
type rubRates map[string]float64

// convert moves amount from one currency to another through the RUB cross
// rate. It reports false when either currency has no usable rate, so callers
// never relabel an unconverted figure.
func (r rubRates) convert(amount float64, from, to string) (float64, bool) {
	from, to = normCurrency(from), normCurrency(to)
	if from == "" || to == "" {
		return 0, false
	}
	if from == to {
		return amount, true
	}
	rf, okF := r[from]
	rt, okT := r[to]
	if !okF || !okT {
		return 0, false
	}
	return amount * rf / rt, true
}

// buildRates collects the account's currency→RUB rates from money_detailed,
// the canonical table, plus RUB itself. The per-row currval values are not
// used: they disagree between rows of the same currency, so filling a gap from
// them would make the total depend on the order of the positions. A currency
// without a canonical rate stays unconvertible and is shown as such. Malformed,
// zero or negative rates are ignored rather than used.
func buildRates(r userPositionsResponse) rubRates {
	rates := rubRates{"RUB": 1}
	for cur, md := range r.MoneyDetailed {
		code := normCurrency(firstNonEmpty(cur, md.Currency))
		if code == "" || code == "RUB" || !md.Rate.positive() {
			continue
		}
		rates[code] = md.Rate.V
	}
	return rates
}

// holding is one validated, non-bonus position with its figures in its own
// currency.
type holding struct {
	pos  model.Position
	cur  string  // normalised currency code
	val  float64 // market value, own currency
	pnl  float64 // total P&L, own currency
	cost float64 // cost basis, own currency
}

// parseHolding validates one getUserPositions row. It returns ok=false for a
// free bonus share (open_bal = 0), which is hidden, and an error when a field
// the page depends on is missing or malformed — a zero must come from the
// broker, never from a decoding gap.
func parseHolding(p userPos) (holding, bool, error) {
	name := strings.TrimSpace(p.Ticker)
	if name == "" {
		return holding{}, false, errors.New("position without ticker (i)")
	}
	if !p.OpenBal.ok() {
		return holding{}, false, fmt.Errorf("position %s: missing or invalid open_bal", name)
	}
	if p.OpenBal.V == 0 {
		return holding{}, false, nil // free bonus share — no cost basis, hide it
	}
	if !p.Qty.ok() {
		return holding{}, false, fmt.Errorf("position %s: missing or invalid q", name)
	}
	if !p.ProfitClose.ok() {
		return holding{}, false, fmt.Errorf("position %s: missing or invalid profit_close", name)
	}
	cur := normCurrency(firstNonEmpty(p.Curr, p.BaseCurr))
	if cur == "" {
		return holding{}, false, fmt.Errorf("position %s: missing currency", name)
	}
	var val float64
	switch {
	case p.MarketValue.ok():
		val = p.MarketValue.V
	case p.MktPrice.ok():
		val = p.MktPrice.V * p.Qty.V
	default:
		return holding{}, false, fmt.Errorf("position %s: missing market_value and mkt_price", name)
	}
	pnl, cost := p.ProfitClose.V, p.OpenBal.V
	return holding{
		pos: model.Position{
			Symbol:   name,
			Name:     firstNonEmpty(p.Name2, p.Name, name),
			Qty:      p.Qty.V,
			Value:    val,
			Currency: currencySymbol(cur),
			Delta:    model.Delta{Abs: pnl, Pct: pnl / cost * 100},
		},
		cur: cur, val: val, pnl: pnl, cost: cost,
	}, true, nil
}

// accountTotal returns the broker's total and its currency as one pair from
// one block: net_assets when that block is complete, else
// totals.total_trade_positions. A figure is never paired with the currency of
// another block. found is false when neither block carries a figure; a block
// whose figure is malformed or whose currency is missing is skipped in favour
// of a complete one, and is an error when no complete block exists. A present
// zero is a real zero.
func accountTotal(r userPositionsResponse) (amount float64, cur string, found bool, err error) {
	type candidate struct {
		name string
		v    flexFloat
		cur  string
	}
	var cands []candidate
	if r.NetAssets != nil {
		cands = append(cands, candidate{"net_assets", r.NetAssets.NetAssets, r.NetAssets.Currency})
	}
	if r.Totals != nil {
		cands = append(cands, candidate{"totals.total_trade_positions", r.Totals.TotalTradePositions, r.Totals.Currency})
	}
	var problems []error
	for _, c := range cands {
		switch code := normCurrency(c.cur); {
		case !c.v.Set:
			continue
		case c.v.Bad:
			problems = append(problems, fmt.Errorf("invalid %s value", c.name))
		case code == "":
			problems = append(problems, fmt.Errorf("%s has no currency", c.name))
		default:
			return c.v.V, code, true, nil
		}
	}
	if len(problems) > 0 {
		return 0, "", false, errors.Join(problems...)
	}
	return 0, "", false, nil
}

// positionValue is a row's market value in its own currency, for the
// hand-summed total. Bonus shares count here even though their cards are
// hidden: they are part of what the account is worth.
func positionValue(p userPos) (float64, string, error) {
	name := strings.TrimSpace(p.Ticker)
	cur := normCurrency(firstNonEmpty(p.Curr, p.BaseCurr))
	if cur == "" {
		return 0, "", fmt.Errorf("position %s: missing currency", name)
	}
	switch {
	case p.MarketValue.ok():
		return p.MarketValue.V, cur, nil
	case p.MktPrice.ok() && p.Qty.ok():
		return p.MktPrice.V * p.Qty.V, cur, nil
	default:
		return 0, "", fmt.Errorf("position %s: missing market_value and mkt_price", name)
	}
}

// handSummedTotal adds every position (bonus shares included) and cash balance
// in the display currency, for a response without a broker total. It requires
// both the pos and acc blocks, so a response that lost one of them cannot pass
// as an account holding nothing, and every row must have a value and a rate.
func handSummedTotal(r userPositionsResponse, rates rubRates) (float64, error) {
	if r.Pos == nil || r.Acc == nil {
		return 0, errors.New("no net_assets/totals and the pos or acc block is missing; cannot tell an empty account from an incomplete answer")
	}
	var total float64
	for _, p := range r.Pos {
		val, cur, err := positionValue(p)
		if err != nil {
			return 0, err
		}
		v, ok := rates.convert(val, cur, displayCurrency)
		if !ok {
			return 0, fmt.Errorf("no %s rate to sum the total without net_assets", cur)
		}
		total += v
	}
	for _, a := range r.Acc {
		if !a.S.ok() {
			return 0, fmt.Errorf("invalid cash amount for %q", a.Curr)
		}
		v, ok := rates.convert(a.S.V, a.Curr, displayCurrency)
		if !ok {
			return 0, fmt.Errorf("no %s rate to sum the total without net_assets", normCurrency(a.Curr))
		}
		total += v
	}
	return total, nil
}

// parseUserPositions builds the portfolio from a getUserPositions response.
//
// Total value comes from the broker's own net_assets figure (the number the
// Freedom24 app shows) — hand-summing per-position values diverges from it
// because market_value and the per-row currval are inconsistent across
// holdings. It is shown in EUR when the account's rate table can convert it;
// otherwise it stays in the account's own currency with that currency's symbol
// (never relabelled as EUR). The per-position and total "dynamics" is the total
// P&L since purchase (profit_close vs open_bal cost basis), not the daily
// change: the low-liquidity ETFs held here are marked at the previous close, so
// mkt_price==close_price and any day change would be a spurious 0. Per-position
// cards keep the instrument's own currency; free bonus shares (open_bal=0) are
// hidden. Weights are each holding's share of the invested positions, compared
// in RUB through the same rate table.
//
// A response without any portfolio data, a malformed required field, or a total
// that cannot be computed is an error: the caller keeps the last good portfolio
// and marks it stale instead of showing a fabricated zero balance.
func parseUserPositions(raw json.RawMessage) (model.Portfolio, error) {
	var r userPositionsResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return model.Portfolio{}, fmt.Errorf("decode getUserPositions: %w", err)
	}
	if msg := firstNonEmpty(r.Error, r.ErrMsg); msg != "" {
		return model.Portfolio{}, fmt.Errorf("getUserPositions: %w", apiError(msg, 0))
	}

	rates := buildRates(r)
	holdings := make([]holding, 0, len(r.Pos))
	for _, p := range r.Pos {
		h, ok, err := parseHolding(p)
		if err != nil {
			return model.Portfolio{}, fmt.Errorf("getUserPositions: %w", err)
		}
		if ok {
			holdings = append(holdings, h)
		}
	}

	netAmount, netCur, found, err := accountTotal(r)
	if err != nil {
		return model.Portfolio{}, fmt.Errorf("getUserPositions: %w", err)
	}

	var total float64
	var target string
	switch {
	case found:
		target = netCur
		if v, ok := rates.convert(netAmount, netCur, displayCurrency); ok {
			total, target = v, displayCurrency
		} else {
			total = netAmount
		}
	case len(r.Pos) > 0 || len(r.Acc) > 0:
		// No broker total: hand-sum positions and cash in EUR, but only from a
		// complete answer in which every row converts.
		target = displayCurrency
		if total, err = handSummedTotal(r, rates); err != nil {
			return model.Portfolio{}, fmt.Errorf("getUserPositions: %w", err)
		}
	default:
		return model.Portfolio{}, errors.New("getUserPositions: response has no positions, cash or total")
	}

	positions, delta, deltaKnown := summarizeHoldings(holdings, rates, target)
	return model.Portfolio{
		TotalValue:      total,
		TotalCurrency:   currencySymbol(target),
		TotalDelta:      delta,
		TotalDeltaKnown: deltaKnown,
		Positions:       positions,
	}, nil
}

// summarizeHoldings orders the holdings by value, assigns their weights and sums
// the total P&L in the target currency. Weights are left at 0 (the allocation
// bar is then hidden) and the P&L is reported unknown when any holding lacks a
// rate, instead of mixing currencies.
func summarizeHoldings(holdings []holding, rates rubRates, target string) ([]model.Position, model.Delta, bool) {
	type ranked struct {
		h   holding
		rub float64
		ok  bool
	}
	rows := make([]ranked, len(holdings))
	var sumRUB float64
	weightsOK := true
	for i, h := range holdings {
		v, ok := rates.convert(h.val, h.cur, "RUB")
		rows[i] = ranked{h: h, rub: v, ok: ok}
		weightsOK = weightsOK && ok
		if ok {
			sumRUB += v
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].ok != rows[j].ok {
			return rows[i].ok
		}
		return rows[i].rub > rows[j].rub
	})

	positions := make([]model.Position, 0, len(rows))
	var pnl, cost float64
	deltaOK := true
	for _, rw := range rows {
		if weightsOK && sumRUB > 0 {
			rw.h.pos.Weight = rw.rub / sumRUB
		}
		positions = append(positions, rw.h.pos)
		p, okP := rates.convert(rw.h.pnl, rw.h.cur, target)
		c, okC := rates.convert(rw.h.cost, rw.h.cur, target)
		if !okP || !okC {
			deltaOK = false
			continue
		}
		pnl += p
		cost += c
	}
	if !deltaOK {
		return positions, model.Delta{}, false
	}
	d := model.Delta{Abs: pnl}
	if cost != 0 {
		d.Pct = pnl / cost * 100
	}
	return positions, d, true
}

type reviewItem struct {
	Title    string          `json:"title"`
	Name     string          `json:"name"`
	Header   string          `json:"header"`
	Descr    string          `json:"description"`
	Date     json.RawMessage `json:"date"`
	Datetime json.RawMessage `json:"datetime"`
	PubDate  json.RawMessage `json:"pub_date"`
	URL      string          `json:"url"`
}

// extractNews maps a getMarketReviews response to up to n headlines. A response
// whose shape is not recognised, or whose items carry no usable title, is an
// error so the caller keeps the previous headlines instead of blanking them; an
// empty list is a valid answer.
func extractNews(raw json.RawMessage, n int) ([]model.NewsItem, error) {
	var envelope struct {
		Error  string `json:"error"`
		ErrMsg string `json:"errMsg"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, fmt.Errorf("decode getMarketReviews: %w", err)
	}
	if msg := firstNonEmpty(envelope.Error, envelope.ErrMsg); msg != "" {
		return nil, fmt.Errorf("getMarketReviews: %w", apiError(msg, 0))
	}
	arr, found := findArray(raw)
	if !found {
		return nil, errors.New("getMarketReviews: unrecognised response shape (no review list)")
	}
	out := make([]model.NewsItem, 0, min(n, len(arr)))
	for _, el := range arr {
		var it reviewItem
		if err := json.Unmarshal(el, &it); err != nil {
			continue
		}
		title := strings.TrimSpace(firstNonEmpty(it.Title, it.Header, it.Name, it.Descr))
		if title == "" {
			continue
		}
		out = append(out, model.NewsItem{
			Title:  title,
			Date:   parseFlexibleTime(it.Date, it.Datetime, it.PubDate),
			Source: "Freedom24",
		})
		if len(out) == n {
			break
		}
	}
	if len(arr) > 0 && len(out) == 0 {
		return nil, fmt.Errorf("getMarketReviews: none of %d items has a title", len(arr))
	}
	return out, nil
}

// findArray returns the first JSON array found among common container keys,
// descending one level into nested objects if needed. found reports whether a
// list was located at all, so an empty list is told apart from an unknown shape.
func findArray(raw json.RawMessage) (arr []json.RawMessage, found bool) {
	keys := []string{"reviews", "items", "result", "data", "mr", "list", "rows"}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, false
	}
	for _, k := range keys {
		v, ok := top[k]
		if !ok {
			continue
		}
		if arr, ok := asArray(v); ok {
			return arr, true
		}
		var nested map[string]json.RawMessage
		if json.Unmarshal(v, &nested) != nil {
			continue // not an object either: try the next key
		}
		for _, nk := range keys {
			if arr, ok := asArray(nested[nk]); ok {
				return arr, true
			}
		}
	}
	return nil, false
}

func asArray(v json.RawMessage) ([]json.RawMessage, bool) {
	if len(v) == 0 {
		return nil, false
	}
	var arr []json.RawMessage
	if err := json.Unmarshal(v, &arr); err != nil || arr == nil {
		return nil, false
	}
	return arr, true
}

// secInfo maps the quote fields we need. getStockQuotesJson returns the same
// quote object as getSecurityInfo (compared field by field on 2026-12-21).
// Confirmed against live responses (XEON.EU, VUAA.EU, EUR/RUR, …): the last
// trade price is `ltp`, the trading currency is `base_currency`, and the day
// change is reported both as a percentage (`pcp`) and an absolute (`chg`), with
// `ClosePrice` as the third source. See quoteDelta for how the three are
// ranked. Text fields are decoded leniently (lenientString), so a type change
// in a cosmetic field cannot zero the price fields decoded alongside it.
type secInfo struct {
	C            lenientString `json:"c"`
	Name         lenientString `json:"name"`
	Name2        lenientString `json:"name2"`
	Short        lenientString `json:"short_name"`
	Ltp          flexFloat     `json:"ltp"`
	L            flexFloat     `json:"l"`
	Last         flexFloat     `json:"last"`
	Chg          flexFloat     `json:"chg"`
	Pcp          flexFloat     `json:"pcp"`
	ClosePrice   flexFloat     `json:"ClosePrice"`
	Curr         lenientString `json:"curr"`
	XCurr        lenientString `json:"x_curr"`
	BaseCurrency lenientString `json:"base_currency"`
	Error        lenientString `json:"error"`
	ErrMsg       lenientString `json:"errMsg"`
}

// lenientString decodes a JSON string and treats any other JSON type as absent.
type lenientString string

func (s *lenientString) UnmarshalJSON(b []byte) error {
	var v string
	if err := json.Unmarshal(b, &v); err != nil {
		*s = "" // a non-string cosmetic field is treated as absent, not fatal
		return nil
	}
	*s = lenientString(strings.TrimSpace(v))
	return nil
}

// price returns the first usable positive last price.
func (s secInfo) price() (float64, bool) {
	for _, f := range []flexFloat{s.Ltp, s.L, s.Last} {
		if f.positive() {
			return f.V, true
		}
	}
	return 0, false
}

// parseQuotes maps a getStockQuotesJson answer ({"result":{"q":[…]}}) to the
// requested symbols, matched case-insensitively on each quote's ticker (`c`);
// a ticker configured in several spellings gets the quote under each of them.
// missing lists the symbols without a usable quote: the gateway drops unknown
// tickers silently, and a quote without a price or with an error is skipped.
// An API error, an unreadable document or an answer that resolves no symbol at
// all — the gateway may return an empty list right after a market-data restart
// — is an error, so the caller keeps its last values instead of blanking them.
func parseQuotes(raw json.RawMessage, symbols []string) (map[string]model.Instrument, []string, error) {
	var r struct {
		Result struct {
			Q []json.RawMessage `json:"q"`
		} `json:"result"`
		Error  lenientString `json:"error"`
		ErrMsg lenientString `json:"errMsg"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, nil, fmt.Errorf("decode %s: %w", cmdQuotes, err)
	}
	if msg := firstNonEmpty(string(r.Error), string(r.ErrMsg)); msg != "" {
		return nil, nil, fmt.Errorf("%s: %w", cmdQuotes, apiError(msg, 0))
	}

	want := make(map[string][]string, len(symbols)) // upper-cased ticker → configured spellings
	for _, s := range symbols {
		key := strings.ToUpper(s)
		want[key] = append(want[key], s)
	}
	out := make(map[string]model.Instrument, len(symbols))
	var problems []error
	for _, el := range r.Result.Q {
		var id struct {
			C lenientString `json:"c"`
		}
		if json.Unmarshal(el, &id) != nil {
			continue // not an object: nothing to match it to
		}
		spellings := want[strings.ToUpper(string(id.C))]
		if len(spellings) == 0 {
			continue // not one of ours
		}
		if _, dup := out[spellings[0]]; dup {
			continue
		}
		for _, sym := range spellings {
			inst, err := parseQuote(sym, el)
			if err != nil {
				problems = append(problems, err)
				break // the same object fails the same way for every spelling
			}
			out[sym] = inst
		}
	}

	var missing []string
	for _, s := range symbols {
		if _, ok := out[s]; !ok {
			missing = append(missing, s)
		}
	}
	if len(out) == 0 {
		err := fmt.Errorf("%s: no quotes resolved for %v (%d returned)", cmdQuotes, symbols, len(r.Result.Q))
		if len(problems) > 0 {
			err = fmt.Errorf("%w: %w", err, errors.Join(problems...))
		}
		return nil, missing, err
	}
	return out, missing, nil
}

// parseQuote maps one quote object to an instrument. It fails when the object
// is not JSON, reports an API error, or carries no finite positive price.
func parseQuote(symbol string, raw json.RawMessage) (model.Instrument, error) {
	var s secInfo
	if err := json.Unmarshal(raw, &s); err != nil {
		return model.Instrument{}, fmt.Errorf("decode quote %s: %w", symbol, err)
	}
	// A price sitting next to an error is never published as fresh.
	if msg := firstNonEmpty(string(s.Error), string(s.ErrMsg)); msg != "" {
		return model.Instrument{}, fmt.Errorf("quote %s: %w", symbol, apiError(msg, 0))
	}
	last, ok := s.price()
	if !ok {
		return model.Instrument{}, fmt.Errorf("quote %s: no valid last price", symbol)
	}

	return model.Instrument{
		Symbol:   symbol,
		Name:     firstNonEmpty(string(s.Short), string(s.Name), string(s.Name2), symbol),
		Last:     last,
		Currency: currencySymbol(firstNonEmpty(string(s.XCurr), string(s.Curr), string(s.BaseCurrency))),
		Delta:    quoteDelta(last, s.Pcp, s.Chg, s.ClosePrice),
	}, nil
}

// quoteDelta picks the day change out of the three numbers a quote
// reports, in order of how much they can be trusted (verified against live
// responses on 2026-08-16):
//
//   - `pcp`, the feed's own percentage, wins whenever it is reported — including
//     a reported 0, which is a real flat day, not a missing value.
//   - `ClosePrice` is used only as a fallback, because it lies in two ways: on FX
//     pairs it is years stale (EUR/RUR carried 80.1 against a live 97.70, which
//     rendered as a fake ▲+22 %), and on exchange instruments it is rolled to the
//     last trade once the session closes, which flattens the day to 0.00 %.
//   - `chg`, the absolute change, is only taken when it agrees with `pcp` — on FX
//     pairs it is derived from the same stale close (EUR/RUR reported +17.60).
//     Otherwise the absolute change is implied from the percentage.
//
// Malformed (non-finite) values are treated as not reported. A part that no
// source reports is flagged missing, never returned as a zero change.
func quoteDelta(last float64, pcp, chg, prevClose flexFloat) model.Delta {
	if !pcp.ok() {
		if prevClose.positive() {
			abs := last - prevClose.V
			return model.Delta{Abs: abs, Pct: abs / prevClose.V * 100}
		}
		if chg.ok() {
			return model.Delta{Abs: chg.V, PctMissing: true} // no base for a percentage
		}
		return model.Delta{PctMissing: true, AbsMissing: true}
	}

	d := model.Delta{Pct: pcp.V}
	if factor := 1 + pcp.V/100; factor > 0 {
		d.Abs = last - last/factor
	}
	// Prefer the feed's own absolute change when the two agree (within a tenth of
	// the implied move), so the reported precision is kept.
	if chg.ok() && chg.V != 0 && d.Abs != 0 && math.Abs(chg.V-d.Abs) <= 0.1*math.Abs(d.Abs) {
		d.Abs = chg.V
	}
	return d
}

// gatewayZone is the zone of the times the gateway sends without one: Moscow,
// as its candle requests document and its news dates show (verified 2026-12-24).
var gatewayZone = time.FixedZone("MSK", 3*60*60)

func parseFlexibleTime(vals ...json.RawMessage) time.Time {
	for _, v := range vals {
		if len(v) == 0 || string(v) == "null" {
			continue
		}
		if n, err := strconv.ParseInt(strings.TrimSpace(string(v)), 10, 64); err == nil && n > 0 {
			return time.Unix(n, 0)
		}
		s := strings.Trim(string(v), `"`)
		// A Unix timestamp may also arrive as a quoted string.
		if n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil && n > 0 {
			return time.Unix(n, 0)
		}
		for _, layout := range []string{time.RFC3339, "2006.01.02 15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02"} {
			if t, err := time.ParseInLocation(layout, s, gatewayZone); err == nil {
				return t
			}
		}
	}
	return time.Time{}
}

func currencySymbol(code string) string { return model.CurrencySymbol(code) }

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
