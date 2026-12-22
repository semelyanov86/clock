package render

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/fogleman/gg"
	"github.com/semelyanov86/clock/internal/model"
)

// fillPanel draws a rounded panel: a soft top-to-bottom gradient (raised look),
// a 1px inner top highlight, and a hairline border.
func fillPanel(dc *gg.Context, x, y, w, h, radius float64) {
	grad := gg.NewLinearGradient(x, y, x, y+h)
	grad.AddColorStop(0, parseHex(theme.panelTop))
	grad.AddColorStop(1, parseHex(theme.panelBottom))
	dc.SetFillStyle(grad)
	dc.DrawRoundedRectangle(x, y, w, h, radius)
	dc.Fill()

	// Inner top highlight: a faint bright line just inside the top edge.
	dc.SetColor(withAlpha(theme.highlight, 0.5))
	dc.SetLineWidth(1)
	dc.DrawLine(x+radius, y+1, x+w-radius, y+1)
	dc.Stroke()

	dc.SetHexColor(theme.stroke)
	dc.SetLineWidth(1.5)
	dc.DrawRoundedRectangle(x, y, w, h, radius)
	dc.Stroke()
}

// edgeBarW and edgeGlowW are the accent bar down a focal card's left edge and
// the soft wash of its colour that fades out to the right of it.
const (
	edgeBarW  = 6
	edgeGlowW = 170
)

// fillPanelEdge draws a panel with a vertical accent bar down its left edge,
// used to make a card the focal point of its page (balance, Brent, …). The
// bar and a faint wash of its colour are clipped to the panel's rounded
// outline, so the bar follows the corners instead of standing out past them.
func fillPanelEdge(dc *gg.Context, x, y, w, h, radius float64, edgeHex string) {
	fillPanel(dc, x, y, w, h, radius)
	dc.DrawRoundedRectangle(x, y, w, h, radius)
	dc.Clip()
	defer dc.ResetClip() // gg's Pop keeps the mask, so the clip is reset explicitly

	glow := gg.NewLinearGradient(x, 0, x+edgeGlowW, 0)
	glow.AddColorStop(0, withAlpha(edgeHex, 0.16))
	glow.AddColorStop(1, withAlpha(edgeHex, 0))
	dc.SetFillStyle(glow)
	dc.DrawRectangle(x, y, edgeGlowW, h)
	dc.Fill()

	dc.SetHexColor(edgeHex)
	dc.DrawRectangle(x, y, edgeBarW, h)
	dc.Fill()
}

// chip draws a rounded status pill containing s, anchored horizontally by ax
// (0=left edge at x, 1=right edge at x, 0.5=centred on x) and vertically centred
// on yc. The dark tinted fill plus bright text reads cleanly from across a room.
func (r *Renderer) chip(dc *gg.Context, s string, x, yc, ax, size float64, fgHex string) {
	padX := size * 0.52
	h := size*1.62 + 2
	w := r.measure(dc, s, fontBold, size) + padX*2

	x0 := x
	switch ax {
	case 1:
		x0 = x - w
	case 0.5:
		x0 = x - w/2
	}
	y0 := yc - h/2
	rad := h / 2

	dc.SetHexColor(tintBg(fgHex))
	dc.DrawRoundedRectangle(x0, y0, w, h, rad)
	dc.Fill()
	dc.SetColor(withAlpha(fgHex, 0.45))
	dc.SetLineWidth(1.2)
	dc.DrawRoundedRectangle(x0, y0, w, h, rad)
	dc.Stroke()

	r.textMid(dc, s, x0+w/2, yc, 0.5, fontBold, size, fgHex)
}

