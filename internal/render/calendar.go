package render

import (
	"strconv"
	"time"

	"github.com/fogleman/gg"
)

// drawCalendar draws the month grid for the date t (Monday-first, Russian
// headers, current day highlighted) within area and returns its bottom y.
const (
	calHeaderH = 38
	calRowH    = 50
)

// calendarRows is the number of week rows the month of t needs (4–6).
func calendarRows(t time.Time) int {
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
	daysInMonth := first.AddDate(0, 1, 0).AddDate(0, 0, -1).Day()
	return max(1, (mondayIndex(first.Weekday())+daysInMonth+6)/7)
}

// calendarBottom is the y below a calendar drawn at top for the month of t.
func calendarBottom(top float64, t time.Time) float64 {
	return top + calHeaderH + float64(calendarRows(t))*calRowH + 6
}

func (r *Renderer) drawCalendar(dc *gg.Context, area rect, t time.Time) float64 {
	const headerH = calHeaderH
	const rowH = calRowH

	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
	firstCol := mondayIndex(first.Weekday())
	daysInMonth := first.AddDate(0, 1, 0).AddDate(0, 0, -1).Day()

	colW := area.w / 7

	// Weekday headers.
	for c, name := range ruWeekHeaders {
		cx := area.x + float64(c)*colW + colW/2
		hex := theme.muted
		if c >= 5 { // Sat, Sun
			hex = theme.down
		}
		r.text(dc, name, cx, area.y+18, 0.5, fontBold, 20, hex)
	}

	gridTop := area.y + headerH
	today := -1
	if t.Year() == first.Year() && t.Month() == first.Month() {
		today = t.Day()
	}

	for day := 1; day <= daysInMonth; day++ {
		idx := firstCol + day - 1
		col := idx % 7
		row := idx / 7
		cx := area.x + float64(col)*colW + colW/2
		cy := gridTop + float64(row)*rowH + rowH/2

		hex := theme.text
		if col >= 5 {
			hex = "#E78A8F" // softened weekend red
		}
		if day == today {
			// Soft glow ring, then a solid accent disc with a dark numeral.
			glow := gg.NewRadialGradient(cx, cy, 0, cx, cy, 34)
			glow.AddColorStop(0, withAlpha(theme.accent, 0.45))
			glow.AddColorStop(1, withAlpha(theme.accent, 0))
			dc.SetFillStyle(glow)
			dc.DrawCircle(cx, cy, 34)
			dc.Fill()
			dc.SetHexColor(theme.accent)
			dc.DrawCircle(cx, cy, 22)
			dc.Fill()
			hex = theme.bgBottom // dark number on the bright circle
		}
		r.text(dc, strconv.Itoa(day), cx, cy, 0.5, fontBold, 24, hex)
	}

	return calendarBottom(area.y, t)
}
