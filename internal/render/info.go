package render

import (
	"strconv"
	"strings"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// Info page geometry: the calendar and the headline have fixed heights, the
// quote takes what is left.
const (
	infoGap  = 14.0
	newsH    = 146.0
	infoPadX = 26.0
	labelMid = 28.0 // middle of a card's label line below its top
	labelH   = 48.0 // where the text below the label starts

	quoteAuthorSize  = 22.0
	quoteAuthorMid   = 28.0 // middle of the author line above the card's bottom
	quoteTextBottom  = 50.0 // where the text above the author line ends
	quoteBottomAlone = 18.0 // the same without an author
)

// textStyle is one step of a type scale.
type textStyle struct{ size, lineH float64 }

// blockH is the height of n lines, from the ascent of the first to the
// descenders of the last.
func (st textStyle) blockH(n int) float64 {
	return 1.15*st.size + float64(n-1)*st.lineH
}

// The type scales, largest first: a short text is set larger.
var (
	newsStyles  = []textStyle{{28, 36}, {25, 32}, {22, 29}}
	quoteStyles = []textStyle{{30, 40}, {26, 35}, {24, 32}, {22, 29}}
)

// pageInfo draws the month calendar, one headline and one quote. turn counts
// completed page rotations; headline and quote advance by one per turn.
func (r *Renderer) pageInfo(dc *gg.Context, snap model.Snapshot, turn int, area rect) {
	t := snap.Generated.In(r.loc)
	_, week := t.ISOWeek()
	y := r.sectionTitle(dc, area, strings.ToUpper(ruMonthNom(t.Month()))+" "+strconv.Itoa(t.Year()))
	r.titleNote(dc, area, "неделя "+strconv.Itoa(week))

	r.drawCalendar(dc, rect{x: area.x, y: y, w: area.w, h: calendarH}, t)
	r.newsCard(dc, rect{x: area.x, y: y + calendarH + infoGap, w: area.w, h: newsH}, snap, turn)
	r.quoteCard(dc, quotePanel(area), snap.Quotes, turn)
}

// quotePanel is the quote card of the info page: the rest of the page area.
func quotePanel(area rect) rect {
	y := area.y + titleH + calendarH + infoGap + newsH + infoGap
	return rect{x: area.x, y: y, w: area.w, h: area.y + area.h - y}
}

// newsCard draws the headline whose turn it is, with its age.
func (r *Renderer) newsCard(dc *gg.Context, c rect, snap model.Snapshot, turn int) {
	const label = "НОВОСТИ"
	fillPanelEdge(dc, c.x, c.y, c.w, c.h, 16, theme.accent)
	r.textMid(dc, label, c.x+infoPadX, c.y+labelMid, 0, fontBold, 18, theme.accent)
	if snap.NewsStale {
		r.staleChip(dc, c.x+infoPadX+r.measure(dc, label, fontBold, 18)+14, c.y+labelMid, 0)
	}
	if len(snap.News) == 0 {
		r.textMid(dc, "нет новостей", c.x+infoPadX, c.y+(labelH+c.h)/2, 0, fontRegular, 22, theme.muted)
		return
	}
	item := snap.News[cycleIndex(turn, len(snap.News))]
	r.textMid(dc, r.ago(snap.Generated, item.Date), c.x+c.w-infoPadX, c.y+labelMid, 1, fontRegular, 18, theme.muted)

	maxW, maxH := c.w-2*infoPadX, c.h-labelH-10
	st, lines := r.fitText(dc, item.Title, fontBold, maxW, maxH, newsStyles)
	r.drawParagraph(dc, item.Title, theme.text, c.x+infoPadX, c.y+labelH, maxW, st.lineH, fontBold, st.size, lines)
}

// ago tells how old a headline is; an older one gets its date. An unknown time,
// or one ahead of the clock, gives nothing.
func (r *Renderer) ago(now, t time.Time) string {
	age := now.Sub(t)
	switch {
	case t.IsZero() || age < 0:
		return ""
	case age < time.Minute:
		return "только что"
	case age < time.Hour:
		return strconv.Itoa(int(age/time.Minute)) + " мин назад"
	case age < 24*time.Hour:
		return strconv.Itoa(int(age/time.Hour)) + " ч назад"
	default:
		t = t.In(r.loc)
		return strconv.Itoa(t.Day()) + " " + ruMonthGen(t.Month())
	}
}

// quoteCard draws the quote whose turn it is.
func (r *Renderer) quoteCard(dc *gg.Context, c rect, quotes []model.Quote, turn int) {
	fillPanelEdge(dc, c.x, c.y, c.w, c.h, 16, theme.accent2)
	r.textMid(dc, "ЦИТАТА", c.x+infoPadX, c.y+labelMid, 0, fontBold, 18, theme.accent2)
	// The mark hangs from its cap line, so its middle is far below its ink: the
	// ink stays on the label's line, clear of the text.
	r.textMid(dc, "”", c.x+c.w-infoPadX, c.y+labelMid+22, 1, fontBold, 90, mixHex(theme.accent2, theme.panelTop, 0.65))
	if len(quotes) == 0 {
		r.textMid(dc, "нет цитаты", c.x+infoPadX, c.y+(labelH+c.h)/2, 0, fontRegular, 22, theme.muted)
		return
	}
	q := quotes[cycleIndex(turn, len(quotes))]
	lay := r.layoutQuote(dc, q, c)
	maxW := c.w - 2*infoPadX
	r.drawParagraph(dc, q.Text, theme.text, c.x+infoPadX, lay.top, maxW, lay.lineH, fontRegular, lay.size, lay.lines)
	if lay.hasAuthor {
		author := "— " + clipRunes(q.Author, maxFitRunes)
		size := r.fitSize(dc, author, fontBold, quoteAuthorSize, 17, maxW)
		r.textMid(dc, r.fit(dc, author, fontBold, size, maxW), c.x+c.w-infoPadX, lay.authorY, 1, fontBold, size, theme.accent2)
	}
}

// quoteLayout is where a quote's text and author go inside its panel.
type quoteLayout struct {
	textStyle
	lines     int     // text lines drawn (the rest is cut with an ellipsis)
	top       float64 // drawParagraph's topY
	hasAuthor bool
	authorY   float64 // middle of the author line
}

// layoutQuote keeps the label's and the author's lines free and centres the
// text between them, in the largest type that holds it whole.
func (r *Renderer) layoutQuote(dc *gg.Context, q model.Quote, panel rect) quoteLayout {
	lay := quoteLayout{
		hasAuthor: strings.TrimSpace(q.Author) != "",
		authorY:   panel.y + panel.h - quoteAuthorMid,
	}
	room := panel.h - labelH - quoteBottomAlone
	if lay.hasAuthor {
		room = panel.h - labelH - quoteTextBottom
	}
	lay.textStyle, lay.lines = r.fitText(dc, q.Text, fontRegular, panel.w-2*infoPadX, room, quoteStyles)
	lay.top = panel.y + labelH + (room-lay.blockH(lay.lines))/2
	return lay
}

// fitText picks the first of styles that holds s within maxW × maxH and the
// number of lines it takes. When none does it returns the last style with the
// lines that fit, for drawParagraph to cut.
func (r *Renderer) fitText(dc *gg.Context, s string, kind fontKind, maxW, maxH float64, styles []textStyle) (st textStyle, lines int) {
	for _, st = range styles {
		lines = len(r.wrap(dc, s, kind, st.size, maxW))
		if st.blockH(lines) <= maxH {
			return st, lines
		}
	}
	return st, max(1, 1+int((maxH-st.blockH(1))/st.lineH))
}
