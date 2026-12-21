package render

import (
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// sectionTitle draws a page heading: a vertical accent tab, the title, and a
// hairline rule (accent-tipped) spanning the page width. Returns the y below it.
func (r *Renderer) sectionTitle(dc *gg.Context, area rect, title string) float64 {
	dc.SetHexColor(theme.accent)
	dc.DrawRoundedRectangle(area.x, area.y-4, 7, 32, 3)
	dc.Fill()

	r.text(dc, title, area.x+22, area.y+13, 0, fontBold, 30, theme.text)

	ry := area.y + 40
	dc.SetHexColor(theme.strokeSoft)
	dc.DrawRectangle(area.x, ry, area.w, 2)
	dc.Fill()
	dc.SetHexColor(theme.accent)
	dc.DrawRectangle(area.x, ry, 150, 2)
	dc.Fill()
	return area.y + 60
}

// drawParagraph word-wraps s within maxW and returns the baseline below the
// last drawn line. Text beyond maxLines is cut, with an ellipsis on the last
// line so the reader can tell.
func (r *Renderer) drawParagraph(dc *gg.Context, s, hex string, x, topY, maxW, lineH float64, kind fontKind, size float64, maxLines int) float64 {
	lines := r.wrap(dc, s, kind, size, maxW)
	if len(lines) > maxLines {
		lines = lines[:maxLines]
		lines[maxLines-1] = r.fit(dc, lines[maxLines-1]+" …", kind, size, maxW)
	}
	dc.SetFontFace(r.fonts.face(kind, size))
	dc.SetHexColor(hex)
	base := topY + size*0.9
	for _, ln := range lines {
		dc.DrawString(ln, x, base)
		base += lineH
	}
	return base
}

// wrap word-wraps s (capped like fit) for the given font.
func (r *Renderer) wrap(dc *gg.Context, s string, kind fontKind, size, maxW float64) []string {
	dc.SetFontFace(r.fonts.face(kind, size))
	return dc.WordWrap(clipRunes(s, 4*maxFitRunes), maxW)
}

// staleChip marks a block whose last refresh failed or is overdue.
func (r *Renderer) staleChip(dc *gg.Context, x, yc, ax float64) {
	r.chip(dc, "УСТАРЕЛО", x, yc, ax, 14, theme.accent2)
}

// drawDeltaBlock draws a status chip (arrow + percentage) over the signed
// absolute change, right-aligned at xRight and centred on yc.
func (r *Renderer) drawDeltaBlock(dc *gg.Context, xRight, yc float64, d model.Delta, currency string) {
	col := deltaColor(d)
	r.chip(dc, deltaChip(d, currency), xRight, yc-16, 1, 30, col)
	r.text(dc, formatSignedAbs(d, currency, 2), xRight, yc+30, 1, fontRegular, 22, col)
}

func (r *Renderer) pagePortfolio(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "ПОРТФЕЛЬ")
	p := snap.Portfolio

	const totalH = 134
	if !fresh(p.Freshness, snap.Generated) {
		// Never fetched (or too old to trust): a placeholder, never a 0 balance.
		fillPanelEdge(dc, area.x, y, area.w, totalH, 18, theme.flat)
		r.text(dc, "ОБЩИЙ БАЛАНС", area.x+30, y+36, 0, fontBold, 20, theme.muted)
		r.text(dc, "—", area.x+30, y+94, 0, fontBold, 58, theme.muted)
		r.text(dc, "нет данных", area.x+area.w-26, y+76, 1, fontRegular, 24, theme.muted)
		return
	}

	edge := theme.flat
	if p.TotalDeltaKnown {
		edge = deltaColor(p.TotalDelta)
	}
	fillPanelEdge(dc, area.x, y, area.w, totalH, 18, edge)
	r.text(dc, "ОБЩИЙ БАЛАНС", area.x+30, y+36, 0, fontBold, 20, theme.muted)
	if p.Stale {
		r.staleChip(dc, area.x+30+r.measure(dc, "ОБЩИЙ БАЛАНС", fontBold, 20)+14, y+36, 0)
	}

	// Shrink the balance if needed so it never runs into the delta block on the
	// right (which can be wide for large day changes).
	blockW := 0.0
	if p.TotalDeltaKnown {
		blockW = math.Max(
			r.measure(dc, deltaChip(p.TotalDelta, p.TotalCurrency), fontBold, 30)+30*0.52*2,
			r.measure(dc, formatSignedAbs(p.TotalDelta, p.TotalCurrency, 2), fontRegular, 22),
		)
	}
	balance := formatMoney(p.TotalValue, p.TotalCurrency, 2)
	balSize := r.fitSize(dc, balance, fontBold, 58, 34, area.w-30-blockW-24)
	balHex := theme.text
	if p.Stale {
		balHex = theme.muted
	}
	r.text(dc, balance, area.x+30, y+94, 0, fontBold, balSize, balHex)
	if p.TotalDeltaKnown {
		r.drawDeltaBlock(dc, area.x+area.w-26, y+76, p.TotalDelta, p.TotalCurrency)
	}
	y += totalH + 16

	if len(p.Positions) == 0 {
		r.text(dc, "нет позиций", area.x+area.w/2, y+40, 0.5, fontRegular, 24, theme.muted)
		return
	}

	const rowH = 108
	maxRows := int((area.y + area.h - y) / rowH)
	for i, pos := range p.Positions {
		if i >= maxRows {
			break
		}
		ry := y + float64(i)*rowH
		ih := float64(rowH - 12)
		fillPanel(dc, area.x, ry, area.w, ih, 14)

		// Right column: price (top) over a delta chip, both right-aligned and
		// kept apart so the chip never rides up into the price.
		price := formatMoney(pos.Value, pos.Currency, 2)
		priceSize := r.fitSize(dc, price, fontMono, 28, 20, 320)
		r.text(dc, price, area.x+area.w-24, ry+34, 1, fontMono, priceSize, theme.text)
		r.chip(dc, deltaChip(pos.Delta, pos.Currency), area.x+area.w-24, ry+68, 1, 20, deltaColor(pos.Delta))

		// Left column: symbol over the holding name. The name is capped to the
		// width of the allocation meter below it so the two form one tidy block
		// instead of the name sprawling across the bar.
		r.text(dc, r.fit(dc, pos.Symbol, fontBold, 30, 330), area.x+24, ry+34, 0, fontBold, 30, theme.text)
		label := pos.Name
		if pos.Qty > 0 {
			label = strconv.FormatFloat(pos.Qty, 'f', -1, 64) + " × " + pos.Name
		}
		name := r.fit(dc, label, fontRegular, 20, 330)
		r.text(dc, name, area.x+24, ry+62, 0, fontRegular, 20, theme.muted)

		// Allocation meter: this holding's share of the total portfolio value —
		// a glanceable sense of weighting, drawn as an underline along the row.
		// Weights are computed in one currency by the source; without them (a
		// rate was missing) no meter is drawn rather than a mixed-currency guess.
		if pos.Weight > 0 {
			frac := math.Min(pos.Weight, 1)
			barY := ry + ih - 16
			barW := 330.0
			dc.SetColor(withAlpha(theme.stroke, 0.7))
			dc.DrawRoundedRectangle(area.x+24, barY, barW, 6, 3)
			dc.Fill()
			fw := math.Max(barW*frac, 6)
			dc.SetColor(withAlpha(theme.accent, 0.7))
			dc.DrawRoundedRectangle(area.x+24, barY, fw, 6, 3)
			dc.Fill()
			r.text(dc, strconv.Itoa(int(math.Round(frac*100)))+"%", area.x+24+barW+16, barY+3, 0, fontBold, 18, theme.muted)
		}
	}
}

