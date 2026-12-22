package render

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

func newTestRenderer(t testing.TB) *Renderer {
	t.Helper()
	r, err := New("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestThemeColoursParse(t *testing.T) {
	t.Parallel()
	v := reflect.ValueOf(theme)
	for i := range v.NumField() {
		hex := v.Field(i).String()
		c := parseHex(hex)
		if want := strings.ToUpper(strings.TrimPrefix(hex, "#")); strings.ToUpper(
			strconv.FormatUint(uint64(c.R)<<16|uint64(c.G)<<8|uint64(c.B)|1<<24, 16)[1:]) != want {
			t.Errorf("theme.%s = %q parsed as %+v", v.Type().Field(i).Name, hex, c)
		}
	}
	for _, bad := range []string{"", "#12345", "#GGGGGG", "#1234567", "red"} {
		if got := parseHex(bad); got != (color.NRGBA{A: 255}) {
			t.Errorf("parseHex(%q) = %+v, want opaque black", bad, got)
		}
	}
}

// TestHumanizeUntil pins D29: whole minutes are not inflated.
func TestHumanizeUntil(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	tests := map[time.Duration]string{
		time.Second:                     "сброс через 1м",
		59 * time.Second:                "сброс через 1м",
		60 * time.Second:                "сброс через 1м",
		61 * time.Second:                "сброс через 2м",
		300 * time.Second:               "сброс через 5м",
		3599 * time.Second:              "сброс через 1ч 00м",
		3600 * time.Second:              "сброс через 1ч 00м",
		3601 * time.Second:              "сброс через 1ч 01м",
		2*time.Hour + 30*time.Minute:    "сброс через 2ч 30м",
		25*time.Hour + 10*time.Minute:   "сброс через 1д 1ч",
		0:                               "сброс скоро",
		-time.Minute:                    "сброс скоро",
		23*time.Hour + 59*time.Minute:   "сброс через 23ч 59м",
		23*time.Hour + 3599*time.Second: "сброс через 24ч 00м",
	}
	for d, want := range tests {
		if got := humanizeUntil(now, now.Add(d)); got != want {
			t.Errorf("humanizeUntil(+%v) = %q, want %q", d, got, want)
		}
	}
	if got := humanizeUntil(now, time.Time{}); got != "" {
		t.Errorf("unknown reset = %q", got)
	}
}

// TestRotationShowsEveryItem pins D26: over enough frames every headline and
// quote reaches the info page, with and without the AI page.
func TestRotationShowsEveryItem(t *testing.T) {
	t.Parallel()
	for _, pages := range []int{3, 4} {
		for n := 1; n <= 20; n++ {
			seen := map[int]bool{}
			for frame := range pages * n * 2 {
				page, turn := rotation(frame, pages)
				if page == 2 {
					seen[cycleIndex(turn, n)] = true
				}
			}
			if len(seen) != n {
				t.Errorf("pages=%d items=%d: shown %d distinct items", pages, n, len(seen))
			}
		}
	}
	if p, turn := rotation(-1, 3); p != 2 || turn != -1 {
		t.Errorf("rotation(-1,3) = %d,%d", p, turn)
	}
}

// TestFitIsBoundedAndCorrect pins D27.
func TestFitIsBoundedAndCorrect(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	dc := gg.NewContext(10, 10)

	if got := r.fit(dc, "AAPL", fontRegular, 20, 330); got != "AAPL" {
		t.Errorf("short text changed: %q", got)
	}
	for _, s := range []string{strings.Repeat("g", 100_000), strings.Repeat("ж", 100_000), strings.Repeat("word ", 20_000)} {
		start := time.Now()
		got := r.fit(dc, s, fontRegular, 20, 330)
		if took := time.Since(start); took > time.Second {
			t.Errorf("fit of %d bytes took %v", len(s), took)
		}
		if !strings.HasSuffix(got, "…") || r.measure(dc, got, fontRegular, 20) > 330 {
			t.Errorf("fit result %q (%.0fpx)", got, r.measure(dc, got, fontRegular, 20))
		}
		// The result is the longest fitting prefix: one more rune overflows.
		prefix := strings.TrimSuffix(got, "…")
		next := clipRunes(s, len([]rune(prefix))+1)
		if r.measure(dc, strings.TrimRight(next, " ")+"…", fontRegular, 20) <= 330 && !strings.HasSuffix(next, " ") {
			t.Errorf("fit cut too early: %q", got)
		}
	}
	if got := r.fit(dc, "WWWW", fontRegular, 20, 1); got != "…" {
		t.Errorf("nothing fits: %q", got)
	}
	// A string just over the rune cap is still marked as cut.
	long := strings.Repeat("i", maxFitRunes+5)
	if got := r.fit(dc, long, fontRegular, 10, 5000); !strings.HasSuffix(got, "…") {
		t.Errorf("clipped text lost its ellipsis: %q", got)
	}
}

func TestClipRunes(t *testing.T) {
	t.Parallel()
	if got := clipRunes("привет", 3); got != "при" {
		t.Errorf("clipRunes = %q", got)
	}
	if got := clipRunes("ok", 5); got != "ok" {
		t.Errorf("clipRunes = %q", got)
	}
}

// TestQuoteNeverOverlapsItsAuthor pins D28 for 4-, 5- and 6-row months.
func TestQuoteNeverOverlapsItsAuthor(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	dc := gg.NewContext(10, 10)
	body := bodyArea(426)
	months := map[string]time.Time{
		"4 rows (Feb 2021)": time.Date(2021, 2, 10, 12, 0, 0, 0, time.UTC),
		"5 rows (Dec 2026)": time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC),
		"6 rows (Aug 2026)": time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC),
	}
	wantRows := map[string]int{"4 rows (Feb 2021)": 4, "5 rows (Dec 2026)": 5, "6 rows (Aug 2026)": 6}
	quotes := []model.Quote{
		{Text: "Short.", Author: "Example Author"},
		{Text: strings.Repeat("ggg yyy ", 40), Author: "Example Author With A Long Name"},
		{Text: strings.Repeat("g", 400), Author: "A"},
		{Text: strings.Repeat("word ", 60)},
	}
	for name, month := range months {
		if got := calendarRows(month); got != wantRows[name] {
			t.Fatalf("%s: calendarRows = %d", name, got)
		}
		panel := quotePanel(body, month)
		for _, q := range quotes {
			lay := r.layoutQuote(dc, q, panel)
			textTop := lay.top + 0.9*lay.size - 0.8*lay.size // ascent of the first line
			textBottom := lay.lastBase + 0.25*lay.size       // descenders of the last
			if textTop < panel.y+8 || textBottom > panel.y+panel.h-8 {
				t.Errorf("%s %q: text %0.f–%0.f outside panel %0.f–%0.f", name, q.Author, textTop, textBottom, panel.y, panel.y+panel.h)
			}
			if !lay.hasAuthor {
				continue
			}
			authorTop := lay.authorY - 0.6*quoteAuthorSize
			authorBottom := lay.authorY + 0.3*quoteAuthorSize
			if authorTop <= textBottom {
				t.Errorf("%s %q: author top %.1f overlaps text bottom %.1f", name, q.Author, authorTop, textBottom)
			}
			if authorBottom > panel.y+panel.h-4 {
				t.Errorf("%s %q: author %.1f below panel end %.1f", name, q.Author, authorBottom, panel.y+panel.h)
			}
		}
	}
}

