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

// chipW is the width chip draws s at the given size.
func (r *Renderer) chipW(dc *gg.Context, s string, size float64) float64 {
	return r.measure(dc, s, fontBold, size) + size*0.52*2
}

// Portfolio page geometry. Position rows share the height the balance card
// leaves, within positionMinPitch..positionMaxPitch per row (card plus gap).
const (
	balanceH         = 150.0
	balanceGap       = 16.0
	positionGap      = 14.0
	positionMinPitch = 104.0
	positionMaxPitch = 140.0
	allocationBarW   = 300.0
	allocationBarH   = 8.0
)

func (r *Renderer) pagePortfolio(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "ПОРТФЕЛЬ")
	p := snap.Portfolio
	card := rect{x: area.x, y: y, w: area.w, h: balanceH}
	if !fresh(p.Freshness, snap.Generated) {
		// Never fetched (or too old to trust): a placeholder, never a 0 balance.
		fillPanelEdge(dc, card.x, card.y, card.w, card.h, 18, theme.flat)
		r.textMid(dc, "ОБЩИЙ БАЛАНС", card.x+34, card.y+38, 0, fontBold, 19, theme.muted)
		r.textMid(dc, "—", card.x+34, card.y+98, 0, fontBold, 58, theme.muted)
		r.textMid(dc, "нет данных", card.x+card.w-28, card.y+80, 1, fontRegular, 24, theme.muted)
		return
	}
	r.balanceCard(dc, card, p)
	y += balanceH + balanceGap

	if len(p.Positions) == 0 {
		r.textMid(dc, "нет позиций", area.x+area.w/2, y+40, 0.5, fontRegular, 24, theme.muted)
		return
	}
	bottom := area.y + area.h
	pitch := (bottom - y + positionGap) / float64(len(p.Positions))
	pitch = math.Max(positionMinPitch, math.Min(pitch, positionMaxPitch))
	for i, pos := range p.Positions {
		row := rect{x: area.x, y: y + float64(i)*pitch, w: area.w, h: pitch - positionGap}
		if row.y+row.h > bottom+0.5 {
			break // no room for another whole row
		}
		r.positionRow(dc, row, pos)
	}
}

// balanceCard draws the account total: the balance on the left, the total
// return (chip over the absolute profit) on the right, and an accent edge in
// the return's direction.
func (r *Renderer) balanceCard(dc *gg.Context, c rect, p model.Portfolio) {
	edge := theme.flat
	if p.TotalDeltaKnown {
		edge = deltaColor(p.TotalDelta)
	}
	fillPanelEdge(dc, c.x, c.y, c.w, c.h, 18, edge)
	left, right := c.x+34, c.x+c.w-28
	const labelY = 38
	r.textMid(dc, "ОБЩИЙ БАЛАНС", left, c.y+labelY, 0, fontBold, 19, theme.muted)
	if p.Stale {
		r.staleChip(dc, left+r.measure(dc, "ОБЩИЙ БАЛАНС", fontBold, 19)+14, c.y+labelY, 0)
	}

	// The return column comes first: its width bounds the balance, which
	// shrinks rather than running into it.
	blockW := 0.0
	if p.TotalDeltaKnown {
		const caption = "ДОХОДНОСТЬ"
		col := deltaColor(p.TotalDelta)
		chip := deltaChip(p.TotalDelta, p.TotalCurrency)
		abs := formatSignedAbs(p.TotalDelta, p.TotalCurrency, 2)
		r.textMid(dc, caption, right, c.y+labelY, 1, fontBold, 14, theme.faint)
		r.chip(dc, chip, right, c.y+80, 1, 28, col)
		r.textMid(dc, abs, right, c.y+124, 1, fontRegular, 22, col)
		blockW = math.Max(r.chipW(dc, chip, 28), r.measure(dc, abs, fontRegular, 22))
	}
	balance := formatMoney(p.TotalValue, p.TotalCurrency, 2)
	size := r.fitSize(dc, balance, fontBold, 58, 34, right-left-blockW-28)
	hex := theme.text
	if p.Stale {
		hex = theme.muted
	}
	r.textMid(dc, balance, left, c.y+98, 0, fontBold, size, hex)
}