func (r *Renderer) pageMarkets(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "РЫНКИ")

	// ETF 2×2 grid.
	const gap = 16
	tileW := (area.w - gap) / 2
	const etfH = 120
	for i, inst := range snap.ETFs {
		if i >= 4 {
			break
		}
		col := float64(i % 2)
		row := float64(i / 2)
		tx := area.x + col*(tileW+gap)
		ty := y + row*(etfH+gap)
		r.instrumentTile(dc, tx, ty, tileW, etfH, inst, "", snap.Generated)
	}
	y += 2*etfH + gap + gap

	// Brent: full-width tile with an amber commodity edge.
	const brentH = 108
	r.instrumentTile(dc, area.x, y, area.w, brentH, snap.Brent, theme.accent2, snap.Generated)
	y += brentH + gap

	// FX: three tiles. The heading names the ruble only when every pair is
	// quoted in it.
	r.text(dc, fxHeading(snap.FX), area.x+2, y+14, 0, fontBold, 20, theme.muted)
	y += 30
	fxW := (area.w - 2*gap) / 3
	fxH := area.y + area.h - y
	if fxH > 150 {
		fxH = 150
	}
	for i, fx := range snap.FX {
		if i >= 3 {
			break
		}
		tx := area.x + float64(i)*(fxW+gap)
		r.fxTile(dc, tx, y, fxW, fxH, fx, snap.Generated)
	}
}

