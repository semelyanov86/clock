package render

import (
	"math"
	"strconv"
	"unicode"
	"unicode/utf8"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// Finances page geometry: the balance and spending cards side by side, then
// one panel whose rows share the height left, within accountMinPitch..
// accountMaxPitch per account.
const (
	financeCardH    = 158.0
	financeGap      = 14.0
	accountsHeaderH = 50.0
	accountMinPitch = 70.0
	accountMaxPitch = 100.0
	accountIconSize = 46.0
	accountChipSize = 16.0
)

// pageFinances draws the personal finances: this month's balance and spending,
// and what is left on each account. Spending is compared with the same days of
// the previous month, the accounts with the start of this one.
func (r *Renderer) pageFinances(dc *gg.Context, snap model.Snapshot, area rect) {
	y := r.sectionTitle(dc, area, "МОИ ФИНАНСЫ")
	f := snap.Finances
	ok := fresh(f.Freshness, snap.Generated)
	if ok {
		// The data's own period, which for a moment after midnight on the 1st is
		// still the month before.
		r.text(dc, periodLabel(f.Month), area.x+area.w, area.y+15, 1, fontRegular, 22, theme.muted)
	}

	w := (area.w - financeGap) / 2
	left := rect{x: area.x, y: y, w: w, h: financeCardH}
	right := rect{x: area.x + w + financeGap, y: y, w: w, h: financeCardH}
	accounts := rect{x: area.x, y: y + financeCardH + financeGap, w: area.w}
	accounts.h = area.y + area.h - accounts.y
	if !ok {
		r.financeCard(dc, left, financeFigure{title: "БАЛАНС", edge: theme.flat, value: "—", note: "нет данных"}, true)
		r.financeCard(dc, right, financeFigure{title: "РАСХОДЫ", edge: theme.flat, value: "—", note: "нет данных"}, true)
		return
	}

	balance := financeFigure{
		title: "БАЛАНС",
		edge:  theme.up,
		value: formatMoney(f.Balance, f.Currency, 2),
		note:  "доходы " + formatMoney(f.Earned, f.Currency, 2),
	}
	if f.Balance < 0 {
		balance.edge = theme.down
	}
	if f.Stale {
		balance.chip, balance.chipHex = "УСТАРЕЛО", theme.accent2
	}
	r.financeCard(dc, left, balance, f.Stale)
	r.financeCard(dc, right, financeFigure{
		title:   "РАСХОДЫ",
		edge:    spendColor(f.SpentDelta),
		value:   formatMoney(f.Spent, f.Currency, 2),
		note:    periodLabel(f.Prev) + ": " + formatMoney(f.PrevSpent, f.Currency, 2),
		chip:    deltaChip(f.SpentDelta, f.Currency),
		chipHex: spendColor(f.SpentDelta),
	}, f.Stale)

	r.accountsPanel(dc, accounts, f)
}

// spendColor grades a change in spending: spending more is the bad direction,
// so the colours are the reverse of deltaColor's.
func spendColor(d model.Delta) string {
	switch d.Direction() {
	case model.Up:
		return theme.down
	case model.Down:
		return theme.up
	default:
		return theme.flat
	}
}

// periodLabel names a span of days within one month: "1–22 декабря".
func periodLabel(p model.Period) string {
	days := strconv.Itoa(p.To.Day())
	if p.From.Day() != p.To.Day() {
		days = strconv.Itoa(p.From.Day()) + "–" + days
	}
	return days + " " + ruMonthGen(p.To.Month())
}

// financeFigure is the content of one summary card.
type financeFigure struct {
	title, value, note string
	edge               string // accent colour
	chip, chipHex      string // status pill beside the title; none when empty
}

// financeCard draws one month figure: title and status pill, the sum, and a
// line that puts it into context. dim mutes the sum (stale or missing data).
func (r *Renderer) financeCard(dc *gg.Context, c rect, fig financeFigure, dim bool) {
	fillPanelEdge(dc, c.x, c.y, c.w, c.h, 18, fig.edge)
	left, right := c.x+28, c.x+c.w-20
	titleY := c.y + 36
	r.textMid(dc, fig.title, left, titleY, 0, fontBold, 20, theme.muted)
	if fig.chip != "" {
		size := 21.0
		room := right - left - r.measure(dc, fig.title, fontBold, 20) - 14
		for size > 14 && r.chipW(dc, fig.chip, size) > room {
			size--
		}
		r.chip(dc, fig.chip, right, titleY, 1, size, fig.chipHex)
	}
	hex := theme.text
	if dim {
		hex = theme.muted
	}
	size := r.fitSize(dc, fig.value, fontBold, 50, 26, right-left)
	r.textMid(dc, fig.value, left, c.y+88, 0, fontBold, size, hex)
	noteSize := r.fitSize(dc, fig.note, fontRegular, 20, 14, right-left)
	r.textMid(dc, fig.note, left, c.y+132, 0, fontRegular, noteSize, theme.muted)
}

// accountsPanel lists the accounts under a header that names the date their
// changes are measured against.
func (r *Renderer) accountsPanel(dc *gg.Context, c rect, f model.Finances) {
	n := len(f.Accounts)
	if n == 0 {
		fillPanel(dc, c.x, c.y, c.w, accountsHeaderH+accountMinPitch, 18)
		r.textMid(dc, "нет счетов", c.x+c.w/2, c.y+(accountsHeaderH+accountMinPitch)/2, 0.5, fontRegular, 24, theme.muted)
		return
	}
	room := c.h - accountsHeaderH
	pitch := math.Max(accountMinPitch, math.Min(room/float64(n), accountMaxPitch))
	shown := min(n, int((room+0.5)/pitch))
	c.h = accountsHeaderH + float64(shown)*pitch
	fillPanel(dc, c.x, c.y, c.w, c.h, 18)

	left, right := c.x+22, c.x+c.w-24
	title := "СЧЕТА"
	if shown < n {
		title += " · " + strconv.Itoa(shown) + " из " + strconv.Itoa(n)
	}
	headerY := c.y + accountsHeaderH/2 + 2
	r.textMid(dc, title, left, headerY, 0, fontBold, 20, theme.accent)
	since := "изменение с " + strconv.Itoa(f.Month.From.Day()) + " " + ruMonthGen(f.Month.From.Month())
	r.textMid(dc, since, right, headerY, 1, fontRegular, 18, theme.muted)

	for i, acc := range f.Accounts[:shown] {
		row := rect{x: c.x, y: c.y + accountsHeaderH + float64(i)*pitch, w: c.w, h: pitch}
		dc.SetHexColor(theme.stroke)
		dc.SetLineWidth(1)
		dc.DrawLine(left, row.y, right, row.y)
		dc.Stroke()
		r.accountRow(dc, row, acc, f.Stale)
	}
}

// accountRow draws one account. Left: icon, name, and the opening balance of
// the month.
// Right: the balance over its change (absolute, then the percentage chip).
func (r *Renderer) accountRow(dc *gg.Context, c rect, acc model.Account, dim bool) {
	left, right := c.x+22, c.x+c.w-24
	topY, lowY := c.y+c.h*0.30, c.y+c.h*0.72

	drawAccountIcon(dc, left, c.y+(c.h-accountIconSize)/2, accountIconSize, acc.Kind)
	textX := left + accountIconSize + 18

	hex := theme.text
	if dim {
		hex = theme.muted
	}
	balance := formatMoney(acc.Balance, acc.Currency, 2)
	size := r.fitSize(dc, balance, fontMono, 29, 18, 270)
	r.textMid(dc, balance, right, topY, 1, fontMono, size, hex)
	nameW := right - r.measure(dc, balance, fontMono, size) - 20 - textX

	name := capitalize(acc.Name)
	nameSize := r.fitSize(dc, name, fontBold, 23, 18, nameW)
	r.textMid(dc, r.fit(dc, name, fontBold, nameSize, nameW), textX, topY, 0, fontBold, nameSize, hex)

	if acc.Delta.AbsMissing {
		r.textMid(dc, "нет данных об изменении", right, lowY, 1, fontRegular, 17, theme.faint)
		return
	}
	r.textMid(dc, "было "+formatMoney(acc.Balance-acc.Delta.Abs, acc.Currency, 2), textX, lowY, 0, fontRegular, 18, theme.muted)

	if acc.Delta.Abs == 0 {
		r.textMid(dc, "без изменений", right, lowY, 1, fontRegular, 18, theme.flat)
		return
	}
	col, chip := deltaColor(acc.Delta), deltaChip(acc.Delta, acc.Currency)
	r.chip(dc, chip, right, lowY, 1, accountChipSize, col)
	if !acc.Delta.PctMissing { // else the chip already shows the sum
		abs := formatSignedAbs(acc.Delta, acc.Currency, 2)
		r.textMid(dc, abs, right-r.chipW(dc, chip, accountChipSize)-12, lowY, 1, fontRegular, 19, col)
	}
}

// capitalize upper-cases the first letter of s.
func capitalize(s string) string {
	first, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(first)) + s[n:]
}
