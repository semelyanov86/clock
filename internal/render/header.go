package render

import (
	"strconv"
	"strings"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// drawHeader draws the fixed top section (native-clock region kept clear, date,
// current weather, and the 3-hour / 3-day forecast strip) and returns the y of
// its bottom edge.
func (r *Renderer) drawHeader(dc *gg.Context, snap model.Snapshot) float64 {
	// Panel A: clock region + date + current weather.
	fillPanel(dc, 20, 20, 760, 270, 22)

	r.drawDate(dc, snap.Generated)
	weatherOK := fresh(snap.Weather.Freshness, snap.Generated)
	if weatherOK {
		r.drawWeatherNow(dc, snap.Weather)
	} else {
		r.drawWeatherMissing(dc)
	}

	// Panel B: forecast strip (hours | days).
	fillPanel(dc, 20, 302, 760, 124, 18)
	dc.SetHexColor(theme.strokeSoft)
	dc.SetLineWidth(1.5)
	dc.DrawLine(400, 322, 400, 406)
	dc.Stroke()

	if weatherOK {
		r.drawForecast(dc, snap.Weather)
	}
	return 426
}

// drawWeatherMissing keeps the weather row's shape with placeholders instead
// of drawing zeros (0° and code 0 "clear" would read as a real reading).
func (r *Renderer) drawWeatherMissing(dc *gg.Context) {
	r.text(dc, "—", 126, 228, 0, fontBold, 64, theme.muted)
	r.text(dc, "нет данных", 250, 228, 0, fontBold, 22, theme.muted)
	r.headerStat(dc, 466, "ОЩУЩ.", "—")
	r.headerStat(dc, 578, "ВЛАЖН.", "—")
	r.headerStat(dc, 698, "ВЕТЕР", "—")
	r.headerDividers(dc)
}

func (r *Renderer) headerDividers(dc *gg.Context) {
	dc.SetHexColor(theme.strokeSoft)
	dc.SetLineWidth(1.5)
	for _, dx := range []float64{416, 517, 639} {
		dc.DrawLine(dx, 214, dx, 256)
		dc.Stroke()
	}
}

func (r *Renderer) drawDate(dc *gg.Context, generated time.Time) {
	t := generated.In(r.loc)
	weekday := strings.ToUpper(ruWeekdayLong(t))
	dayMonth := strconv.Itoa(t.Day()) + " " + ruMonthGen(t.Month())
	year := strconv.Itoa(t.Year())

	weekday = r.fit(dc, weekday, fontBold, 24, 300)
	r.text(dc, weekday, 758, 62, 1, fontBold, 24, theme.accent)
	r.text(dc, dayMonth, 758, 112, 1, fontBold, 46, theme.text)
	r.text(dc, year, 758, 156, 1, fontRegular, 22, theme.muted)
}

func (r *Renderer) drawWeatherNow(dc *gg.Context, w model.Weather) {
	drawWeatherIcon(dc, 74, 232, 78, w.Now.Code)
	temp := roundTemp(w.Now.TempC)
	r.text(dc, temp, 126, 228, 0, fontBold, 64, theme.text)

	// Condition + city sit between the big temperature and the stat cluster. The
	// label shrinks (rather than truncates) so a long word never crosses into the
	// first divider, and the block is capped well short of the readouts. A wide
	// temperature ("−12°") pushes the block right instead of touching it.
	x := max(250, 126+r.measure(dc, temp, fontBold, 64)+14)
	maxW := min(150, 406-x)
	_, label := model.DescribeWMO(w.Now.Code)
	labelSize := r.fitSize(dc, label, fontBold, 26, 18, maxW)
	r.text(dc, r.fit(dc, label, fontBold, labelSize, maxW), x, 212, 0, fontBold, labelSize, theme.accent2)
	switch {
	case w.Stale:
		// The reading is old: say so where the city goes.
		r.staleChip(dc, x, 250, 0)
	case w.City != "":
		r.text(dc, r.fit(dc, w.City, fontRegular, 24, maxW), x, 250, 0, fontRegular, 24, theme.muted)
	default:
		r.text(dc, "—", x, 250, 0, fontRegular, 24, theme.muted)
	}

	// HUD readout cluster: three labelled stats, fenced off from the weather block
	// and from each other by hairline dividers, far more legible at a distance.
	r.headerStat(dc, 466, "ОЩУЩ.", roundTemp(w.Now.FeelsC))
	r.headerStat(dc, 578, "ВЛАЖН.", strconv.Itoa(w.Now.Humidity)+"%")
	r.headerStat(dc, 698, "ВЕТЕР", formatWind(w.Now.WindKmh))
	r.headerDividers(dc)
}

// headerStat draws one small instrument-cluster reading: an uppercase caption
// over a bold value, centred on cx. The value shrinks to fit its column so
// longer readings (e.g. "13 км/ч") are never clipped.
func (r *Renderer) headerStat(dc *gg.Context, cx float64, label, value string) {
	r.text(dc, label, cx, 220, 0.5, fontBold, 14, theme.faint)
	size := r.fitSize(dc, value, fontBold, 24, 18, 112)
	r.text(dc, value, cx, 250, 0.5, fontBold, size, theme.text)
}

func (r *Renderer) drawForecast(dc *gg.Context, w model.Weather) {
	hourCenters := []float64{90, 212, 334}
	for i := 0; i < 3; i++ {
		if i >= len(w.Hours) {
			break
		}
		h := w.Hours[i]
		r.miniCard(dc, hourCenters[i], 312, h.Time.In(r.loc).Format("15:04"), h.Code, func(cx, y float64) {
			r.textMid(dc, roundTemp(h.TempC), cx, y, 0.5, fontBold, 24, theme.text)
		})
	}

	dayCenters := []float64{466, 588, 710}
	for i := 0; i < 3; i++ {
		if i >= len(w.Days) {
			break
		}
		d := w.Days[i]
		r.miniCard(dc, dayCenters[i], 312, ruWeekdayShort(d.Date), d.Code, func(cx, y float64) {
			r.drawHiLo(dc, cx, y, roundTemp(d.MaxC), roundTemp(d.MinC))
		})
	}
}

// miniCard draws a small forecast cell: a label, an icon, and a value drawn by
// the supplied callback (a single temperature for hours, a hi/lo for days).
func (r *Renderer) miniCard(dc *gg.Context, cx, top float64, label string, code int, value func(cx, y float64)) {
	r.textMid(dc, label, cx, top+17, 0.5, fontBold, 18, theme.muted)
	drawWeatherIcon(dc, cx, top+52, 42, code)
	value(cx, top+90)
}

// drawHiLo draws "max / min" centred on cx with the high temperature bright and
// the low dimmed, so the glance value (the high) dominates.
func (r *Renderer) drawHiLo(dc *gg.Context, cx, y float64, hi, lo string) {
	const sep = " / "
	wHi := r.measure(dc, hi, fontBold, 22)
	wSep := r.measure(dc, sep, fontBold, 22)
	wLo := r.measure(dc, lo, fontBold, 22)
	x := cx - (wHi+wSep+wLo)/2
	r.textMid(dc, hi, x, y, 0, fontBold, 22, theme.text)
	r.textMid(dc, sep, x+wHi, y, 0, fontBold, 22, theme.faint)
	r.textMid(dc, lo, x+wHi+wSep, y, 0, fontBold, 22, theme.muted)
}