// fxHeading titles the FX row.
func fxHeading(fx []model.Instrument) string {
	if len(fx) == 0 {
		return "КУРСЫ ВАЛЮТ"
	}
	for _, f := range fx {
		if f.Currency != "₽" {
			return "КУРСЫ ВАЛЮТ"
		}
	}
	return "КУРСЫ К РУБЛЮ"
}

// quoteValue draws a quote's price and its delta chip — or a stale marker in
// place of the chip, or a placeholder when there is no usable price. ax/y
// place the price; chipX/chipY/chipAx place the chip.
type quoteSpot struct {
	priceX, priceY, priceAx float64
	priceSize, priceMin     float64
	priceMaxW               float64
	chipX, chipY, chipAx    float64
	chipSize                float64
}

func (r *Renderer) quoteValue(dc *gg.Context, inst model.Instrument, now time.Time, s quoteSpot) {
	if !fresh(inst.Freshness, now) {
		r.text(dc, "нет данных", s.priceX, s.priceY, s.priceAx, fontRegular, 20, theme.muted)
		return
	}
	price := formatMoney(inst.Last, inst.Currency, 2)
	size := r.fitSize(dc, price, fontMono, s.priceSize, s.priceMin, s.priceMaxW)
	hex := theme.text
	if inst.Stale {
		hex = theme.muted
	}
	r.text(dc, price, s.priceX, s.priceY, s.priceAx, fontMono, size, hex)
	if inst.Stale {
		r.staleChip(dc, s.chipX, s.chipY, s.chipAx)
		return
	}
	r.chip(dc, deltaChip(inst.Delta, inst.Currency), s.chipX, s.chipY, s.chipAx, s.chipSize, deltaColor(inst.Delta))
}

// instrumentTile draws one quote card. A non-empty edgeHex adds a left accent
// bar (used to flag the commodity row).
func (r *Renderer) instrumentTile(dc *gg.Context, x, y, w, h float64, inst model.Instrument, edgeHex string, now time.Time) {
	pad := 18.0
	if edgeHex != "" {
		fillPanelEdge(dc, x, y, w, h, 16, edgeHex)
		pad = 24
	} else {
		fillPanel(dc, x, y, w, h, 16)
	}
	if inst.Symbol == "" {
		r.text(dc, "—", x+w/2, y+h/2, 0.5, fontRegular, 24, theme.muted)
		return
	}
	r.text(dc, r.fit(dc, inst.Symbol, fontBold, 26, w-2*pad), x+pad, y+32, 0, fontBold, 26, theme.accent)
	if inst.Name != "" {
		r.text(dc, r.fit(dc, inst.Name, fontRegular, 17, w-pad-16), x+pad, y+58, 0, fontRegular, 17, theme.muted)
	}

	// Price and delta chip share one baseline so the row reads as a single value;
	// the price shrinks to fit whatever room the chip leaves on a narrow tile.
	chip := deltaChip(inst.Delta, inst.Currency)
	chipSize := 21.0
	if inst.Stale {
		chip, chipSize = "УСТАРЕЛО", 14
	}
	chipW := r.measure(dc, chip, fontBold, chipSize) + chipSize*0.52*2
	valY := y + h - 28
	r.quoteValue(dc, inst, now, quoteSpot{
		priceX: x + pad, priceY: valY, priceSize: 32, priceMin: 22, priceMaxW: w - pad - 18 - chipW - 14,
		chipX: x + w - 18, chipY: valY, chipAx: 1, chipSize: 21,
	})
}

