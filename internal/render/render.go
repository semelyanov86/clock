// Package render draws the 800×1280 dashboard background as a JPEG. It draws
// everything except the live clock, which the device overlays as a native layer
// (see NativeClockSlot). A frame counter drives page rotation and the cycling
// of news and quotes.
package render

import (
	"bytes"
	"fmt"
	"image/color"
	"image/jpeg"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// numPages is the number of base rotating body pages. The optional AI-usage
// page is appended at render time when either provider has data.
const numPages = 3

// maxJPEGBytes is the device's hard limit for a dial background.
const maxJPEGBytes = 500 * 1024

// targetJPEGBytes is a soft reliability budget below the hard limit. The Times
// Frame accepts small background uploads far more reliably than large ones:
// live per-page failure rates rose sharply with image size (heavier portfolio
// and markets pages near ~150 KB were rejected ~50% of the time, while ~128 KB
// pages never failed). Encoding down to this budget keeps every page in the
// reliable range; the quality drop is imperceptible on the flat dashboard UI.
const targetJPEGBytes = 110 * 1024

// rect is a drawing area in canvas coordinates.
type rect struct {
	x, y, w, h float64
}

// Renderer draws dashboard frames. It is safe for sequential use by the frame
// loop (faces are cached internally).
type Renderer struct {
	loc   *time.Location
	fonts *fontSet
}

// New creates a renderer. tz is the timezone used to render the date and
// footer timestamp (the clock itself is the device's native layer).
func New(tz string) (*Renderer, error) {
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", tz, err)
	}
	fonts, err := loadFonts()
	if err != nil {
		return nil, err
	}
	return &Renderer{loc: loc, fonts: fonts}, nil
}

// Render draws one frame and returns it encoded as JPEG. frame advances every
// push; it selects the body page and cycles news/quote items.
func (r *Renderer) Render(snap model.Snapshot, frame int) ([]byte, error) {
	dc := gg.NewContext(CanvasW, CanvasH)
	r.drawBackground(dc)

	headerBottom := r.drawHeader(dc, snap, frame)

	body := rect{x: 20, y: headerBottom + 14, w: CanvasW - 40, h: CanvasH - 20 - (headerBottom + 14) - 44}

	// The base pages always rotate; the AI-usage page joins the rotation when at
	// least one provider has data (each usage widget is independently opt-in).
	pages := []func(rect){
		func(a rect) { r.pagePortfolio(dc, snap, a) },
		func(a rect) { r.pageMarkets(dc, snap, a) },
		func(a rect) { r.pageInfo(dc, snap, frame, a) },
	}
	if hasUsage(snap) {
		pages = append(pages, func(a rect) { r.pageAILimits(dc, snap, a) })
	}

	page := cycleIndex(frame, len(pages))
	pages[page](body)

	r.drawFooter(dc, snap, page, len(pages))
	return encodeJPEG(dc)
}

// hasUsage reports whether any AI provider has limits to show, which decides
// whether the AI-limits page joins the rotation.
func hasUsage(snap model.Snapshot) bool {
	return snap.Claude.Available() || snap.Codex.Available() || snap.Antigravity.Available()
}

func (r *Renderer) drawBackground(dc *gg.Context) {
	// Base vertical gradient: a touch of light at the top fading to near-black
	// at the bottom for depth.
	grad := gg.NewLinearGradient(0, 0, 0, CanvasH)
	grad.AddColorStop(0, parseHex(theme.bgTop))
	grad.AddColorStop(0.45, parseHex(theme.bgMid))
	grad.AddColorStop(1, parseHex(theme.bgBottom))
	dc.SetFillStyle(grad)
	dc.DrawRectangle(0, 0, CanvasW, CanvasH)
	dc.Fill()

	// Faint cyan glow behind the header gives the dashboard a "HUD" cast that
	// fades out before it reaches the content.
	glow := gg.NewRadialGradient(CanvasW*0.5, 120, 0, CanvasW*0.5, 120, 720)
	glow.AddColorStop(0, withAlpha(theme.glow, 0.55))
	glow.AddColorStop(1, withAlpha(theme.glow, 0))
	dc.SetFillStyle(glow)
	dc.DrawRectangle(0, 0, CanvasW, 520)
	dc.Fill()

	// Vignette: darken the bottom corners so the lower pages float.
	vig := gg.NewRadialGradient(CanvasW*0.5, CanvasH*0.78, CanvasW*0.35, CanvasW*0.5, CanvasH*0.78, CanvasH*0.78)
	vig.AddColorStop(0, withAlpha("#000000", 0))
	vig.AddColorStop(1, withAlpha("#000000", 0.45))
	dc.SetFillStyle(vig)
	dc.DrawRectangle(0, 0, CanvasW, CanvasH)
	dc.Fill()
}

