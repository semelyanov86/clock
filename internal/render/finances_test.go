package render

import (
	"slices"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// TestBodyPages pins the rotation order: the finances come third, right after
// the markets, and the opt-in pages are left out until they have data.
func TestBodyPages(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	finances := model.Finances{Freshness: model.Freshness{Updated: now}}
	usage := model.ProviderUsage{Primary: model.UsageWindow{Valid: true}}
	tests := []struct {
		name string
		snap model.Snapshot
		want []bodyPage
	}{
		{"base", model.Snapshot{}, []bodyPage{bodyPortfolio, bodyMarkets, bodyInfo}},
		{"finances", model.Snapshot{Finances: finances}, []bodyPage{bodyPortfolio, bodyMarkets, bodyFinances, bodyInfo}},
		{"usage", model.Snapshot{Claude: usage}, []bodyPage{bodyPortfolio, bodyMarkets, bodyInfo, bodyAILimits}},
		{"all", model.Snapshot{Finances: finances, Claude: usage},
			[]bodyPage{bodyPortfolio, bodyMarkets, bodyFinances, bodyInfo, bodyAILimits}},
		{"photo", model.Snapshot{Claude: usage, Photo: photoOf(4, 3)},
			[]bodyPage{bodyPortfolio, bodyMarkets, bodyInfo, bodyAILimits, bodyPhoto}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := bodyPages(tt.snap); !slices.Equal(got, tt.want) {
				t.Errorf("bodyPages() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestSpendColor pins that growing spending is the bad (red) direction.
func TestSpendColor(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		d    model.Delta
		want string
	}{
		{"more", model.Delta{Abs: 10, Pct: 5}, theme.down},
		{"less", model.Delta{Abs: -10, Pct: -5}, theme.up},
		{"same", model.Delta{}, theme.flat},
		{"more than nothing", model.Delta{Abs: 10, PctMissing: true}, theme.down},
	}
	for _, tt := range tests {
		if got := spendColor(tt.d); got != tt.want {
			t.Errorf("%s: spendColor() = %s, want %s", tt.name, got, tt.want)
		}
	}
}

func TestPeriodLabel(t *testing.T) {
	t.Parallel()
	day := func(m time.Month, d int) time.Time { return time.Date(2026, m, d, 0, 0, 0, 0, time.UTC) }
	if got := periodLabel(model.Period{From: day(12, 1), To: day(12, 22)}); got != "1–22 декабря" {
		t.Errorf("period = %q", got)
	}
	if got := periodLabel(model.Period{From: day(1, 1), To: day(1, 1)}); got != "1 января" {
		t.Errorf("first day = %q", got)
	}
}

func TestCapitalize(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": "", "сберегательный счёт": "Сберегательный счёт", "Revolut": "Revolut", "ёлка": "Ёлка"} {
		if got := capitalize(in); got != want {
			t.Errorf("capitalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFormatMoneyNegative(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		v        float64
		currency string
		want     string
	}{
		{-1210.4, "€", "−€1 210.40"},
		{1210.4, "€", "€1 210.40"},
		{-1210.4, "₽", "−1 210.40 ₽"},
	} {
		if got := formatMoney(tt.v, tt.currency, 2); got != tt.want {
			t.Errorf("formatMoney(%v, %s) = %q, want %q", tt.v, tt.currency, got, tt.want)
		}
	}
}
