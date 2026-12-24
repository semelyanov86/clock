package render

import (
	"strings"
	"testing"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

func TestCalendarWeeks(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		month       time.Time
		rows        int
		first, last string
	}{
		{"exactly four weeks", time.Date(2027, 2, 10, 12, 0, 0, 0, time.UTC), 4, "2027-02-01", "2027-02-28"},
		{"five weeks", time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), 5, "2026-11-30", "2027-01-03"},
		{"six weeks", time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC), 6, "2026-07-27", "2026-09-06"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			weeks := calendarWeeks(tt.month)
			if len(weeks) != tt.rows {
				t.Fatalf("rows = %d, want %d", len(weeks), tt.rows)
			}
			if got := weeks[0][0].date.Format(time.DateOnly); got != tt.first {
				t.Errorf("first cell = %s, want %s", got, tt.first)
			}
			if got := weeks[tt.rows-1][6].date.Format(time.DateOnly); got != tt.last {
				t.Errorf("last cell = %s, want %s", got, tt.last)
			}
			inMonth := 0
			for _, week := range weeks {
				if wd := week[0].date.Weekday(); wd != time.Monday {
					t.Errorf("week starts on %v", wd)
				}
				for _, day := range week {
					if day.inMonth {
						inMonth++
					}
				}
			}
			if want := time.Date(tt.month.Year(), tt.month.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day(); inMonth != want {
				t.Errorf("days of the month = %d, want %d", inMonth, want)
			}
		})
	}
}

// TestCalendarWeeksAcrossDST keeps every cell on its own date in a month with a
// clock change.
func TestCalendarWeeksAcrossDST(t *testing.T) {
	t.Parallel()
	loc, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for _, month := range []time.Month{time.March, time.October} {
		want := 1
		for _, week := range calendarWeeks(time.Date(2026, month, 15, 12, 0, 0, 0, loc)) {
			for _, day := range week {
				if !day.inMonth {
					continue
				}
				if day.date.Day() != want {
					t.Fatalf("%v: got day %d, want %d", month, day.date.Day(), want)
				}
				want++
			}
		}
		if want != 32 {
			t.Errorf("%v: %d days", month, want-1)
		}
	}
}

// TestQuoteNeverOverlapsItsAuthor pins D28: whatever the length, the text stays
// between the label and the author.
func TestQuoteNeverOverlapsItsAuthor(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	dc := gg.NewContext(10, 10)
	panel := quotePanel(bodyArea(426))
	for _, q := range []model.Quote{
		{Text: "Short.", Author: "Example Author"},
		{Text: strings.Repeat("ggg yyy ", 40), Author: "Example Author With A Long Name"},
		{Text: strings.Repeat("g", 400), Author: "A"},
		{Text: "Умом Россию не понять,\nАршином общим не измерить:\nУ ней особенная стать —\nВ Россию можно только верить.", Author: "Ф. И. Тютчев"},
		{Text: strings.Repeat("word ", 60)},
	} {
		lay := r.layoutQuote(dc, q, panel)
		bottom := lay.top + lay.blockH(lay.lines)
		limit := panel.y + panel.h - quoteBottomAlone
		if lay.hasAuthor {
			limit = lay.authorY - 0.5*quoteAuthorSize
		}
		if lay.top < panel.y+labelH || bottom > limit {
			t.Errorf("%.20q: text %.0f–%.0f outside %.0f–%.0f", q.Text, lay.top, bottom, panel.y+labelH, limit)
		}
	}
}

// TestFitTextShrinksBeforeItCuts pins the order: the largest type that holds the
// text, and a cut only when the smallest does not.
func TestFitTextShrinksBeforeItCuts(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	dc := gg.NewContext(10, 10)
	smallest := quoteStyles[len(quoteStyles)-1]
	tests := []struct {
		name  string
		words int
		want  func(st textStyle, lines, whole int) bool
	}{
		{"short text is large", 5, func(st textStyle, lines, whole int) bool { return st == quoteStyles[0] && lines == whole }},
		{"longer text is smaller but whole", 30, func(st textStyle, lines, whole int) bool { return st != quoteStyles[0] && lines == whole }},
		{"too long text is cut", 200, func(st textStyle, lines, whole int) bool { return st == smallest && lines < whole }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := strings.Repeat("слово ", tt.words)
			st, lines := r.fitText(dc, s, fontRegular, 700, 126, quoteStyles)
			whole := len(r.wrap(dc, s, fontRegular, st.size, 700))
			if !tt.want(st, lines, whole) || st.blockH(lines) > 126 {
				t.Errorf("style %+v, %d of %d lines, %.0f px high", st, lines, whole, st.blockH(lines))
			}
		})
	}
}

func TestAgo(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for age, want := range map[time.Duration]string{
		-time.Minute:     "",
		30 * time.Second: "только что",
		40 * time.Minute: "40 мин назад",
		5 * time.Hour:    "5 ч назад",
		48 * time.Hour:   "22 декабря",
	} {
		if got := r.ago(now, now.Add(-age)); got != want {
			t.Errorf("ago(%v) = %q, want %q", age, got, want)
		}
	}
	if got := r.ago(now, time.Time{}); got != "" {
		t.Errorf("unknown time = %q", got)
	}
}