func (r *Renderer) fxTile(dc *gg.Context, x, y, w, h float64, fx model.Instrument, now time.Time) {
	fillPanel(dc, x, y, w, h, 16)
	if fx.Symbol == "" {
		r.text(dc, "—", x+w/2, y+h/2, 0.5, fontRegular, 24, theme.muted)
		return
	}
	r.text(dc, r.fit(dc, fx.Symbol, fontBold, 24, w-28), x+16, y+34, 0, fontBold, 24, theme.accent)
	if fx.Name != "" {
		r.text(dc, r.fit(dc, fx.Name, fontRegular, 18, w-28), x+16, y+60, 0, fontRegular, 18, theme.muted)
	}
	// Price over the delta chip, both anchored to the bottom with even padding so
	// the chip can never spill past the rounded panel edge.
	r.quoteValue(dc, fx, now, quoteSpot{
		priceX: x + 16, priceY: y + h - 60, priceSize: 26, priceMin: 18, priceMaxW: w - 28,
		chipX: x + 16, chipY: y + h - 28, chipSize: 19,
	})
}

// usageSlot is one rate-limit window shown in a provider panel.
type usageSlot struct {
	title  string
	window model.UsageWindow
}

// usageProvider is one provider panel on the AI-limits page: the brand name, an
// optional qualifier after it, the provider's freshness state, and the windows
// laid out left to right.
type usageProvider struct {
	name  string
	sub   string
	usage model.ProviderUsage
	slots []usageSlot
}

const (
	usagePanelGap     = 18
	usagePanelHeaderH = 58
	usagePanelPadX    = 24
)

// pageAILimits stacks one panel per AI provider. Claude and Antigravity
// (Gemini) show their 5-hour and weekly windows side by side; Codex's main
// bucket has one meter across the full panel width — weekly, or the 5-hour
// window when that is all the answer carries. A provider without data
// shows placeholders without hiding fresh data from the others.
func (r *Renderer) pageAILimits(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "ЛИМИТЫ AI")
	providers := []usageProvider{
		{name: "CLAUDE", usage: snap.Claude, slots: []usageSlot{
			{title: "5 ЧАСОВ", window: snap.Claude.Primary},
			{title: "НЕДЕЛЯ", window: snap.Claude.Secondary},
		}},
		{name: "ANTIGRAVITY", sub: "GEMINI", usage: snap.Antigravity, slots: []usageSlot{
			{title: "5 ЧАСОВ", window: snap.Antigravity.Primary},
			{title: "НЕДЕЛЯ", window: snap.Antigravity.Secondary},
		}},
		{name: "CODEX", usage: snap.Codex, slots: []usageSlot{codexSlot(snap.Codex)}},
	}

	n := float64(len(providers))
	h := (area.y + area.h - y - usagePanelGap*(n-1)) / n
	now := snap.Generated.In(r.loc)
	for i, p := range providers {
		panel := rect{x: area.x, y: y + float64(i)*(h+usagePanelGap), w: area.w, h: h}
		r.usagePanel(dc, panel, p, now)
	}
}

// codexSlot is the single Codex meter: the weekly window, or the 5-hour one
// when an answer carries only that (it is valid data, not "no data").
func codexSlot(u model.ProviderUsage) usageSlot {
	if !u.Secondary.Valid && u.Primary.Valid {
		return usageSlot{title: "5 ЧАСОВ", window: u.Primary}
	}
	return usageSlot{title: "НЕДЕЛЯ", window: u.Secondary}
}

// usagePanel draws one provider: a header row (name, freshness) over a row of
// equal-width meters separated by hairlines.
func (r *Renderer) usagePanel(dc *gg.Context, area rect, p usageProvider, now time.Time) {
	fillPanel(dc, area.x, area.y, area.w, area.h, 18)
	r.usagePanelHeader(dc, area, p)

	top := area.y + usagePanelHeaderH
	dc.SetHexColor(theme.strokeSoft)
	dc.SetLineWidth(1.5)
	dc.DrawLine(area.x+usagePanelPadX, top, area.x+area.w-usagePanelPadX, top)
	dc.Stroke()

	slotW := area.w / float64(len(p.slots))
	for i, s := range p.slots {
		slot := rect{x: area.x + float64(i)*slotW, y: top, w: slotW, h: area.y + area.h - top}
		if i > 0 {
			dc.SetHexColor(theme.strokeSoft)
			dc.SetLineWidth(1.5)
			dc.DrawLine(slot.x, slot.y+18, slot.x, slot.y+slot.h-18)
			dc.Stroke()
		}
		r.usageMeter(dc, slot, s.title, s.window, now)
	}
}

