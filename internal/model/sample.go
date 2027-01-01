package model

import (
	"image"
	"image/color"
	"math"
	"time"
)

// SampleSnapshot returns a fully populated snapshot with plausible fake data.
// It is used by the `--fake` preview mode so the layout can be iterated without
// network access or credentials.
func SampleSnapshot(now time.Time) Snapshot {
	day := now.Truncate(24 * time.Hour)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	prevStart := monthStart.AddDate(0, -1, 0)
	prevDay := min(now.Day(), monthStart.AddDate(0, 0, -1).Day())
	fresh := Freshness{Updated: now}
	return Snapshot{
		Generated: now,
		Weather: Weather{
			Freshness: fresh,
			City:      "Гамбург",
			Now: WeatherNow{
				TempC:    18.1,
				FeelsC:   16.4,
				Code:     80,
				Humidity: 64,
				WindKmh:  13.9,
			},
			Hours: []WeatherHour{
				{Time: now.Add(1 * time.Hour), TempC: 18.4, Code: 3},
				{Time: now.Add(2 * time.Hour), TempC: 19.0, Code: 2},
				{Time: now.Add(3 * time.Hour), TempC: 17.6, Code: 61},
			},
			Days: []WeatherDay{
				{Date: day.AddDate(0, 0, 1), MinC: 11, MaxC: 20, Code: 1},
				{Date: day.AddDate(0, 0, 2), MinC: 12, MaxC: 22, Code: 95},
				{Date: day.AddDate(0, 0, 3), MinC: 10, MaxC: 17, Code: 71},
			},
		},
		Portfolio: Portfolio{
			Freshness:  fresh,
			TotalValue: 12340.55, TotalCurrency: "€",
			TotalDelta: Delta{Abs: 146.20, Pct: 1.20}, TotalDeltaKnown: true,
			Positions: []Position{
				{Symbol: "IBCI.EU", Name: "iShares € Infl Bond", Qty: 42, Value: 4210.10, Currency: "€", Delta: Delta{Abs: 38.4, Pct: 0.92}, Weight: 0.341},
				{Symbol: "4GLD.EU", Name: "Xetra-Gold", Qty: 60, Value: 3180.00, Currency: "€", Delta: Delta{Abs: -22.1, Pct: -0.69}, Weight: 0.258},
				{Symbol: "XEON.EU", Name: "Xtrackers EUR O/N", Qty: 18, Value: 2890.40, Currency: "€", Delta: Delta{Abs: 1.2, Pct: 0.04}, Weight: 0.234},
				{Symbol: "IQQ0.EU", Name: "iShares MSCI", Qty: 25, Value: 2060.05, Currency: "€", Delta: Delta{Abs: 49.7, Pct: 2.47}, Weight: 0.167},
			},
		},
		ETFs: []Instrument{
			{Freshness: fresh, Symbol: "XEON.EU", Name: "Xtrackers EUR O/N", Last: 160.58, Currency: "€", Delta: Delta{Abs: 0.06, Pct: 0.04}},
			{Freshness: fresh, Symbol: "IQQ0.EU", Name: "iShares MSCI", Last: 82.40, Currency: "€", Delta: Delta{Abs: 1.99, Pct: 2.47}},
			{Freshness: fresh, Symbol: "IBCI.EU", Name: "iShares € Infl Bond", Last: 100.24, Currency: "€", Delta: Delta{Abs: 0.91, Pct: 0.92}},
			{Freshness: fresh, Symbol: "4GLD.EU", Name: "Xetra-Gold", Last: 53.00, Currency: "€", Delta: Delta{Abs: -0.37, Pct: -0.69}},
		},
		Indices: []Instrument{
			{Freshness: fresh, Ticker: "SP500.IDX", Symbol: "S&P 500", Name: "США", Last: 7335.19, Delta: Delta{Abs: 33.86, Pct: 0.46},
				History: sampleHistory(7180, 7335.19, 22, 1.3)},
			{Freshness: fresh, Ticker: "DAX.IDX", Symbol: "DAX", Name: "Германия", Last: 25785.64, Delta: Delta{Abs: 320.76, Pct: 1.26},
				History: sampleHistory(25900, 25785.64, 22, 4.4)},
		},
		Brent: Instrument{Freshness: fresh, Ticker: "BRF7", Symbol: "BRENT", Name: "фьючерс · $ за баррель", Last: 90.53, Currency: "$",
			Delta: Delta{Abs: -0.07, Pct: -0.08}, History: sampleHistory(92.97, 90.53, 26, 0.7)},
		FX: []Instrument{
			{Freshness: fresh, Symbol: "EUR/RUB", Name: "Евро", Last: 98.72, Currency: "₽", Delta: Delta{Abs: 0.34, Pct: 0.35}},
			{Freshness: fresh, Symbol: "USD/RUB", Name: "Доллар", Last: 91.05, Currency: "₽", Delta: Delta{Abs: -0.18, Pct: -0.20}},
			{Freshness: fresh, Symbol: "CNY/RUB", Name: "Юань", Last: 12.58, Currency: "₽", Delta: Delta{Abs: 0.02, Pct: 0.16}},
		},
		Finances: Finances{
			Freshness: fresh,
			Month:     Period{From: monthStart, To: now},
			Prev:      Period{From: prevStart, To: prevStart.AddDate(0, 0, prevDay-1)},
			Currency:  "€",
			Balance:   1284.30, Earned: 4850, Spent: 3565.70, PrevSpent: 3310.25,
			SpentDelta: Delta{Abs: 255.45, Pct: 7.72},
			Accounts: []Account{
				{Name: "Girokonto", Kind: AccountBank, Balance: 1240.18, Currency: "€", Delta: Delta{Abs: 96.40, Pct: 8.43}},
				{Name: "сберегательный счёт в банке", Kind: AccountSavings, Balance: 8200, Currency: "€", Delta: Delta{Abs: -900, Pct: -9.89}},
				{Name: "Кошелёк с наличными", Kind: AccountCash, Balance: 310.50, Currency: "€", Delta: Delta{}},
				{Name: "Рублёвый счёт", Kind: AccountBank, Balance: 24300.75, Currency: "₽", Delta: Delta{Abs: -61200, Pct: -71.58}},
				{Name: "Карта", Kind: AccountBank, Balance: 642.09, Currency: "€", Delta: Delta{Abs: 318.77, Pct: 98.59}},
				{Name: "Tagesgeld", Kind: AccountSavings, Balance: 1500, Currency: "€", Delta: Delta{Abs: 1500, PctMissing: true}},
			},
		},
		News: []NewsItem{
			{Title: "ЕЦБ сохранил ставку на уровне 4%, рынок ждёт снижения осенью", Date: now.Add(-40 * time.Minute), Source: "Freedom24"},
			{Title: "Нефть Brent скорректировалась на фоне роста запасов в США", Date: now.Add(-90 * time.Minute), Source: "Freedom24"},
			{Title: "Индекс S&P 500 обновил исторический максимум", Date: now.Add(-3 * time.Hour), Source: "Freedom24"},
		},
		Quotes: []Quote{
			{Text: "Представьте себе, какая была бы тишина, если бы люди говорили только то, что знают.", Author: "Карел Чапек"},
			{Text: "Умом Россию не понять,\nАршином общим не измерить:\nУ ней особенная стать —\nВ Россию можно только верить.", Author: "Ф. И. Тютчев"},
		},
		Claude: ProviderUsage{
			Updated: now,
			Primary: UsageWindow{
				Utilization: 0.33,
				Duration:    5 * time.Hour,
				ResetAt:     now.Add(2*time.Hour + 13*time.Minute),
				Valid:       true,
			},
			Secondary: UsageWindow{
				Utilization: 0.71,
				Duration:    7 * 24 * time.Hour,
				ResetAt:     now.Add(5 * 24 * time.Hour),
				Valid:       true,
			},
		},
		Codex: ProviderUsage{
			Updated: now,
			Secondary: UsageWindow{
				Utilization: 0.08,
				Duration:    7 * 24 * time.Hour,
				ResetAt:     now.Add(6*24*time.Hour + 4*time.Hour),
				Valid:       true,
			},
		},
		Antigravity: ProviderUsage{
			Updated: now,
			Primary: UsageWindow{
				Utilization: 0.12,
				Duration:    5 * time.Hour,
				ResetAt:     now.Add(3*time.Hour + 41*time.Minute),
				Valid:       true,
			},
			Secondary: UsageWindow{
				Utilization: 0.31,
				Duration:    7 * 24 * time.Hour,
				ResetAt:     now.Add(3*24*time.Hour + 23*time.Hour),
				Valid:       true,
			},
		},
		Photo: Photo{Image: samplePhoto(960, 640)},
	}
}

