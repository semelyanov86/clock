package render

import (
	"strconv"
	"time"

	"github.com/fogleman/gg"
)

// Calendar geometry. The panel keeps its height whatever the month: the 4–6
// week rows share what the weekday line leaves.
const (
	calendarH    = 318.0
	calHeadH     = 50.0 // weekday line, down to its rule
	calPadBottom = 10.0
	calWeekW     = 66.0 // week-number column
	calPadRight  = 10.0
	calMarkMaxH  = 46.0 // today's marker and the current week's band
)

// calendarDay is one cell of the month grid.
type calendarDay struct {
	date    time.Time
	inMonth bool
}

// calendarWeeks returns the Monday-first weeks that cover the month of t (4–6),
// completed with the days of the neighbouring months.
func calendarWeeks(t time.Time) [][7]calendarDay {
	first := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location())
	next := first.AddDate(0, 1, 0)
	var weeks [][7]calendarDay
	for day := first.AddDate(0, 0, -mondayIndex(first.Weekday())); day.Before(next); {
		var week [7]calendarDay
		for i := range week {
			week[i] = calendarDay{date: day, inMonth: day.Month() == t.Month()}
			day = day.AddDate(0, 0, 1)
		}
		weeks = append(weeks, week)
	}
	return weeks
}

// drawCalendar draws the month of t in panel c: ISO week numbers on the left, a
// tinted weekend, the current week as a band and today as a solid marker.
func (r *Renderer) drawCalendar(dc *gg.Context, c rect, t time.Time) {
	fillPanel(dc, c.x, c.y, c.w, c.h, 16)

	weeks := calendarWeeks(t)
	gridX, gridY := c.x+calWeekW, c.y+calHeadH
	colW := (c.w - calWeekW - calPadRight) / 7
	rowH := (c.h - calHeadH - calPadBottom) / float64(len(weeks))
	markH := min(rowH-4, calMarkMaxH)
	colX := func(col int) float64 { return gridX + (float64(col)+0.5)*colW }

	dc.SetColor(withAlpha(theme.down, 0.07))
	dc.DrawRoundedRectangle(gridX+5*colW, c.y+8, 2*colW, c.h-16, 12)
	dc.Fill()

	r.textMid(dc, "нед.", c.x+calWeekW/2, c.y+calHeadH/2+1, 0.5, fontRegular, 16, theme.faint)
	for col, name := range ruWeekHeaders {
		hex := theme.muted
		if col >= 5 {
			hex = theme.down
		}
		r.textMid(dc, name, colX(col), c.y+calHeadH/2+1, 0.5, fontBold, 20, hex)
	}
	dc.SetHexColor(theme.stroke)
	dc.DrawRectangle(c.x+16, gridY-1, c.w-32, 1)
	dc.Fill()

	year, month, today := t.Date()
	_, thisWeek := t.ISOWeek()
	for row, week := range weeks {
		cy := gridY + (float64(row)+0.5)*rowH + 1
		_, number := week[0].date.ISOWeek()
		numberHex := theme.faint
		if number == thisWeek {
			numberHex = theme.accent
			dc.SetColor(withAlpha(theme.accent, 0.10))
			dc.DrawRoundedRectangle(c.x+10, cy-markH/2, c.w-20, markH, 12)
			dc.Fill()
		}
		r.textMid(dc, strconv.Itoa(number), c.x+calWeekW/2, cy, 0.5, fontRegular, 18, numberHex)

		for col, day := range week {
			y, m, d := day.date.Date()
			isToday := y == year && m == month && d == today
			if isToday {
				dc.SetHexColor(theme.accent)
				dc.DrawRoundedRectangle(colX(col)-32, cy-markH/2, 64, markH, 12)
				dc.Fill()
			}
			r.textMid(dc, strconv.Itoa(d), colX(col), cy, 0.5, fontBold, 24, dayColor(day, col >= 5, isToday, t))
		}
	}
}

// dayColor is the numeral's colour: dark on today's marker, bright for the days
// ahead, dimmer for the past ones, barely there for the neighbouring months.
func dayColor(day calendarDay, weekend, isToday bool, now time.Time) string {
	hex := theme.text
	if weekend {
		hex = mixHex(theme.down, theme.text, 0.25)
	}
	switch {
	case isToday:
		return theme.bgBottom
	case !day.inMonth:
		return mixHex(hex, theme.panelBottom, 0.78)
	case day.date.Before(now):
		return mixHex(hex, theme.panelBottom, 0.42)
	default:
		return hex
	}
}