// positionRow draws one holding. Left: symbol, quantity × name, and its share
// of the portfolio as a meter. Right: its value over its profit (absolute,
// then the percentage chip), kept well apart so the chip never crowds the
// value. Vertical positions scale with the row height.
func (r *Renderer) positionRow(dc *gg.Context, c rect, pos model.Position) {
	fillPanel(dc, c.x, c.y, c.w, c.h, 16)
	left, right := c.x+26, c.x+c.w-24
	topY := c.y + c.h*0.30
	nameY := c.y + c.h*0.555
	pnlY := c.y + c.h*0.70
	barY := c.y + c.h*0.80

	price := formatMoney(pos.Value, pos.Currency, 2)
	priceSize := r.fitSize(dc, price, fontMono, 30, 20, 320)
	r.textMid(dc, price, right, topY, 1, fontMono, priceSize, theme.text)

	col := deltaColor(pos.Delta)
	chip := deltaChip(pos.Delta, pos.Currency)
	r.chip(dc, chip, right, pnlY, 1, 20, col)
	pnlLeft := right - r.chipW(dc, chip, 20)
	if !pos.Delta.AbsMissing && !pos.Delta.PctMissing { // else the chip already shows it
		abs := formatSignedAbs(pos.Delta, pos.Currency, 2)
		r.textMid(dc, abs, pnlLeft-14, pnlY, 1, fontRegular, 19, col)
		pnlLeft -= 14 + r.measure(dc, abs, fontRegular, 19)
	}

	r.textMid(dc, r.fit(dc, pos.Symbol, fontBold, 30, 330), left, topY, 0, fontBold, 30, theme.text)
	label := pos.Name
	if pos.Qty > 0 {
		label = strconv.FormatFloat(pos.Qty, 'f', -1, 64) + " × " + pos.Name
	}
	nameW := math.Min(allocationBarW+60, pnlLeft-24-left)
	r.textMid(dc, r.fit(dc, label, fontRegular, 19, nameW), left, nameY, 0, fontRegular, 19, theme.muted)

	// Allocation meter: this holding's share of the total value. Weights are
	// computed in one currency by the source; without them (a rate was
	// missing) no meter is drawn rather than a mixed-currency guess.
	if pos.Weight > 0 {
		frac := math.Min(pos.Weight, 1)
		top := barY - allocationBarH/2
		dc.SetColor(withAlpha(theme.stroke, 0.8))
		dc.DrawRoundedRectangle(left, top, allocationBarW, allocationBarH, allocationBarH/2)
		dc.Fill()
		dc.SetColor(withAlpha(theme.accent, 0.85))
		dc.DrawRoundedRectangle(left, top, math.Max(allocationBarW*frac, allocationBarH), allocationBarH, allocationBarH/2)
		dc.Fill()
		pct := strconv.Itoa(int(math.Round(frac*100))) + "%"
		r.textMid(dc, pct, left+allocationBarW+14, barY, 0, fontBold, 17, theme.muted)
	}
}

// Markets page geometry: a 2×2 grid of ETF tiles, the index cards side by
// side, the oil card, and the FX strip in what is left.
const (
	marketGap = 14.0
	etfH      = 96.0
	indexH    = 188.0
	brentH    = 150.0
	fxMaxH    = 136.0
	cardPad   = 20.0
)

func (r *Renderer) pageMarkets(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "РЫНКИ")
	now := snap.Generated

	etfs := snap.ETFs[:min(len(snap.ETFs), model.MaxETFs)]
	tileW := (area.w - marketGap) / 2
	for i, inst := range etfs {
		tile := rect{x: area.x + float64(i%2)*(tileW+marketGap), y: y + float64(i/2)*(etfH+marketGap), w: tileW, h: etfH}
		r.etfTile(dc, tile, inst, now)
	}
	y += float64((len(etfs)+1)/2) * (etfH + marketGap)

	if n := min(len(snap.Indices), model.MaxIndices); n > 0 {
		w := (area.w - marketGap*float64(n-1)) / float64(n)
		for i, inst := range snap.Indices[:n] {
			r.indexCard(dc, rect{x: area.x + float64(i)*(w+marketGap), y: y, w: w, h: indexH}, inst, now)
		}
		y += indexH + marketGap
	}

	r.brentCard(dc, rect{x: area.x, y: y, w: area.w, h: brentH}, snap.Brent, now)
	y += brentH + marketGap

	if fx := snap.FX[:min(len(snap.FX), model.MaxFX)]; len(fx) > 0 {
		r.fxStrip(dc, rect{x: area.x, y: y, w: area.w, h: math.Min(area.y+area.h-y, fxMaxH)}, fx, now)
	}
}