// TestRenderStates renders the pages in the states D18/D19/D21 introduced;
// set CLOCK_RENDER_PREVIEW_DIR to keep the frames for a visual check.
func TestRenderStates(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	now := time.Date(2026, 8, 15, 12, 0, 0, 0, time.UTC) // six-row month
	long := strings.Repeat("Очень длинное название позиции ", 40)

	stale := model.SampleSnapshot(now)
	stale.Weather.Stale = true
	stale.Portfolio.Stale = true
	stale.Finances.Stale = true
	stale.ETFs[0].Stale = true
	stale.Brent.Stale = true
	stale.FX[1].Stale = true
	stale.NewsStale = true
	stale.Claude.Stale = true

	partial := model.SampleSnapshot(now)
	partial.Portfolio = model.Portfolio{}
	partial.Finances.Accounts = nil
	partial.ETFs[1] = model.Instrument{Symbol: "NEVER", Name: "NEVER"}
	partial.Brent = model.Instrument{Symbol: "BRENT", Name: "Brent Crude"}
	partial.Weather = model.Weather{}
	partial.FX = append(partial.FX[:1], model.Instrument{Symbol: "EUR/USD", Name: "Евро", Currency: "$", Last: 1.17,
		Freshness: model.Freshness{Updated: now}})

	longText := model.SampleSnapshot(now)
	longText.Portfolio.Positions[0].Name = long
	longText.Portfolio.Positions[0].Symbol = strings.Repeat("X", 300)
	longText.ETFs[0].Name = long
	longText.Finances.Accounts[0].Name = long
	longText.Finances.Accounts[1].Balance = -123456789012.34
	longText.Finances.Spent = 123456789012.34
	for range 30 { // more accounts than the panel has rows
		longText.Finances.Accounts = append(longText.Finances.Accounts, model.Account{Name: "Счёт", Currency: "€"})
	}
	longText.News = []model.NewsItem{{Title: strings.Repeat("Заголовок новости без конца ", 200)}}
	longText.Quotes = []model.Quote{{Text: strings.Repeat("Длинная цитата ", 300), Author: long}}
	longText.Weather.City = long

	old := model.SampleSnapshot(now)
	old.Generated = now.Add(25 * time.Hour) // every block is older than a day

	noDelta := model.SampleSnapshot(now)
	noDelta.Portfolio.TotalDeltaKnown = false
	noDelta.Portfolio.TotalCurrency = "$"
	for i := range noDelta.Portfolio.Positions {
		noDelta.Portfolio.Positions[i].Weight = 0
	}

	// The review's D16/D18 and D25 findings: a change the source did not
	// report, and a Codex answer with only its 5-hour window.
	unknown := model.SampleSnapshot(now)
	unknown.ETFs[0].Delta = model.Delta{PctMissing: true, AbsMissing: true}
	unknown.ETFs[1].Delta = model.Delta{Abs: 0.4, PctMissing: true}
	unknown.Finances.Accounts[0].Delta = model.Delta{PctMissing: true, AbsMissing: true}
	unknown.Finances.SpentDelta = model.Delta{Abs: 3565.70, PctMissing: true}
	unknown.Finances.Balance = -210.4
	unknown.FX[0].Delta = model.Delta{Abs: -1.25, PctMissing: true}
	unknown.Brent.Delta = model.Delta{PctMissing: true, AbsMissing: true}
	unknown.Codex.Primary = model.UsageWindow{Valid: true, Utilization: 0.42, Duration: 5 * time.Hour, ResetAt: now.Add(2 * time.Hour)}
	unknown.Codex.Secondary = model.UsageWindow{}

	snaps := map[string]model.Snapshot{
		"unknown":  unknown,
		"empty":    {Generated: now},
		"stale":    stale,
		"partial":  partial,
		"long":     longText,
		"expired":  old,
		"no-delta": noDelta,
		"sample":   model.SampleSnapshot(now),
	}
	outDir := os.Getenv("CLOCK_RENDER_PREVIEW_DIR")
	// The first frame also draws the backdrop and loads the fonts, once per
	// renderer; keep that out of the per-frame time limit below, which it
	// overran on a busy CI runner.
	if _, err := r.Render(model.SampleSnapshot(now), 0); err != nil {
		t.Fatal(err)
	}
	for name, snap := range snaps {
		for frame := range bodyPages(snap) {
			start := time.Now()
			data, err := r.Render(snap, frame)
			if err != nil {
				t.Fatalf("%s frame %d: %v", name, frame, err)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("%s frame %d took %v", name, frame, took)
			}
			if len(data) > maxJPEGBytes {
				t.Errorf("%s frame %d: %d bytes", name, frame, len(data))
			}
			if _, err := jpeg.DecodeConfig(bytes.NewReader(data)); err != nil {
				t.Fatalf("%s frame %d: %v", name, frame, err)
			}
			if outDir != "" {
				if err := os.WriteFile(filepath.Join(outDir, name+"-"+strconv.Itoa(frame)+".jpg"), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestFresh(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	if fresh(model.Freshness{}, now) || !fresh(model.Freshness{Updated: now}, now) ||
		fresh(model.Freshness{Updated: now.Add(-25 * time.Hour)}, now) {
		t.Error("fresh")
	}
}

// TestBackgroundCacheIsExactAndIsolated pins R05: the cached backdrop equals a
// freshly drawn one, and drawing on a frame never leaks into the next.
func TestBackgroundCacheIsExactAndIsolated(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	dc := gg.NewContext(CanvasW, CanvasH)
	r.drawBackground(dc)
	want := imageRGBA(dc.Image())

	first := r.background()
	if !bytes.Equal(first.Pix, want.Pix) {
		t.Fatal("cached background differs from a fresh drawing")
	}
	for i := range first.Pix {
		first.Pix[i] = 0xFF
	}
	if second := r.background(); !bytes.Equal(second.Pix, want.Pix) {
		t.Fatal("a frame's drawing leaked into the cache")
	}

	snap := model.SampleSnapshot(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
	a, err := r.Render(snap, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.Render(snap, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("rendering is not deterministic")
	}

	nrgba := image.NewNRGBA(image.Rect(0, 0, 2, 2))
	if got := imageRGBA(nrgba); got.Bounds() != nrgba.Bounds() {
		t.Error("imageRGBA conversion")
	}
}

func noiseImage(size int, seed uint64) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	rnd := rand.New(rand.NewPCG(seed, seed))
	for i := range img.Pix {
		img.Pix[i] = uint8(rnd.UintN(256))
	}
	return img
}

// wantEncoding is the reference policy: the first quality step within the
// soft budget, else the last (smallest) one within the hard limit.
func wantEncoding(t *testing.T, img image.Image) []byte {
	t.Helper()
	var underMax []byte
	for _, q := range []int{92, 88, 82, 75, 68, 60} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: q}); err != nil {
			t.Fatal(err)
		}
		if buf.Len() <= targetJPEGBytes {
			return buf.Bytes()
		}
		if buf.Len() <= maxJPEGBytes {
			underMax = buf.Bytes()
		}
	}
	return underMax
}

func TestEncodeJPEGBudget(t *testing.T) {
	t.Parallel()
	for _, size := range []int{100, 400, 600, 800} {
		img := noiseImage(size, uint64(size))
		got, err := encodeJPEG(img)
		want := wantEncoding(t, img)
		if want == nil {
			if err == nil {
				t.Errorf("%dpx: accepted %d bytes over the hard limit", size, len(got))
			}
			continue
		}
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("%dpx: got %d bytes (%v), want %d", size, len(got), err, len(want))
		}
	}
	if _, err := encodeJPEG(noiseImage(1200, 7)); err == nil {
		t.Error("an image over the hard limit at every quality was accepted")
	}
}

func TestFontFaceCacheAndFallback(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	a := r.fonts.face(fontBold, 20)
	if b := r.fonts.face(fontBold, 20.04); a != b {
		t.Error("sizes equal at 0.1px resolution are not shared")
	}
	if r.fonts.fallback == nil {
		t.Error("no fallback face")
	}
}
