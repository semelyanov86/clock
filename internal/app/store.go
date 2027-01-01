package app

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
)

// minStaleAfter is the floor of every staleness limit, so a source with a short
// interval is not flagged after a single slow round.
const minStaleAfter = 2 * time.Minute

// staleAfter is how old a source's data may get before it is flagged: three
// missed refreshes, but never less than minStaleAfter.
func staleAfter(interval time.Duration) time.Duration {
	return max(3*interval, minStaleAfter)
}

// store holds the latest value from each data source. It is safe for concurrent
// use: fetchers write, the frame loop reads. Values are copied on the way in
// and out (including nested slices), so neither a fetcher reusing its buffers
// nor a consumer sorting a snapshot can change what the store holds.
//
// Each block keeps the time of its last successful fetch; a failed refresh only
// sets a flag, so the last good data stays on screen, marked stale, instead of
// being blanked or replaced by zeros.
type store struct {
	limits storeLimits

	mu         sync.RWMutex
	weather    model.Weather
	weatherErr bool
	portfolio  model.Portfolio
	portErr    bool
	finances   model.Finances
	finErr     bool
	etfs       []model.Instrument
	indices    []model.Instrument
	brent      model.Instrument
	fx         []model.Instrument
	marketsErr bool
	// history holds each charted ticker's daily bars and when they arrived.
	history     map[string]historyEntry
	news        []model.NewsItem
	newsUpdated time.Time
	newsErr     bool
	quotes      []model.Quote
	claude      model.ProviderUsage
	codex       model.ProviderUsage
	antigravity model.ProviderUsage
	// photo is the picture of the photo page; photoUsed is set once it was
	// shown, which asks for the next one. It never goes stale.
	photo     model.Photo
	photoUsed bool
}

// historyEntry is the last good price history of one ticker.
type historyEntry struct {
	bars []model.PricePoint
	at   time.Time
}

// storeLimits are the per-source staleness limits.
type storeLimits struct {
	weather, portfolio, finances, markets, news, claude, codex, antigravity time.Duration
}

func newStore(iv config.Intervals) *store {
	return &store{limits: storeLimits{
		weather:     staleAfter(iv.Weather),
		portfolio:   staleAfter(iv.Portfolio),
		finances:    staleAfter(iv.Finances),
		markets:     staleAfter(iv.Markets),
		news:        staleAfter(iv.News),
		claude:      staleAfter(iv.Claude),
		codex:       staleAfter(iv.Codex),
		antigravity: staleAfter(iv.Antigravity),
	}}
}

// source names a store block for failure tracking.
type source int

const (
	srcWeather source = iota
	srcPortfolio
	srcFinances
	srcMarkets
	srcNews
	srcClaude
	srcCodex
	srcAntigravity
)

// fail records a failed refresh of src: the data it holds is kept but flagged.
func (s *store) fail(src source) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch src {
	case srcWeather:
		s.weatherErr = true
	case srcPortfolio:
		s.portErr = true
	case srcFinances:
		s.finErr = true
	case srcMarkets:
		s.marketsErr = true
	case srcNews:
		s.newsErr = true
	case srcClaude:
		s.claude.Stale = s.claude.Available()
	case srcCodex:
		s.codex.Stale = s.codex.Available()
	case srcAntigravity:
		s.antigravity.Stale = s.antigravity.Available()
	}
}

func (s *store) setWeather(w model.Weather, at time.Time) {
	w = cloneWeather(w)
	w.Freshness = model.Freshness{Updated: at}
	s.mu.Lock()
	s.weather, s.weatherErr = w, false
	s.mu.Unlock()
}

func (s *store) setPortfolio(p model.Portfolio, at time.Time) {
	p = clonePortfolio(p)
	p.Freshness = model.Freshness{Updated: at}
	s.mu.Lock()
	s.portfolio, s.portErr = p, false
	s.mu.Unlock()
}

func (s *store) setFinances(f model.Finances, at time.Time) {
	f = cloneFinances(f)
	f.Freshness = model.Freshness{Updated: at}
	s.mu.Lock()
	s.finances, s.finErr = f, false
	s.mu.Unlock()
}

// setMarkets stores one quote round. Each instrument carries its own
// freshness (see App.doMarkets), so a symbol missing from a partial batch keeps
// its older timestamp.
func (s *store) setMarkets(m marketRound) {
	s.mu.Lock()
	s.etfs, s.indices, s.brent, s.fx = slices.Clone(m.etfs), slices.Clone(m.indices), m.brent, slices.Clone(m.fx)
	s.marketsErr = false
	s.mu.Unlock()
}

// setHistory stores the daily bars of one charted ticker. Entries too old to
// chart are dropped, so a rolled-over future's ticker does not linger.
func (s *store) setHistory(ticker string, bars []model.PricePoint, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.history == nil {
		s.history = make(map[string]historyEntry)
	}
	maps.DeleteFunc(s.history, func(_ string, h historyEntry) bool { return at.Sub(h.at) > model.MaxDataAge })
	s.history[ticker] = historyEntry{bars: slices.Clone(bars), at: at}
}

func (s *store) setNews(n []model.NewsItem, at time.Time) {
	s.mu.Lock()
	s.news, s.newsUpdated, s.newsErr = slices.Clone(n), at, false
	s.mu.Unlock()
}

