package render

import (
	"image/color"
	"math"
	"testing"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

func TestPeriodChange(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		values []float64
		want   model.Delta
		ok     bool
	}{
		{"rise", []float64{100, 90, 110}, model.Delta{Abs: 10, Pct: 10}, true},
		{"fall", []float64{50, 40}, model.Delta{Abs: -10, Pct: -20}, true},
		{"flat", []float64{7, 7}, model.Delta{}, true},
		{"one point", []float64{7}, model.Delta{}, false},
		{"no points", nil, model.Delta{}, false},
		{"non-positive start", []float64{0, 5}, model.Delta{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := periodChange(tt.values)
			if ok != tt.ok || math.Abs(got.Abs-tt.want.Abs) > 1e-9 || math.Abs(got.Pct-tt.want.Pct) > 1e-9 {
				t.Errorf("periodChange(%v) = %+v, %v; want %+v, %v", tt.values, got, ok, tt.want, tt.ok)
			}
		})
	}
}

// TestPriceChartStaysInItsArea draws charts of every awkward shape and checks
// that no ink lands outside the plot rectangle (the line, its dot and ring
// included) and that degenerate input draws nothing.
func TestPriceChartStaysInItsArea(t *testing.T) {
	t.Parallel()
	area := rect{x: 40, y: 30, w: 200, h: 80}
	tests := []struct {
		name   string
		values []float64
		inked  bool
	}{
		{"trend", []float64{1, 3, 2, 5, 4}, true},
		{"flat", []float64{7, 7, 7}, true},
		{"two points", []float64{1, 2}, true},
		{"spike at the end", []float64{1, 1, 1, 100}, true},
		{"one point", []float64{1}, false},
		{"empty", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dc := gg.NewContext(300, 150)
			drawPriceChart(dc, area, tt.values, theme.accent)
			img := dc.Image()
			inked := false
			for y := range 150 {
				for x := range 300 {
					if _, _, _, a := img.At(x, y).RGBA(); a == 0 {
						continue
					}
					inked = true
					// Anti-aliasing may bleed a pixel past the geometry.
					if float64(x) < area.x-2 || float64(x) > area.x+area.w+2 || float64(y) < area.y-2 || float64(y) > area.y+area.h+2 {
						t.Fatalf("ink at (%d,%d) outside %+v", x, y, area)
					}
				}
			}
			if inked != tt.inked {
				t.Errorf("inked = %v, want %v", inked, tt.inked)
			}
		})
	}
	// A zero-sized area draws nothing and does not panic.
	drawPriceChart(gg.NewContext(10, 10), rect{}, []float64{1, 2}, theme.accent)
}

// TestFillPanelEdgeResetsClip: the accent bar is clipped to the panel, and the
// clip is gone afterwards, so later drawing anywhere on the frame is kept.
func TestFillPanelEdgeResetsClip(t *testing.T) {
	t.Parallel()
	dc := gg.NewContext(400, 200)
	fillPanelEdge(dc, 20, 20, 200, 100, 18, theme.up)

	// The bar does not reach past the rounded top-left corner.
	if _, _, _, a := dc.Image().At(21, 21).RGBA(); a != 0 {
		t.Errorf("corner pixel painted (alpha %d): the bar stands out of the rounded panel", a)
	}
	// Mid-height, the left edge carries the bar colour.
	if got := dc.Image().At(22, 70); !near(got, parseHex(theme.up)) {
		t.Errorf("edge pixel = %v, want the accent %s", got, theme.up)
	}

	dc.SetHexColor("#FFFFFF")
	dc.DrawRectangle(300, 150, 10, 10)
	dc.Fill()
	if _, _, _, a := dc.Image().At(305, 155).RGBA(); a == 0 {
		t.Error("drawing after fillPanelEdge was clipped away")
	}
}

func near(c color.Color, want color.NRGBA) bool {
	n := color.NRGBAModel.Convert(c).(color.NRGBA)
	d := func(a, b uint8) int { return int(math.Abs(float64(a) - float64(b))) }
	return d(n.R, want.R) < 12 && d(n.G, want.G) < 12 && d(n.B, want.B) < 12
}

// TestTextMidCentresCapitals pins the cap-centring offset: positive (gg's
// anchor sits above the capitals' middle) and well under half the size.
func TestTextMidCentresCapitals(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	for _, size := range []float64{14, 20, 30, 58} {
		off := r.capOffset(fontBold, size)
		if off <= 0 || off >= size/2 {
			t.Errorf("capOffset(%v) = %v, want within (0, %v)", size, off, size/2)
		}
	}

	// Rendered: the ink of "H" is centred on y within a pixel.
	dc := gg.NewContext(120, 120)
	r.textMid(dc, "H", 10, 60, 0, fontBold, 40, "#FFFFFF")
	top, bottom := -1, -1
	for y := range 120 {
		for x := range 120 {
			if _, _, _, a := dc.Image().At(x, y).RGBA(); a > 0x8000 {
				if top < 0 {
					top = y
				}
				bottom = y
				break
			}
		}
	}
	if mid := float64(top+bottom) / 2; math.Abs(mid-60) > 1.5 {
		t.Errorf("capitals span %d..%d (middle %.1f), want centred on 60", top, bottom, mid)
	}
}