// samplePhoto paints a simple landscape: a sky with a low sun over two hills.
func samplePhoto(w, h int) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	fw, fh := float64(w), float64(h)
	for y := range h {
		for x := range w {
			fx, fy := float64(x)/fw, float64(y)/fh
			c := color.RGBA{R: uint8(60 + 180*fy), G: uint8(110 + 70*fy), B: uint8(190 - 60*fy), A: 255}
			if math.Hypot(float64(x)-0.7*fw, float64(y)-0.42*fh) < 0.07*fh {
				c = color.RGBA{R: 255, G: 236, B: 170, A: 255}
			}
			if fy > 0.62+0.08*math.Sin(fx*5+1) {
				c = color.RGBA{R: 52, G: 84, B: 92, A: 255}
			}
			if fy > 0.78+0.06*math.Sin(fx*7+4) {
				c = color.RGBA{R: 26, G: 48, B: 46, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

// sampleHistory returns n deterministic daily closes drifting from first to
// last with a few market-like swings, so previews show a believable chart.
func sampleHistory(first, last float64, n int, phase float64) []float64 {
	out := make([]float64, n)
	swing := math.Abs(last-first)*0.6 + first*0.008
	for i := range out {
		t := float64(i) / float64(n-1)
		wave := math.Sin(t*7.3+phase)*0.6 + math.Sin(t*17.9+phase*2)*0.25
		out[i] = first + (last-first)*t + swing*wave*math.Sin(t*math.Pi)
	}
	out[n-1] = last
	return out
}