func (s *store) setQuotes(q []model.Quote) {
	s.mu.Lock()
	s.quotes = slices.Clone(q)
	s.mu.Unlock()
}

func (s *store) hasQuotes() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.quotes) > 0
}

func (s *store) setClaude(u model.ProviderUsage) {
	u.Stale = false
	s.mu.Lock()
	s.claude = u
	s.mu.Unlock()
}

func (s *store) setCodex(u model.ProviderUsage) {
	u.Stale = false
	s.mu.Lock()
	s.codex = u
	s.mu.Unlock()
}

func (s *store) setAntigravity(u model.ProviderUsage) {
	u.Stale = false
	s.mu.Lock()
	s.antigravity = u
	s.mu.Unlock()
}

func (s *store) setPhoto(p model.Photo) {
	s.mu.Lock()
	s.photo, s.photoUsed = p, false
	s.mu.Unlock()
}

// usePhoto marks the current photo as shown.
func (s *store) usePhoto() {
	s.mu.Lock()
	s.photoUsed = true
	s.mu.Unlock()
}

// needsPhoto reports whether there is no photo waiting to be shown.
func (s *store) needsPhoto() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.photoUsed || !s.photo.Available()
}

// snapshot returns an independent copy of the current data for one frame, with
// every block's Stale flag computed for now. Only the photo is shared, as it is
// large and never changed.
func (s *store) snapshot(now time.Time) model.Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()

	weather := cloneWeather(s.weather)
	weather.Stale = stale(weather.Freshness, s.weatherErr, now, s.limits.weather)
	portfolio := clonePortfolio(s.portfolio)
	portfolio.Stale = stale(portfolio.Freshness, s.portErr, now, s.limits.portfolio)

	finances := cloneFinances(s.finances)
	finances.Stale = stale(finances.Freshness, s.finErr, now, s.limits.finances)

	markets := func(in []model.Instrument) []model.Instrument {
		out := slices.Clone(in)
		for i := range out {
			out[i].Stale = stale(out[i].Freshness, s.marketsErr || out[i].Stale, now, s.limits.markets)
		}
		return out
	}
	brent := s.brent
	brent.Stale = stale(brent.Freshness, s.marketsErr || brent.Stale, now, s.limits.markets)
	brent = s.withChart(brent, now)
	indices := markets(s.indices)
	for i := range indices {
		indices[i] = s.withChart(indices[i], now)
	}

	// Headlines older than MaxDataAge are dropped rather than shown as news;
	// the quotes of the day are exempt (a quotation does not age).
	var news []model.NewsItem
	if !s.newsUpdated.IsZero() && now.Sub(s.newsUpdated) <= model.MaxDataAge {
		news = slices.Clone(s.news)
	}

	return model.Snapshot{
		Generated:   now,
		Weather:     weather,
		Portfolio:   portfolio,
		ETFs:        markets(s.etfs),
		Indices:     indices,
		Brent:       brent,
		FX:          markets(s.fx),
		Finances:    finances,
		News:        news,
		NewsStale:   len(news) > 0 && stale(model.Freshness{Updated: s.newsUpdated}, s.newsErr, now, s.limits.news),
		Quotes:      slices.Clone(s.quotes),
		Claude:      usageAt(s.claude, now, s.limits.claude),
		Codex:       usageAt(s.codex, now, s.limits.codex),
		Antigravity: usageAt(s.antigravity, now, s.limits.antigravity),
		Photo:       s.photo,
	}
}

// withChart attaches the chart of inst's ticker, built from its stored bars
// and its live quote; bars older than MaxDataAge draw no chart. The caller
// holds the read lock and has already computed inst.Stale.
func (s *store) withChart(inst model.Instrument, now time.Time) model.Instrument {
	inst.History = nil
	h, ok := s.history[inst.Ticker]
	if ok && inst.Ticker != "" && now.Sub(h.at) <= model.MaxDataAge {
		inst.History = chartSeries(h.bars, inst, now)
	}
	return inst
}

// stale reports whether data with freshness f must be flagged at now: its last
// refresh failed, or it is older than limit. Never-fetched data is not "stale"
// — it is unavailable, which the renderer shows differently.
func stale(f model.Freshness, failed bool, now time.Time, limit time.Duration) bool {
	if !f.Available() {
		return false
	}
	return failed || now.Sub(f.Updated) > limit
}

// usageAt flags usage older than limit as stale, and drops usage older than
// MaxDataAge altogether: a day-old percentage says nothing about the window
// running now, so the panel shows "НЕТ ДАННЫХ" instead.
func usageAt(u model.ProviderUsage, now time.Time, limit time.Duration) model.ProviderUsage {
	if !u.Available() || u.Updated.IsZero() {
		return u
	}
	age := now.Sub(u.Updated)
	switch {
	case age > model.MaxDataAge:
		return model.ProviderUsage{}
	case age > limit:
		u.Stale = true
	}
	return u
}

func cloneWeather(w model.Weather) model.Weather {
	w.Hours = slices.Clone(w.Hours)
	w.Days = slices.Clone(w.Days)
	return w
}

func cloneFinances(f model.Finances) model.Finances {
	f.Accounts = slices.Clone(f.Accounts)
	return f
}

func clonePortfolio(p model.Portfolio) model.Portfolio {
	p.Positions = slices.Clone(p.Positions)
	return p
}
