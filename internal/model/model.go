// Package model holds the domain types shared between the data sources, the
// renderer, and the application loop. It has no external dependencies so every
// other package can import it freely.
package model

import (
	"image"
	"strings"
	"time"
)

// Direction is the sign of a day-over-day change, used to colour numbers
// (green for up, red for down, neutral for flat).
type Direction int

const (
	// Down means the value decreased.
	Down Direction = -1
	// Flat means the value did not change.
	Flat Direction = 0
	// Up means the value increased.
	Up Direction = 1
)

// Delta is a change over the trading day: absolute and percentage. A zero is a
// reported zero; a field the source did not report is flagged missing instead,
// so "no change reported" never reads as a confirmed flat day.
type Delta struct {
	Abs float64
	Pct float64
	// PctMissing and AbsMissing mark a percentage or absolute change the source
	// did not report. The zero value (both reported) suits every source that
	// always computes both, such as the portfolio P&L.
	PctMissing bool
	AbsMissing bool
}

// Known reports whether any part of the change was reported.
func (d Delta) Known() bool { return !d.PctMissing || !d.AbsMissing }

// Direction reports whether the delta is up, down, or flat. Percentage is
// preferred; the absolute change is the fallback when no percentage is reported.
//
// A percentage that rounds to 0.00% on screen counts as flat: the dial prints
// two decimals, so a −0.0007% tick would otherwise be drawn as a red fall that
// the number itself does not show.
func (d Delta) Direction() Direction {
	const flatPct = 0.005

	switch {
	case !d.Known():
		return Flat
	case d.PctMissing:
		switch {
		case d.Abs > 0:
			return Up
		case d.Abs < 0:
			return Down
		default:
			return Flat
		}
	case d.Pct >= flatPct:
		return Up
	case d.Pct <= -flatPct:
		return Down
	case d.Pct != 0:
		return Flat // reported, but too small to render
	case d.Abs > 0:
		return Up
	case d.Abs < 0:
		return Down
	default:
		return Flat
	}
}

// WeatherCategory groups WMO weather codes into the handful of buckets the
// renderer draws icons for.
type WeatherCategory int

// Weather categories the renderer knows how to draw.
const (
	WeatherClear WeatherCategory = iota
	WeatherPartly
	WeatherCloudy
	WeatherFog
	WeatherRain
	WeatherSnow
	WeatherThunder
)

// DescribeWMO maps a WMO weather code to a drawing category and a short Russian
// label. Unknown codes fall back to cloudy / "—".
func DescribeWMO(code int) (WeatherCategory, string) {
	switch code {
	case 0:
		return WeatherClear, "Ясно"
	case 1:
		return WeatherPartly, "Малооблачно"
	case 2:
		return WeatherPartly, "Облачно"
	case 3:
		return WeatherCloudy, "Пасмурно"
	case 45, 48:
		return WeatherFog, "Туман"
	case 51, 53, 55:
		return WeatherRain, "Морось"
	case 56, 57:
		return WeatherRain, "Ледяная морось"
	case 61, 63, 65:
		return WeatherRain, "Дождь"
	case 66, 67:
		return WeatherRain, "Ледяной дождь"
	case 71, 73, 75:
		return WeatherSnow, "Снег"
	case 77:
		return WeatherSnow, "Снежные зёрна"
	case 80, 81, 82:
		return WeatherRain, "Ливень"
	case 85, 86:
		return WeatherSnow, "Снегопад"
	case 95:
		return WeatherThunder, "Гроза"
	case 96, 99:
		return WeatherThunder, "Гроза с градом"
	default:
		return WeatherCloudy, "—"
	}
}

// WeatherNow is the current observation.
type WeatherNow struct {
	TempC    float64
	FeelsC   float64
	Code     int
	Humidity int
	WindKmh  float64
}

// WeatherHour is a single hourly forecast point.
type WeatherHour struct {
	Time  time.Time
	TempC float64
	Code  int
}

// WeatherDay is a single daily forecast point.
type WeatherDay struct {
	Date time.Time
	MinC float64
	MaxC float64
	Code int
}

// MaxDataAge is how old a block may be before it is hidden: past it the screen
// shows "нет данных" instead of a day-old figure, even with a stale marker.
// Quotes of the day are exempt — a quotation does not describe the present.
const MaxDataAge = 24 * time.Hour

// MaxETFs, MaxIndices and MaxFX are how many ETF, index and FX cards the
// markets page has room for; configuration with more symbols is rejected rather
// than cut silently.
const (
	MaxETFs    = 4
	MaxIndices = 2
	MaxFX      = 3
)

// Freshness records when a block of data was last fetched successfully and
// whether it should be flagged as out of date. A zero Updated means the block
// has never been fetched: the renderer shows a placeholder instead of zeros,
// because a missing balance, price or temperature must never look like a real 0.
type Freshness struct {
	// Updated is the time of the last successful fetch (zero = never).
	Updated time.Time
	// Stale is set when the last refresh failed or the data is older than the
	// source's staleness limit; the last known values stay on screen, marked.
	Stale bool
}

// Available reports whether the block holds fetched data.
func (f Freshness) Available() bool { return !f.Updated.IsZero() }

// Weather aggregates current conditions plus the short hourly and daily
// forecasts shown in the header.
type Weather struct {
	Freshness
	City  string
	Now   WeatherNow
	Hours []WeatherHour // next few hours
	Days  []WeatherDay  // next few days
}