// quoteChip draws a quote's day-change chip — or the stale marker in its
// place — anchored like chip, and returns the width it took.
func (r *Renderer) quoteChip(dc *gg.Context, inst model.Instrument, x, yc, ax, size float64) float64 {
	s, col := deltaChip(inst.Delta, inst.Currency), deltaColor(inst.Delta)
	if inst.Stale {
		s, col, size = "УСТАРЕЛО", theme.accent2, 14
	}
	r.chip(dc, s, x, yc, ax, size, col)
	return r.chipW(dc, s, size)
}

// priceHex is the colour of a quote's price: muted while the quote is stale.
func priceHex(inst model.Instrument) string {
	if inst.Stale {
		return theme.muted
	}
	return theme.text
}

// etfTile draws an ETF: symbol over name on the left, price over its day
// change on the right.
func (r *Renderer) etfTile(dc *gg.Context, c rect, inst model.Instrument, now time.Time) {
	fillPanel(dc, c.x, c.y, c.w, c.h, 16)
	if inst.Symbol == "" {
		r.textMid(dc, "—", c.x+c.w/2, c.y+c.h/2, 0.5, fontRegular, 24, theme.muted)
		return
	}
	left, right := c.x+cardPad, c.x+c.w-cardPad
	topY, lowY := c.y+32, c.y+c.h-28

	rightW := 0.0
	if fresh(inst.Freshness, now) {
		price := formatMoney(inst.Last, inst.Currency, 2)
		size := r.fitSize(dc, price, fontMono, 28, 20, c.w*0.5)
		r.textMid(dc, price, right, topY, 1, fontMono, size, priceHex(inst))
		chipW := r.quoteChip(dc, inst, right, lowY, 1, 18)
		rightW = math.Max(r.measure(dc, price, fontMono, size), chipW)
	} else {
		r.textMid(dc, "нет данных", right, topY, 1, fontRegular, 18, theme.muted)
		rightW = r.measure(dc, "нет данных", fontRegular, 18)
	}

	textW := right - left - rightW - 16
	r.textMid(dc, r.fit(dc, inst.Symbol, fontBold, 24, textW), left, topY, 0, fontBold, 24, theme.accent)
	if inst.Name != "" {
		r.textMid(dc, r.fit(dc, inst.Name, fontRegular, 16, textW), left, lowY, 0, fontRegular, 16, theme.muted)
	}
}

// indexCard draws a stock index: its name and market with the day change,
// the level with the month's move, and the month as a chart.
func (r *Renderer) indexCard(dc *gg.Context, c rect, inst model.Instrument, now time.Time) {
	fillPanel(dc, c.x, c.y, c.w, c.h, 16)
	left, right := c.x+cardPad, c.x+c.w-cardPad
	titleY, priceY := c.y+30, c.y+70

	chipLeft := right
	ok := fresh(inst.Freshness, now)
	if ok {
		chipLeft -= r.quoteChip(dc, inst, right, titleY, 1, 17)
	}
	title := r.fit(dc, inst.Symbol, fontBold, 22, chipLeft-left-16)
	r.textMid(dc, title, left, titleY, 0, fontBold, 22, theme.text)
	if inst.Name != "" {
		x := left + r.measure(dc, title, fontBold, 22) + 10
		r.textMid(dc, r.fit(dc, inst.Name, fontRegular, 15, chipLeft-x-12), x, titleY, 0, fontRegular, 15, theme.muted)
	}

	if !ok {
		// Without a current quote the chart would end at a price the card does
		// not show, so the whole card says "no data".
		r.textMid(dc, "нет данных", left, priceY, 0, fontRegular, 20, theme.muted)
		return
	}
	periodW := 0.0
	if d, has := periodChange(inst.History); has {
		periodW = r.measure(dc, deltaArrow(d)+" "+formatPct(d), fontBold, 18) + 10 + r.measure(dc, chartPeriodLabel, fontRegular, 15)
	}
	level := formatMoney(inst.Last, inst.Currency, 2)
	size := r.fitSize(dc, level, fontMono, 30, 20, right-left-periodW-16)
	r.textMid(dc, level, left, priceY, 0, fontMono, size, priceHex(inst))
	r.drawPeriodChange(dc, right, priceY, 1, inst.History)
	drawPriceChart(dc, rect{x: left, y: c.y + 100, w: right - left, h: c.h - 100 - 16}, inst.History, theme.accent)
}