// usagePanelHeader draws the provider name (plus its muted qualifier) on the
// left and the last refresh time, or a stale marker, on the right.
func (r *Renderer) usagePanelHeader(dc *gg.Context, area rect, p usageProvider) {
	x := area.x + usagePanelPadX
	yc := area.y + usagePanelHeaderH/2 + 1
	r.text(dc, p.name, x, yc, 0, fontBold, 24, theme.accent)
	if p.sub != "" {
		subX := x + r.measure(dc, p.name, fontBold, 24) + 14
		r.text(dc, p.sub, subX, yc+1, 0, fontBold, 18, theme.muted)
	}

	right := area.x + area.w - usagePanelPadX
	switch {
	case p.usage.Stale:
		r.chip(dc, "УСТАРЕЛО", right, yc, 1, 14, theme.accent2)
	case p.usage.Available() && !p.usage.Updated.IsZero():
		updated := p.usage.Updated.In(r.loc).Format("15:04")
		r.text(dc, updated, right, yc, 1, fontMono, 17, theme.faint)
	}
}

// usageMeter draws one rate-limit window inside a panel slot: status dot and
// title, the consumed percentage, a progress bar, and the reset countdown.
// Vertical positions scale with the slot so the meter fits any panel height.
// An invalid window renders a placeholder rather than 0%.
func (r *Renderer) usageMeter(dc *gg.Context, slot rect, title string, win model.UsageWindow, now time.Time) {
	x := slot.x + usagePanelPadX
	w := slot.w - 2*usagePanelPadX
	pctY := slot.y + slot.h*0.23
	// Measured on the rendered frame: this offset puts the 19pt title on the same
	// baseline as the 46pt percentage, and the dot on the title's cap middle.
	titleY := pctY + 16
	dotY := titleY + 5
	if !win.Valid {
		r.text(dc, title, x, titleY, 0, fontBold, 19, theme.muted)
		r.text(dc, "НЕТ ДАННЫХ", slot.x+slot.w/2, slot.y+slot.h*0.62, 0.5, fontBold, 20, theme.faint)
		return
	}

	col := usageColor(win.Utilization)
	dc.SetHexColor(col)
	dc.DrawCircle(x+7, dotY, 7)
	dc.Fill()
	r.text(dc, title, x+22, titleY, 0, fontBold, 19, theme.text)

	// The bar uses the same whole percent as the label, so a 0.3% window reads
	// "0%" over an empty track instead of showing a sliver of fill.
	rounded := math.Round(win.Utilization * 100)
	r.text(dc, strconv.Itoa(int(rounded))+"%", x+w, pctY, 1, fontBold, 46, col)

	drawPercentageBar(dc, x, slot.y+slot.h*0.55, w, 20, rounded/100, col)

	if s := humanizeUntil(now, win.ResetAt); s != "" {
		r.text(dc, s, x, slot.y+slot.h*0.84, 0, fontRegular, 17, theme.muted)
	}
}

