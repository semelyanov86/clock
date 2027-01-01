// Package render draws the 800×1280 dashboard background as a JPEG. It draws
// everything except the live clock, which the device overlays as a native layer
// (see NativeClockSlot). A frame counter drives page rotation and the cycling
// of news and quotes.
package render

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// bodyPage names one page of the rotation.
type bodyPage int

const (
	bodyPortfolio bodyPage = iota
	bodyMarkets
	bodyFinances
	bodyInfo
	bodyAILimits
	bodyPhoto
)

// bodyPages lists the pages snap rotates through, in order. Portfolio, markets
// and info are always there; the opt-in pages join once they have data to show
// — the finances after the markets, the AI limits and the photo at the end.
func bodyPages(snap model.Snapshot) []bodyPage {
	pages := []bodyPage{bodyPortfolio, bodyMarkets}
	if snap.Finances.Available() {
		pages = append(pages, bodyFinances)
	}
	pages = append(pages, bodyInfo)
	if hasUsage(snap) {
		pages = append(pages, bodyAILimits)
	}
	if snap.Photo.Available() {
		pages = append(pages, bodyPhoto)
	}
	return pages
}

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

// maxDataAge is how old a data block may be before it is hidden (see
// model.MaxDataAge; the store applies the same limit to news and AI usage).
const maxDataAge = model.MaxDataAge

// Renderer draws dashboard frames. It is safe for sequential use by the frame
// loop (faces and the static background are cached internally).
type Renderer struct {
	loc   *time.Location
	fonts *fontSet

	// bg is the static backdrop (gradient, glow, vignette), drawn once: it is
	// the same on every frame and was most of the per-frame allocations.
	bgOnce sync.Once
	bg     *image.RGBA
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

// Frame is one rendered screen.
type Frame struct {
	// JPEG is the complete 800×1280 picture.
	JPEG []byte
	// Photo marks the photo page, which has a display time of its own.
	Photo bool
	// Clip, on a photo page that shows a video, is the animated WebP to play
	// over the JPEG in ClipBox. Without it the JPEG shows a still of the video.
	Clip    []byte
	ClipBox image.Rectangle
}

// Render draws one frame. frame advances every push; it selects the page and
// cycles news/quote items.
func (r *Renderer) Render(snap model.Snapshot, frame int) (Frame, error) {
	pages := bodyPages(snap)
	page, turn := rotation(frame, len(pages))
	if pages[page] == bodyPhoto {
		return r.photoFrame(snap)
	}

	dc := gg.NewContextForRGBA(r.background())
	body := bodyArea(r.drawHeader(dc, snap))
	switch pages[page] {
	case bodyPortfolio:
		r.pagePortfolio(dc, snap, body)
	case bodyMarkets:
		r.pageMarkets(dc, snap, body)
	case bodyFinances:
		r.pageFinances(dc, snap, body)
	case bodyInfo:
		r.pageInfo(dc, snap, turn, body)
	case bodyAILimits:
		r.pageAILimits(dc, snap, body)
	}

	r.drawFooter(dc, snap, page, len(pages))
	jpeg, err := encodeJPEG(dc.Image(), targetJPEGBytes)
	return Frame{JPEG: jpeg}, err
}

// bodyArea is the page area under a header that ends at headerBottom.
func bodyArea(headerBottom float64) rect {
	return rect{x: 20, y: headerBottom + 14, w: CanvasW - 40, h: CanvasH - 20 - (headerBottom + 14) - 44}
}

// rotation maps a frame counter to the page shown and the number of completed
// rotations. News and quotes advance once per turn, so every item gets its
// time on the info page (indexing them by frame only ever showed the items
// congruent to the info page's slot).
func rotation(frame, pageCount int) (page, turn int) {
	return cycleIndex(frame, pageCount), floorDiv(frame, pageCount)
}

// floorDiv divides rounding towards negative infinity, so negative frame
// counters keep rotating in step.
func floorDiv(a, b int) int {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}

// background returns a fresh copy of the static backdrop to draw a frame on.
func (r *Renderer) background() *image.RGBA {
	r.bgOnce.Do(func() {
		dc := gg.NewContext(CanvasW, CanvasH)
		r.drawBackground(dc)
		r.bg = imageRGBA(dc.Image())
	})
	img := image.NewRGBA(r.bg.Rect)
	copy(img.Pix, r.bg.Pix)
	return img
}

// imageRGBA returns img as *image.RGBA (what gg contexts are backed by).
func imageRGBA(img image.Image) *image.RGBA {
	if rgba, ok := img.(*image.RGBA); ok {
		return rgba
	}
	out := image.NewRGBA(img.Bounds())
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out
}

// fresh reports whether a data block can be shown: it was fetched at least
// once and is not older than maxDataAge at frame time.
func fresh(f model.Freshness, now time.Time) bool {
	return f.Available() && now.Sub(f.Updated) <= maxDataAge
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
	// The time the frame was drawn, not of any data: each block flags its own
	// staleness.
	r.text(dc, "кадр "+snap.Generated.In(r.loc).Format("15:04:05"), CanvasW-30, y, 1, fontRegular, 18, theme.faint)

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
// budget target (see targetJPEGBytes). If no quality step reaches the budget
// it falls back to the smallest encoding that still fits the hard device limit,
// erroring only when even the lowest quality overflows that. Two buffers take
// turns, so no candidate is copied.
func encodeJPEG(img image.Image, target int) ([]byte, error) {
	cur := bytes.NewBuffer(make([]byte, 0, target+target/4))
	var best *bytes.Buffer // smallest encoding seen that fits the hard limit
	for _, q := range []int{92, 88, 82, 75, 68, 60} {
		cur.Reset()
		if err := jpeg.Encode(cur, img, &jpeg.Options{Quality: q}); err != nil {
			return nil, fmt.Errorf("encode jpeg: %w", err)
		}
		if cur.Len() <= target {
			return cur.Bytes(), nil
		}
		if cur.Len() <= maxJPEGBytes {
			// Lower quality only shrinks the output: keep this one and encode the
			// next step into the previous best's buffer.
			spare := best
			best = cur
			if spare == nil {
				spare = bytes.NewBuffer(make([]byte, 0, cur.Cap()))
			}
			cur = spare
		}
	}
	if best != nil {
		return best.Bytes(), nil
	}
	return nil, fmt.Errorf("rendered frame exceeds %d bytes even at low quality (%d)", maxJPEGBytes, cur.Len())
}

// parseHex parses a "#RRGGBB" theme colour. The palette is a set of constants
// (see TestThemeColoursParse), so an invalid value is a programming error; it
// draws opaque black rather than stopping the frame.
func parseHex(s string) color.NRGBA {
	s = strings.TrimPrefix(s, "#")
	v, err := strconv.ParseUint(s, 16, 32)
	if len(s) != 6 || err != nil {
		return color.NRGBA{A: 255}
	}
	return color.NRGBA{R: uint8(v >> 16), G: uint8(v >> 8), B: uint8(v), A: 255}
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