func (r *Renderer) drawFooter(dc *gg.Context, snap model.Snapshot, page, pageCount int) {
	y := float64(CanvasH - 26)
	r.text(dc, "обновлено "+snap.Generated.In(r.loc).Format("15:04:05"), CanvasW-30, y, 1, fontRegular, 18, theme.faint)

	// Page indicator: the active page is an elongated accent capsule, the rest
	// are dim dots — instantly readable which page is showing.
	x := 32.0
	for i := 0; i < pageCount; i++ {
		if i == page {
			dc.SetHexColor(theme.accent)
			dc.DrawRoundedRectangle(x-2, y-4, 22, 8, 4)
			dc.Fill()
			x += 30
			continue
		}
		dc.SetHexColor(theme.stroke)
		dc.DrawCircle(x+3, y, 4)
		dc.Fill()
		x += 18
	}
}

// encodeJPEG encodes the frame at the highest quality that fits the soft
// reliability budget (targetJPEGBytes). If no quality step reaches the budget
// it falls back to the smallest encoding that still fits the hard device limit,
// erroring only when even the lowest quality overflows that.
func encodeJPEG(dc *gg.Context) ([]byte, error) {
	img := dc.Image()
	var buf bytes.Buffer
	var underMax []byte // smallest encoding seen that fits the hard limit
	for _, q := range []int{92, 88, 82, 75, 68, 60} {
		buf.Reset()
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if buf.Len() <= targetJPEGBytes {
			return bytes.Clone(buf.Bytes()), nil
		}
		if buf.Len() <= maxJPEGBytes {
			underMax = bytes.Clone(buf.Bytes())
		}
	}
	if underMax != nil {
		return underMax, nil
	}
	return nil, fmt.Errorf("rendered frame exceeds %d bytes even at low quality (%d)", maxJPEGBytes, buf.Len())
}

func parseHex(s string) color.NRGBA {
	s = strings.TrimPrefix(s, "#")
	if len(s) != 6 {
		return color.NRGBA{A: 255}
	}
	r, _ := strconv.ParseUint(s[0:2], 16, 8)
	g, _ := strconv.ParseUint(s[2:4], 16, 8)
	b, _ := strconv.ParseUint(s[4:6], 16, 8)
	return color.NRGBA{R: uint8(r), G: uint8(g), B: uint8(b), A: 255}
}

// mixHex linearly blends a toward b by t (0..1) and returns the result as a
// "#RRGGBB" string, so it can be fed back into the same hex-based draw helpers.
func mixHex(a, b string, t float64) string {
	switch {
	case t <= 0:
		return a
	case t >= 1:
		return b
	}
	ca, cb := parseHex(a), parseHex(b)
	mix := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t + 0.5) }
	return fmt.Sprintf("#%02X%02X%02X", mix(ca.R, cb.R), mix(ca.G, cb.G), mix(ca.B, cb.B))
}

// tintBg returns a dark, desaturated wash of a status colour, suitable as the
// fill behind a status chip so the bright foreground text stays legible.
func tintBg(statusHex string) string {
	return mixHex("#0E1420", statusHex, 0.22)
}

// withAlpha returns the colour at the given alpha (0..1), used for soft overlays
// like the background vignette and the decorative quote mark.
func withAlpha(hex string, a float64) color.NRGBA {
	c := parseHex(hex)
	c.A = uint8(a*255 + 0.5)
	return c
}

func roundTemp(c float64) string {
	return strconv.Itoa(int(math.Round(c))) + "°"
}

// cycleIndex maps a frame counter to a valid index in [0, n) for rotation.
func cycleIndex(frame, n int) int {
	if n <= 0 {
		return 0
	}
	return ((frame % n) + n) % n
}
