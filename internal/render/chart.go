package render

import (
	"math"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// Chart marks, after the data-viz mark specs, thickened a little for a screen
// read across a room: a 2.5px line over a faint wash of its colour, a dashed
// reference line at the period's opening value, and a ringed dot on the latest
// point.
const (
	chartLineW   = 2.5
	chartWashTop = 0.20 // wash opacity under the line, fading to 0 at the base
	chartDotR    = 5
	chartRingW   = 2.5
	chartRefW    = 1.5
	// chartPadFrac keeps the extremes off the plot's top and bottom edges.
	chartPadFrac = 0.10
)

// drawPriceChart plots values (oldest first) across area: no axes — the card
// around it carries the price and the period change. Fewer than two values
// draw nothing.
func drawPriceChart(dc *gg.Context, area rect, values []float64, lineHex string) {
	n := len(values)
	if n < 2 || area.w <= 0 || area.h <= 0 {
		return
	}
	lo, hi := values[0], values[0]
	for _, v := range values {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	pad := (hi - lo) * chartPadFrac
	if pad == 0 {
		pad = math.Max(math.Abs(hi)*0.01, 1) // a flat series sits mid-height
	}
	lo, hi = lo-pad, hi+pad
	// The end dot and its ring must fit inside the plot on the right.
	plotW := area.w - (chartDotR + chartRingW)
	px := func(i int) float64 { return area.x + plotW*float64(i)/float64(n-1) }
	py := func(v float64) float64 { return area.y + area.h*(hi-v)/(hi-lo) }
	base := area.y + area.h

	// Wash under the line.
	wash := gg.NewLinearGradient(0, area.y, 0, base)
	wash.AddColorStop(0, withAlpha(lineHex, chartWashTop))
	wash.AddColorStop(1, withAlpha(lineHex, 0))
	dc.MoveTo(px(0), base)
	for i, v := range values {
		dc.LineTo(px(i), py(v))
	}
	dc.LineTo(px(n-1), base)
	dc.ClosePath()
	dc.SetFillStyle(wash)
	dc.Fill()

	// Reference line at the opening value: above it the period is up.
	refY := py(values[0])
	dc.SetDash(6, 4)
	dc.SetLineWidth(chartRefW)
	dc.SetColor(withAlpha(theme.muted, 0.55))
	dc.DrawLine(area.x, refY, area.x+plotW, refY)
	dc.Stroke()
	dc.SetDash()

	// The line itself.
	dc.SetLineCapRound()
	dc.SetLineJoinRound()
	dc.SetLineWidth(chartLineW)
	dc.SetHexColor(lineHex)
	dc.MoveTo(px(0), py(values[0]))
	for i := 1; i < n; i++ {
		dc.LineTo(px(i), py(values[i]))
	}
	dc.Stroke()

	// Latest point: a dot ringed in the panel colour so it reads over the line.
	ex, ey := px(n-1), py(values[n-1])
	dc.SetHexColor(theme.panelBottom)
	dc.DrawCircle(ex, ey, chartDotR+chartRingW)
	dc.Fill()
	dc.SetHexColor(lineHex)
	dc.DrawCircle(ex, ey, chartDotR)
	dc.Fill()
}

// periodChange is the move from a chart's first point to its last, or false
// when there is no chart to measure.
func periodChange(values []float64) (model.Delta, bool) {
	if len(values) < 2 || values[0] <= 0 {
		return model.Delta{}, false
	}
	first, last := values[0], values[len(values)-1]
	return model.Delta{Abs: last - first, Pct: (last/first - 1) * 100}, true
}

// chartPeriodLabel names the span the charts cover (see app.chartMonths).
const chartPeriodLabel = "за месяц"

// drawPeriodChange writes the chart's period move at x: a muted caption, then
// the arrow and percentage in the direction colour. ax 1 ends the text at x,
// ax 0 starts it there.
func (r *Renderer) drawPeriodChange(dc *gg.Context, x, yc, ax float64, values []float64) {
	d, ok := periodChange(values)
	if !ok {
		return
	}
	val := deltaArrow(d) + " " + formatPct(d)
	valW := r.measure(dc, val, fontBold, 18)
	capW := r.measure(dc, chartPeriodLabel, fontRegular, 15)
	start := x
	if ax == 1 {
		start = x - valW - 10 - capW
	}
	r.textMid(dc, chartPeriodLabel, start, yc, 0, fontRegular, 15, theme.faint)
	r.textMid(dc, val, start+capW+10, yc, 0, fontBold, 18, deltaColor(d))
}
