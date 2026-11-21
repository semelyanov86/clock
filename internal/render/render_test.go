package render

import (
	"bytes"
	"image/jpeg"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

func TestRenderProducesValidJPEG(t *testing.T) {
	t.Parallel()

	r, err := New("Europe/Berlin")
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	now := time.Date(2026, 6, 7, 14, 32, 0, 0, time.UTC)
	claudeOnly := model.SampleSnapshot(now)
	claudeOnly.Codex = model.ProviderUsage{}
	claudeOnly.Antigravity = model.ProviderUsage{}
	codexOnly := model.SampleSnapshot(now)
	codexOnly.Claude = model.ProviderUsage{}
	codexOnly.Antigravity = model.ProviderUsage{}
	codexOnly.Codex.Primary = model.UsageWindow{}
	antigravityStale := model.SampleSnapshot(now)
	antigravityStale.Claude = model.ProviderUsage{}
	antigravityStale.Codex = model.ProviderUsage{}
	antigravityStale.Antigravity.Stale = true
	antigravityStale.Antigravity.Primary = model.UsageWindow{}
	snaps := map[string]model.Snapshot{
		"all providers":          model.SampleSnapshot(now),
		"Claude only":            claudeOnly,
		"Codex only":             codexOnly,
		"Antigravity stale only": antigravityStale,
		"empty":                  {Generated: now}, // no data must not panic
	}
	for name, snap := range snaps {
		pageCount := numPages
		if hasUsage(snap) {
			pageCount++
		}
		for frame := 0; frame < pageCount; frame++ {
			data, err := r.Render(snap, frame)
			if err != nil {
				t.Fatalf("%s frame %d: %v", name, frame, err)
			}
			if len(data) == 0 || len(data) > maxJPEGBytes {
				t.Errorf("%s frame %d: size %d out of bounds (max %d)", name, frame, len(data), maxJPEGBytes)
			}
			if len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
				t.Errorf("%s frame %d: not a JPEG", name, frame)
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
			if err != nil {
				t.Fatalf("%s frame %d: decode config: %v", name, frame, err)
			}
			if cfg.Width != CanvasW || cfg.Height != CanvasH {
				t.Errorf("%s frame %d: dims %dx%d, want %dx%d", name, frame, cfg.Width, cfg.Height, CanvasW, CanvasH)
			}
		}
	}
}

func TestHasUsage(t *testing.T) {
	t.Parallel()

	valid := model.ProviderUsage{Secondary: model.UsageWindow{Utilization: 0.1, Valid: true}}
	tests := []struct {
		name string
		snap model.Snapshot
		want bool
	}{
		{name: "no providers", snap: model.Snapshot{}, want: false},
		{name: "Claude", snap: model.Snapshot{Claude: valid}, want: true},
		{name: "Codex", snap: model.Snapshot{Codex: valid}, want: true},
		{name: "Antigravity", snap: model.Snapshot{Antigravity: valid}, want: true},
		{name: "stale without windows", snap: model.Snapshot{Antigravity: model.ProviderUsage{Stale: true}}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := hasUsage(tt.snap); got != tt.want {
				t.Errorf("hasUsage() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCycleIndex(t *testing.T) {
	t.Parallel()
	tests := []struct {
		frame, n, want int
	}{
		{0, 3, 0}, {1, 3, 1}, {3, 3, 0}, {4, 3, 1},
		{-1, 3, 2}, {0, 0, 0}, {5, 1, 0},
	}
	for _, tt := range tests {
		if got := cycleIndex(tt.frame, tt.n); got != tt.want {
			t.Errorf("cycleIndex(%d,%d) = %d, want %d", tt.frame, tt.n, got, tt.want)
		}
	}
}

func TestRoundTemp(t *testing.T) {
	t.Parallel()
	tests := map[float64]string{
		18.1: "18°", 18.6: "19°", -2.4: "-2°", -2.6: "-3°", 0: "0°",
	}
	for in, want := range tests {
		if got := roundTemp(in); got != want {
			t.Errorf("roundTemp(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatWind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   float64
		want string
	}{
		{name: "round up", in: 13.9, want: "14 км/ч"},
		{name: "round down", in: 4.3, want: "4 км/ч"},
		{name: "calm", in: 0, want: "0 км/ч"},
		{name: "invalid", in: -1, want: "—"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatWind(tt.in); got != tt.want {
				t.Errorf("formatWind(%v) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