// brentCard draws the oil price: name and unit, price with the day change and
// the month's move on the left, the month as a chart across the right.
func (r *Renderer) brentCard(dc *gg.Context, c rect, inst model.Instrument, now time.Time) {
	fillPanelEdge(dc, c.x, c.y, c.w, c.h, 16, theme.accent2)
	if inst.Symbol == "" {
		r.textMid(dc, "—", c.x+c.w/2, c.y+c.h/2, 0.5, fontRegular, 24, theme.muted)
		return
	}
	const colW = 280.0 // the text column; the chart takes the rest
	left := c.x + 30
	r.textMid(dc, inst.Symbol, left, c.y+32, 0, fontBold, 22, theme.text)
	if inst.Name != "" {
		r.textMid(dc, r.fit(dc, inst.Name, fontRegular, 15, colW-10), left, c.y+58, 0, fontRegular, 15, theme.muted)
	}

	priceY := c.y + 96
	if !fresh(inst.Freshness, now) {
		r.textMid(dc, "нет данных", left, priceY, 0, fontRegular, 20, theme.muted) // and no chart, as on indexCard
		return
	}
	chip, chipSize := deltaChip(inst.Delta, inst.Currency), 17.0
	if inst.Stale {
		chip, chipSize = "УСТАРЕЛО", 14 // as quoteChip draws it
	}
	price := formatMoney(inst.Last, inst.Currency, 2)
	size := r.fitSize(dc, price, fontMono, 34, 22, colW-r.chipW(dc, chip, chipSize)-14)
	r.textMid(dc, price, left, priceY, 0, fontMono, size, priceHex(inst))
	r.quoteChip(dc, inst, left+r.measure(dc, price, fontMono, size)+14, priceY, 0, 17)
	r.drawPeriodChange(dc, left, c.y+130, 0, inst.History)

	chartX := c.x + 30 + colW + 16
	drawPriceChart(dc, rect{x: chartX, y: c.y + 22, w: c.x + c.w - 24 - chartX, h: c.h - 44}, inst.History, theme.accent2)
}

// fxStrip draws the exchange rates as one panel split into columns: pair,
// rate, day change.
func (r *Renderer) fxStrip(dc *gg.Context, c rect, fxs []model.Instrument, now time.Time) {
	fillPanel(dc, c.x, c.y, c.w, c.h, 16)
	colW := c.w / float64(len(fxs))
	for i, fx := range fxs {
		x := c.x + float64(i)*colW
		cx := x + colW/2
		if i > 0 {
			dc.SetHexColor(theme.strokeSoft)
			dc.SetLineWidth(1.5)
			dc.DrawLine(x, c.y+18, x, c.y+c.h-18)
			dc.Stroke()
		}
		if fx.Symbol == "" {
			r.textMid(dc, "—", cx, c.y+c.h/2, 0.5, fontRegular, 24, theme.muted)
			continue
		}
		r.textMid(dc, r.fit(dc, fx.Symbol, fontBold, 19, colW-24), cx, c.y+26, 0.5, fontBold, 19, theme.accent)
		if !fresh(fx.Freshness, now) {
			r.textMid(dc, "нет данных", cx, c.y+c.h*0.5, 0.5, fontRegular, 18, theme.muted)
			continue
		}
		rate := formatMoney(fx.Last, fx.Currency, 2)
		size := r.fitSize(dc, rate, fontMono, 28, 18, colW-24)
		r.textMid(dc, rate, cx, c.y+c.h*0.485, 0.5, fontMono, size, priceHex(fx))
		r.quoteChip(dc, fx, cx, c.y+c.h-26, 0.5, 17)
	}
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