// drawPercentageBar draws a rounded progress bar: a full-width track plus a
// gradient fill whose width is frac (0..1) of the track. The fill brightens
// left-to-right so it reads as energy/level rather than a flat block.
func drawPercentageBar(dc *gg.Context, x, y, w, h, frac float64, fillHex string) {
	switch {
	case frac < 0:
		frac = 0
	case frac > 1:
		frac = 1
	}
	radius := h / 2
	dc.SetHexColor(theme.strokeSoft)
	dc.DrawRoundedRectangle(x, y, w, h, radius)
	dc.Fill()
	dc.SetHexColor(theme.stroke)
	dc.SetLineWidth(1)
	dc.DrawRoundedRectangle(x, y, w, h, radius)
	dc.Stroke()

	fw := w * frac
	if fw <= 0 {
		return
	}
	if fw < h { // keep the rounded cap drawable for tiny fractions
		fw = h
	}
	grad := gg.NewLinearGradient(x, y, x+fw, y)
	grad.AddColorStop(0, parseHex(mixHex(fillHex, "#000000", 0.28)))
	grad.AddColorStop(1, parseHex(fillHex))
	dc.SetFillStyle(grad)
	dc.DrawRoundedRectangle(x, y, fw, h, radius)
	dc.Fill()
}

// usageColor grades a utilization fraction: green when low, amber when
// elevated, red when high.
func usageColor(frac float64) string {
	switch {
	case frac >= 0.85:
		return theme.down
	case frac >= 0.6:
		return theme.accent2
	default:
		return theme.up
	}
}

func formatWind(kmh float64) string {
	if kmh < 0 {
		return "—"
	}
	return strconv.Itoa(int(math.Round(kmh))) + " км/ч"
}

// humanizeUntil renders a short Russian "resets in …" string for a future
// instant relative to now. It returns "" when reset is unknown (zero). Partial
// minutes round up, so exactly 5 minutes reads "5м" and 4m01s also "5м".
func humanizeUntil(now, reset time.Time) string {
	if reset.IsZero() {
		return ""
	}
	d := reset.Sub(now)
	if d <= 0 {
		return "сброс скоро"
	}
	if d >= 24*time.Hour {
		days := int(d / (24 * time.Hour))
		hrs := int((d % (24 * time.Hour)) / time.Hour)
		return fmt.Sprintf("сброс через %dд %dч", days, hrs)
	}
	mins := int((d + time.Minute - 1) / time.Minute)
	if mins >= 60 {
		return fmt.Sprintf("сброс через %dч %02dм", mins/60, mins%60)
	}
	return fmt.Sprintf("сброс через %dм", mins)
}

// text draws s anchored horizontally by ax (0=left, 0.5=center, 1=right) and
// vertically centred on y.
func (r *Renderer) text(dc *gg.Context, s string, x, y, ax float64, kind fontKind, size float64, hex string) {
	dc.SetFontFace(r.fonts.face(kind, size))
	dc.SetHexColor(hex)
	dc.DrawStringAnchored(s, x, y, ax, 0.5)
}

// textMid draws s like text but with its capitals centred on y. text centres
// the font's whole line box, which leaves capitals and digits about a fifth of
// the size below y; textMid is for text that must line up with a drawn shape
// (a bar, a dot, a pill).
func (r *Renderer) textMid(dc *gg.Context, s string, x, y, ax float64, kind fontKind, size float64, hex string) {
	r.text(dc, s, x, y-r.capOffset(kind, size), ax, kind, size, hex)
}

// capOffset is how far below y the text helper puts the middle of the
// capitals: half the line box (gg's anchor) less half the cap height.
func (r *Renderer) capOffset(kind fontKind, size float64) float64 {
	m := r.fonts.face(kind, size).Metrics()
	capH := float64(m.CapHeight) / 64
	if capH <= 0 {
		capH = 0.73 * size // DejaVu's cap height, should a face not report one
	}
	return float64(m.Height)/64/2 - capH/2
}

// measure returns the rendered width of s for the given font and size.
func (r *Renderer) measure(dc *gg.Context, s string, kind fontKind, size float64) float64 {
	dc.SetFontFace(r.fonts.face(kind, size))
	w, _ := dc.MeasureString(s)
	return w
}

// fitSize shrinks size (down to min) until s fits within maxW, so a value never
// gets clipped regardless of locale wording. It prefers shrinking over the
// ellipsis truncation of fit, keeping the whole value readable.
func (r *Renderer) fitSize(dc *gg.Context, s string, kind fontKind, size, min, maxW float64) float64 {
	for size > min && r.measure(dc, s, kind, size) > maxW {
		size--
	}
	return size
}