// pageInfo draws the month calendar, one headline and one quote. turn counts
// completed page rotations; headline and quote advance by one per turn.
func (r *Renderer) pageInfo(dc *gg.Context, snap model.Snapshot, turn int, area rect) {
	t := snap.Generated.In(r.loc)
	y := r.sectionTitle(dc, area, ruMonthNom(t.Month())+" "+strconv.Itoa(t.Year()))

	calBottom := r.drawCalendar(dc, rect{x: area.x, y: y + 4, w: area.w, h: 360}, t)

	// News panel (rotates per turn).
	ny := calBottom + 16
	fillPanelEdge(dc, area.x, ny, area.w, newsH, 16, theme.accent)
	r.text(dc, "НОВОСТИ", area.x+26, ny+30, 0, fontBold, 20, theme.accent)
	if snap.NewsStale {
		r.staleChip(dc, area.x+26+r.measure(dc, "НОВОСТИ", fontBold, 20)+14, ny+30, 0)
	}
	if len(snap.News) > 0 {
		item := snap.News[cycleIndex(turn, len(snap.News))]
		r.drawParagraph(dc, item.Title, theme.text, area.x+26, ny+46, area.w-52, 34, fontBold, 26, 3)
	} else {
		r.text(dc, "нет новостей", area.x+26, ny+90, 0, fontRegular, 22, theme.muted)
	}

	// Quote panel fills the remainder, with an oversized decorative mark.
	qp := quotePanel(area, t)
	qy, qh := qp.y, qp.h
	fillPanel(dc, area.x, qy, area.w, qh, 16)
	if len(snap.Quotes) == 0 {
		return
	}
	q := snap.Quotes[cycleIndex(turn, len(snap.Quotes))]

	// Oversized opening mark watermark in the top-left corner.
	dc.SetColor(withAlpha(theme.accent, 0.13))
	dc.SetFontFace(r.fonts.face(fontBold, 150))
	dc.DrawStringAnchored("“", area.x+56, qy+70, 0.5, 0.5)

	lay := r.layoutQuote(dc, q, rect{x: area.x, y: qy, w: area.w, h: qh})
	r.drawParagraph(dc, q.Text, theme.text, area.x+36, lay.top, area.w-72, lay.lineH, fontRegular, lay.size, lay.lines)
	if lay.hasAuthor {
		r.text(dc, r.fit(dc, "— "+q.Author, fontBold, quoteAuthorSize, area.w-64), area.x+area.w-28, lay.authorY, 1, fontBold, quoteAuthorSize, theme.accent2)
	}
}

// newsH is the height of the headline panel on the info page.
const newsH = 154

// quotePanel is the quote card of the info page: whatever the calendar (4–6
// rows) and the headline leave of the page area.
func quotePanel(area rect, t time.Time) rect {
	titleBottom := area.y + 60 // see sectionTitle
	ny := calendarBottom(titleBottom+4, t) + 16
	qy := ny + newsH + 16
	return rect{x: area.x, y: qy, w: area.w, h: max(area.y+area.h-qy, 90)}
}

const (
	quoteAuthorSize = 22.0
	quotePadTop     = 28.0
	quotePadBottom  = 16.0
	// quoteAuthorGap is the distance from the last line's baseline to the
	// author's vertical centre.
	quoteAuthorGap = 34.0
)

// quoteLayout is where a quote's text and author go inside its panel.
type quoteLayout struct {
	size, lineH float64
	lines       int     // text lines drawn (the rest is cut with an ellipsis)
	top         float64 // drawParagraph's topY
	lastBase    float64 // baseline of the last line
	hasAuthor   bool
	authorY     float64 // vertical centre of the author line
}

// layoutQuote reserves the author's height first and then fits as many text
// lines as the panel allows (shrinking the type once before cutting), so the
// author never lands on the text however tall the calendar above is.
func (r *Renderer) layoutQuote(dc *gg.Context, q model.Quote, panel rect) quoteLayout {
	hasAuthor := strings.TrimSpace(q.Author) != ""
	reserve := quotePadBottom
	if hasAuthor {
		reserve += quoteAuthorGap + quoteAuthorSize/2
	}
	var lay quoteLayout
	for _, st := range []struct{ size, lineH float64 }{{26, 36}, {22, 31}} {
		// Baseline of line n (1-based) = top + 0.9·size + (n−1)·lineH; descenders
		// reach ~0.25·size below it.
		room := panel.h - quotePadTop - reserve - 0.9*st.size - 0.25*st.size
		fit := 1 + int(math.Floor(room/st.lineH))
		fit = max(1, min(fit, 4))
		n := len(r.wrap(dc, q.Text, fontRegular, st.size, panel.w-72))
		lay = quoteLayout{size: st.size, lineH: st.lineH, lines: min(n, fit), hasAuthor: hasAuthor}
		if n <= fit {
			break
		}
	}
	lay.lines = max(lay.lines, 1)

	blockH := 0.9*lay.size + float64(lay.lines-1)*lay.lineH + 0.25*lay.size
	if hasAuthor {
		blockH += quoteAuthorGap + quoteAuthorSize/2 - 0.25*lay.size
	}
	lay.top = panel.y + max(quotePadTop, (panel.h-blockH)/2)
	lay.lastBase = lay.top + 0.9*lay.size + float64(lay.lines-1)*lay.lineH
	lay.authorY = lay.lastBase + quoteAuthorGap
	return lay
}
