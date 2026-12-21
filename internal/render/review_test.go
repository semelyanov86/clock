package render

import (
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// TestDeltaChipNeverInventsAFlatDay pins the review's D16/D18 finding.
func TestDeltaChipNeverInventsAFlatDay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    model.Delta
		want string
	}{
		{"both reported", model.Delta{Abs: 1.2, Pct: 0.5}, "▲ +0.50%"},
		{"reported flat day", model.Delta{}, "• 0.00%"},
		{"only absolute, up", model.Delta{Abs: 0.4, PctMissing: true}, "▲ +€0.40"},
		{"only absolute, down", model.Delta{Abs: -0.4, PctMissing: true}, "▼ −€0.40"},
		{"nothing reported", model.Delta{PctMissing: true, AbsMissing: true}, "• —"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := deltaChip(tt.d, "€"); got != tt.want {
				t.Errorf("deltaChip(%+v) = %q, want %q", tt.d, got, tt.want)
			}
		})
	}
	if got := formatSignedAbs(model.Delta{AbsMissing: true}, "€", 2); got != "—" {
		t.Errorf("missing absolute = %q", got)
	}
}

// TestCodexSlotShowsTheWindowItHas pins the review's D25 finding.
func TestCodexSlotShowsTheWindowItHas(t *testing.T) {
	t.Parallel()
	five := model.UsageWindow{Valid: true, Utilization: 0.2, Duration: 5 * time.Hour}
	week := model.UsageWindow{Valid: true, Utilization: 0.6, Duration: 7 * 24 * time.Hour}
	tests := []struct {
		name      string
		u         model.ProviderUsage
		wantTitle string
		wantValid bool
	}{
		{"weekly preferred", model.ProviderUsage{Primary: five, Secondary: week}, "НЕДЕЛЯ", true},
		{"5-hour only", model.ProviderUsage{Primary: five}, "5 ЧАСОВ", true},
		{"nothing", model.ProviderUsage{}, "НЕДЕЛЯ", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := codexSlot(tt.u)
			if s.title != tt.wantTitle || s.window.Valid != tt.wantValid {
				t.Errorf("slot = %q valid %v, want %q valid %v", s.title, s.window.Valid, tt.wantTitle, tt.wantValid)
			}
		})
	}
}