// maxFitRunes caps the text fit and drawParagraph look at. The widest slot is
// 760px and the smallest font 14px, so no visible line holds more; the cap
// keeps an oversized external field (a name, a headline) from costing time.
const maxFitRunes = 256

// clipRunes returns at most n runes of s.
func clipRunes(s string, n int) string {
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// fit truncates s with an ellipsis so it fits within maxW. It binary-searches
// the longest rune prefix that fits, so its cost grows with log(len(s)).
func (r *Renderer) fit(dc *gg.Context, s string, kind fontKind, size, maxW float64) string {
	const ell = "…"
	clipped := clipRunes(s, maxFitRunes)
	if clipped == s && r.measure(dc, s, kind, size) <= maxW {
		return s
	}
	cuts := make([]int, 0, utf8.RuneCountInString(clipped)) // byte offsets of rune ends
	for pos, ch := range clipped {
		cuts = append(cuts, pos+utf8.RuneLen(ch))
	}
	candidate := func(i int) string { return strings.TrimRight(clipped[:cuts[i]], " ") + ell }
	best := ""
	lo, hi := 0, len(cuts)-1
	for lo <= hi {
		mid := (lo + hi) / 2
		if c := candidate(mid); r.measure(dc, c, kind, size) <= maxW {
			best, lo = c, mid+1
		} else {
			hi = mid - 1
		}
	}
	if best == "" || best == ell {
		return ell
	}
	return best
}

// humanNumber formats v with space-grouped thousands and the given decimals.
func humanNumber(v float64, decimals int) string {
	neg := v < 0
	if neg {
		v = -v
	}
	s := strconv.FormatFloat(v, 'f', decimals, 64)
	intPart, frac := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, frac = s[:i], s[i:]
	}
	var b strings.Builder
	n := len(intPart)
	for i, ch := range intPart {
		if i > 0 && (n-i)%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(ch)
	}
	out := b.String() + frac
	if neg {
		out = "−" + out
	}
	return out
}

// formatMoney prefixes the symbol for major currencies and suffixes others;
// a minus goes before either ("−€210.40").
func formatMoney(v float64, currency string, decimals int) string {
	num := humanNumber(v, decimals)
	switch currency {
	case "€", "$", "¥", "£":
		if abs, negative := strings.CutPrefix(num, "−"); negative {
			return "−" + currency + abs
		}
		return currency + num
	case "":
		return num
	default:
		return num + " " + currency
	}
}

// formatPct renders the day percentage with an explicit sign. A move too small
// to survive the rounding is printed unsigned, so a −0.0007% tick reads as
// "0.00%" instead of a fall the digits do not back up.
func formatPct(d model.Delta) string {
	v := d.Pct
	sign := "+"
	if v < 0 {
		sign = "−"
		v = -v
	}
	num := strconv.FormatFloat(v, 'f', 2, 64)
	if num == "0.00" {
		return num + "%"
	}
	return sign + num + "%"
}

// formatSignedAbs renders an absolute change with an explicit sign and symbol,
// or a dash when the source did not report one.
func formatSignedAbs(d model.Delta, currency string, decimals int) string {
	if d.AbsMissing {
		return "—"
	}
	sign := "+"
	v := d.Abs
	if v < 0 {
		sign = "−"
		v = -v
	}
	return sign + formatMoney(v, currency, decimals)
}

// deltaChip labels a change: arrow and percentage; the absolute change when
// only that was reported; a dash when nothing was — never a made-up 0.00%.
func deltaChip(d model.Delta, currency string) string {
	switch {
	case !d.Known():
		return "• —"
	case d.PctMissing:
		return deltaArrow(d) + " " + formatSignedAbs(d, currency, 2)
	default:
		return deltaArrow(d) + " " + formatPct(d)
	}
}

func deltaColor(d model.Delta) string {
	switch d.Direction() {
	case model.Up:
		return theme.up
	case model.Down:
		return theme.down
	default:
		return theme.flat
	}
}

func deltaArrow(d model.Delta) string {
	switch d.Direction() {
	case model.Up:
		return "▲"
	case model.Down:
		return "▼"
	default:
		return "•"
	}
}
