package app

import (
	"context"
	"maps"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// HistorySource fetches an instrument's daily bars.
type HistorySource interface {
	History(ctx context.Context, symbol string, from, to time.Time) ([]model.PricePoint, error)
}

// chartMonths is how far back the markets-page charts reach.
const chartMonths = 1

// moscow is the zone the broker stamps daily bars in and the MOEX futures
// calendar runs on (UTC+3, no daylight saving).
var moscow = time.FixedZone("MSK", 3*60*60)

// brentFutureRoot is the FREEDOM_BRENT_SYMBOL value that follows the
// front-month MOEX Brent future instead of a fixed ticker.
const brentFutureRoot = "BR"

// futureMonthCodes are the exchange month letters, January first.
const futureMonthCodes = "FGHJKMNQUVXZ"

// brentFutureName captions the oil card when it shows the future: the price
// is in dollars per barrel (the contract settles against ICE Brent).
const brentFutureName = "фьючерс · $ за баррель"

// marketRound is one quote round as the markets page shows it.
type marketRound struct {
	etfs    []model.Instrument
	indices []model.Instrument
	brent   model.Instrument
	fx      []model.Instrument
}

// doMarkets fetches all instrument quotes in one batch and splits them into
// ETFs, indices, Brent, and FX in the configured order. Every configured
// symbol gets a card: a fresh quote, the last known one marked stale when the
// batch missed it, or a placeholder (no Updated time) when it has never been
// seen.
func (a *App) doMarkets(ctx context.Context) {
	if a.deps.Quotes == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	cfg := a.cfg.Freedom
	now := a.now()
	brentSym := brentTicker(cfg.BrentSymbol, now)
	symbols := make([]string, 0, len(cfg.ETFSymbols)+len(cfg.IndexSymbols)+1+len(cfg.FXSymbols))
	symbols = append(symbols, cfg.ETFSymbols...)
	symbols = append(symbols, cfg.IndexSymbols...)
	if brentSym != "" {
		symbols = append(symbols, brentSym)
	}
	symbols = append(symbols, cfg.FXSymbols...)

	fresh, err := a.deps.Quotes.Quotes(ctx, symbols)
	if err != nil {
		// Every configured symbol still gets a card — its last value flagged
		// stale, or a placeholder — even when the very first round failed.
		a.log.Warn("fetch markets", "err", err)
		fresh = nil
	}
	for sym, inst := range fresh {
		inst.Freshness = model.Freshness{Updated: now}
		fresh[sym] = inst
	}
	maps.Copy(a.lastQuotes, fresh)

	quote := func(sym string) model.Instrument {
		inst, ok := fresh[sym]
		if !ok {
			if inst, ok = a.lastQuotes[sym]; ok {
				inst.Stale = true // missed this round: keep the last value, flagged
			} else {
				inst = model.Instrument{Symbol: sym, Name: sym}
			}
		}
		inst.Ticker = sym
		return inst
	}

	var round marketRound
	for _, sym := range cfg.ETFSymbols {
		round.etfs = append(round.etfs, quote(sym))
	}
	for _, sym := range cfg.IndexSymbols {
		inst := quote(sym)
		inst.Symbol, inst.Name = indexLabel(sym)
		inst.Currency = "" // an index is quoted in points
		round.indices = append(round.indices, inst)
	}
	if brentSym != "" {
		round.brent = quote(brentSym)
	}
	round.brent.Symbol, round.brent.Name = "BRENT", "Brent Crude"
	if isBrentFuture(brentSym) {
		// The broker lists the MOEX contract in rubles (its settlement
		// currency), but the price itself is dollars per barrel.
		round.brent.Name, round.brent.Currency = brentFutureName, "$"
	}
	for _, sym := range cfg.FXSymbols {
		inst := quote(sym)
		inst.Symbol = fxDisplay(sym)
		inst.Name = fxName(sym)
		if quoteCur := pairQuoteCurrency(sym); quoteCur != "" {
			inst.Currency = model.CurrencySymbol(quoteCur)
		}
		round.fx = append(round.fx, inst)
	}
	a.store.setMarkets(round)
	if err != nil {
		a.store.fail(srcMarkets)
	}
}

// doHistory refreshes the daily bars behind the index and Brent charts. A
// symbol that fails keeps its last bars (the chart hides them after a day);
// the others still update.
func (a *App) doHistory(ctx context.Context) {
	if a.deps.History == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()

	now := a.now()
	from := now.AddDate(0, -chartMonths, 0)
	for _, sym := range a.chartTickers(now) {
		bars, err := a.deps.History.History(ctx, sym, from, now)
		if err != nil {
			a.log.Warn("fetch price history", "symbol", sym, "err", err)
			continue
		}
		a.store.setHistory(sym, barsSince(bars, from), now)
	}
}

// barsSince drops the bars of days before from's (Moscow) day. The gateway
// may add the bar preceding the range, which would stretch one chart's
// "month" further back than another's.
func barsSince(bars []model.PricePoint, from time.Time) []model.PricePoint {
	y, m, d := from.In(moscow).Date()
	start := time.Date(y, m, d, 0, 0, 0, 0, moscow)
	out := make([]model.PricePoint, 0, len(bars))
	for _, b := range bars {
		if !b.Time.Before(start) {
			out = append(out, b)
		}
	}
	return out
}

// chartTickers lists the symbols whose cards carry a chart: the indices and
// the oil quote.
func (a *App) chartTickers(now time.Time) []string {
	out := append([]string(nil), a.cfg.Freedom.IndexSymbols...)
	if sym := brentTicker(a.cfg.Freedom.BrentSymbol, now); sym != "" {
		out = append(out, sym)
	}
	return out
}

// brentTicker resolves the configured oil symbol at t: "BR" becomes the
// front-month future, anything else is used as configured.
func brentTicker(sym string, t time.Time) string {
	sym = strings.TrimSpace(sym)
	if strings.EqualFold(sym, brentFutureRoot) {
		return frontBrent(t)
	}
	return sym
}

// frontBrent returns the MOEX Brent future to follow at t ("BRF7" is BR-1.27).
// A contract's last trading day is the expiry of the ICE Brent future it
// settles against, at the end of the month before its own month, so in month
// m the front contract is m+1's. In the last four days of m it rolls to m+2's,
// before the near one expires and when trading has already moved on.
func frontBrent(t time.Time) string {
	t = t.In(moscow)
	ahead := 1
	if t.Day() > daysIn(t.Year(), t.Month())-4 {
		ahead = 2
	}
	m := time.Date(t.Year(), t.Month()+time.Month(ahead), 1, 0, 0, 0, 0, moscow)
	return brentFutureRoot + string(futureMonthCodes[m.Month()-1]) + strconv.Itoa(m.Year()%10)
}

// daysIn returns the number of days in the month.
func daysIn(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// isBrentFuture reports whether ticker is a MOEX Brent future such as "BRF7".
func isBrentFuture(ticker string) bool {
	t := strings.ToUpper(ticker)
	return len(t) == 4 && strings.HasPrefix(t, brentFutureRoot) &&
		strings.IndexByte(futureMonthCodes, t[2]) >= 0 && t[3] >= '0' && t[3] <= '9'
}

// indexLabel names an index card: a short title and the market it tracks.
// An unknown index is titled by its ticker.
func indexLabel(ticker string) (title, region string) {
	t := strings.ToUpper(strings.TrimSpace(ticker))
	switch t {
	case "SP500.IDX":
		return "S&P 500", "США"
	case "NASDAQ.IDX":
		return "NASDAQ", "США"
	case "DJI30.IDX":
		return "DOW JONES", "США"
	case "DAX.IDX":
		return "DAX", "Германия"
	case "FTSE.IDX":
		return "FTSE 100", "Великобритания"
	default:
		return strings.TrimSuffix(t, ".IDX"), ""
	}
}

// chartSeries turns daily bars into a card's chart: the weekday closes
// (weekend placeholder bars and thin weekend sessions are dropped), ending at
// the live price so the line stops where the card's price stands — it
// replaces today's bar, or follows the last bar on a weekday the market has
// moved since. A stale quote is left out. It returns nil when fewer than two
// points remain.
func chartSeries(bars []model.PricePoint, live model.Instrument, now time.Time) []float64 {
	out := make([]float64, 0, len(bars)+1)
	var lastDay time.Time
	for _, b := range bars {
		d := b.Time.In(moscow)
		if weekend(d) {
			continue
		}
		out = append(out, b.Close)
		lastDay = d
	}
	if live.Available() && !live.Stale && live.Last > 0 {
		today := now.In(moscow)
		switch {
		case len(out) > 0 && sameDay(lastDay, today):
			out[len(out)-1] = live.Last
		case !weekend(today) && (len(out) == 0 || out[len(out)-1] != live.Last):
			out = append(out, live.Last)
		}
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

func weekend(t time.Time) bool { return t.Weekday() == time.Saturday || t.Weekday() == time.Sunday }

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// pairQuoteCurrency returns the quote currency of an FX pair ("EUR/RUR" →
// "RUR"), or "" when sym is not a pair.
func pairQuoteCurrency(sym string) string {
	if i := strings.IndexAny(sym, "/_"); i > 0 && i < len(sym)-1 {
		return strings.ToUpper(strings.TrimSpace(sym[i+1:]))
	}
	return ""
}

// fxDisplay normalises a Tradernet FX pair for the card title. The API quotes
// the ruble under its legacy ISO code RUR (e.g. EUR/RUR); the familiar label is
// RUB, so the title shows RUB while the request keeps the API's RUR symbol.
func fxDisplay(pair string) string {
	return strings.ReplaceAll(strings.ToUpper(pair), "RUR", "RUB")
}

// fxName maps a currency pair to a Russian label.
func fxName(pair string) string {
	base := pair
	if i := strings.IndexAny(pair, "/_"); i > 0 {
		base = pair[:i]
	}
	switch strings.ToUpper(base) {
	case "EUR":
		return "Евро"
	case "USD":
		return "Доллар"
	case "CNY", "CNH":
		return "Юань"
	case "GBP":
		return "Фунт"
	default:
		return base
	}
}
