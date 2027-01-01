package render

import (
	"strings"
	"testing"
	"time"

	"github.com/fogleman/gg"

	"github.com/semelyanov86/clock/internal/model"
)

// BenchmarkRender measures one full frame (draw + JPEG encode) per page on the
// synthetic sample snapshot. Network and device time are excluded.
func BenchmarkRender(b *testing.B) {
	r, err := New("Europe/Berlin")
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	snap := model.SampleSnapshot(time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC))
	pages := []string{"portfolio", "markets", "finances", "info", "ai", "photo"}
	for frame, name := range pages {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			var size int
			for b.Loop() {
				out, err := r.Render(snap, frame)
				data := out.JPEG
				if err != nil {
					b.Fatalf("Render: %v", err)
				}
				size = len(data)
			}
			b.ReportMetric(float64(size), "jpeg-bytes")
		})
	}
}

// BenchmarkFit measures ellipsis truncation of long single-line labels, which
// may come from external API fields.
func BenchmarkFit(b *testing.B) {
	r, err := New("Europe/Berlin")
	if err != nil {
		b.Fatalf("New: %v", err)
	}
	dc := gg.NewContext(CanvasW, 100)
	for _, tc := range []struct {
		name string
		s    string
	}{
		{"latin-2048", strings.Repeat("g", 2048)},
		{"cyrillic-2048", strings.Repeat("ж", 2048)},
		{"latin-256", strings.Repeat("g", 256)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = r.fit(dc, tc.s, fontRegular, 20, 330)
			}
		})
	}
}