// Instrument is a quote: an ETF, an index, a commodity, or an FX pair. For FX
// pairs Symbol is the pair (e.g. "EUR/RUB"), Last is the rate, and Currency is
// the quote currency symbol; an index has no Currency (it is quoted in
// points). Freshness is tracked per instrument, so one stale symbol in a
// partial batch is flagged on its own card.
type Instrument struct {
	Freshness
	// Ticker is the broker symbol the quote was requested under (e.g.
	// "SP500.IDX"); Symbol is the label the card shows ("S&P 500").
	Ticker   string
	Symbol   string
	Name     string
	Last     float64
	Currency string
	Delta    Delta
	// History is the recent daily closing prices, oldest first and ending at
	// the current price, for the card's chart; empty when there is none.
	History []float64
}

// PricePoint is one bar of an instrument's price history: the bar's start and
// its closing (or, for today's bar, latest) price.
type PricePoint struct {
	Time  time.Time
	Close float64
}

// Position is a single holding in the portfolio. Value/Delta are in the
// position's own currency (for the card); Weight is its share of the total
// portfolio value (0..1), precomputed in the home currency so the allocation
// bar is correct even when holdings span several currencies.
type Position struct {
	Symbol   string
	Name     string
	Qty      float64
	Value    float64
	Currency string
	Delta    Delta
	Weight   float64
}

// Portfolio is the account summary plus its positions. TotalCurrency is the
// currency TotalValue is actually expressed in: EUR when the broker's figure
// could be converted, otherwise the account's own currency — never a label the
// number was not converted to. TotalDeltaKnown is false when the profit could
// not be summed in that currency (a holding without an exchange rate).
type Portfolio struct {
	Freshness
	TotalValue      float64
	TotalCurrency   string
	TotalDelta      Delta
	TotalDeltaKnown bool
	Positions       []Position
}

// Period is a span of whole days, both ends included.
type Period struct {
	From time.Time
	To   time.Time
}

// AccountKind is what sort of account a balance belongs to; it picks the icon.
type AccountKind int

const (
	// AccountBank is an everyday bank account.
	AccountBank AccountKind = iota
	// AccountSavings is a savings account.
	AccountSavings
	// AccountCash is a cash wallet.
	AccountCash
)

// Account is one personal account: its balance in its own currency and the
// change since the start of Finances.Month.
type Account struct {
	Name     string
	Kind     AccountKind
	Balance  float64
	Currency string
	Delta    Delta
}

// Finances are the personal finances of the current month up to today. Sums
// are in Currency; Spent and PrevSpent are positive. Prev covers the same days
// of the previous month, which the spending is compared with.
type Finances struct {
	Freshness
	Month      Period
	Prev       Period
	Currency   string
	Balance    float64 // Earned less Spent
	Earned     float64
	Spent      float64
	PrevSpent  float64
	SpentDelta Delta
	Accounts   []Account
}

// NewsItem is one market-review headline.
type NewsItem struct {
	Title  string
	Date   time.Time
	Source string
}

// Quote is a single quotation with its author.
type Quote struct {
	Text   string
	Author string
}

// UsageWindow is one rolling provider rate-limit window. Utilization is the
// fraction consumed (0..1), Duration is the window length, and ResetAt is when
// it rolls over. Valid distinguishes an unavailable window from a real 0%.
type UsageWindow struct {
	Utilization float64
	Duration    time.Duration
	ResetAt     time.Time
	Valid       bool
}

// ProviderUsage is the latest short and long rate-limit windows for one AI
// provider. Stale means a refresh failed after a previous successful fetch, so
// the last known values remain useful but must be labelled accordingly.
type ProviderUsage struct {
	Updated   time.Time
	Primary   UsageWindow
	Secondary UsageWindow
	Stale     bool
}

// Available reports whether at least one real usage window is present.
func (u ProviderUsage) Available() bool {
	return u.Primary.Valid || u.Secondary.Valid
}

// Photo is one picture or video of the photo library. Its contents are shared
// between snapshots and must not be changed.
type Photo struct {
	// Image is the upright picture, or a still of the video.
	Image image.Image
	// Clip is a few seconds of the video as an animated WebP; empty for a
	// picture.
	Clip []byte
}

// Available reports whether there is a picture to show.
func (p Photo) Available() bool { return p.Image != nil }

// Snapshot is the immutable view of all data the renderer needs for one frame.
// The application loop assembles it from the latest values held in the store.
// Generated is the time the frame was assembled, not the age of the data: each
// block carries its own Freshness.
type Snapshot struct {
	Generated time.Time
	Weather   Weather
	Portfolio Portfolio
	ETFs      []Instrument
	// Indices are the stock market indices (US and European by default).
	Indices []Instrument
	Brent   Instrument
	FX      []Instrument
	// Finances are the personal accounts and the month's budget.
	Finances Finances
	News     []NewsItem
	// NewsStale marks the headlines as left over from an earlier refresh.
	NewsStale bool
	Quotes    []Quote
	Claude    ProviderUsage
	Codex     ProviderUsage
	// Antigravity holds the Gemini quota group from the Antigravity CLI.
	Antigravity ProviderUsage
	// Photo is the picture or video of the photo page.
	Photo Photo
}

// CurrencySymbol maps an ISO currency code (Tradernet's RUR included) to the
// symbol shown on the dashboard; unknown codes are shown as-is.
func CurrencySymbol(code string) string {
	switch strings.ToUpper(strings.TrimSpace(code)) {
	case "EUR":
		return "€"
	case "USD":
		return "$"
	case "RUB", "RUR":
		return "₽"
	case "CNY", "CNH":
		return "¥"
	case "GBP":
		return "£"
	case "":
		return ""
	default:
		return code
	}
}
