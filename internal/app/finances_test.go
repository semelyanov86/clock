package app

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
)

type fakeFinances struct {
	f   model.Finances
	err error
}

func (s *fakeFinances) Fetch(context.Context) (model.Finances, error) { return s.f, s.err }

// TestDoFinances: a fetch fills the page, a failed refresh keeps the figures
// flagged as stale, and the store shares no slices with either side.
func TestDoFinances(t *testing.T) {
	t.Parallel()
	src := &fakeFinances{err: errors.New("down")}
	a := New(config.Config{Intervals: config.Intervals{Finances: 10 * time.Minute}}, slog.New(slog.DiscardHandler), Deps{Finances: src})
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	a.doFinances(t.Context())
	if f := a.Snapshot(now).Finances; f.Available() || f.Stale {
		t.Fatalf("nothing fetched yet, got %+v", f)
	}

	src.f, src.err = model.Finances{Balance: 12.5, Accounts: []model.Account{{Name: "Giro"}}}, nil
	a.doFinances(t.Context())
	src.f.Accounts[0].Name = "changed by the source"
	f := a.Snapshot(now).Finances
	if !f.Available() || f.Stale || f.Balance != 12.5 || f.Accounts[0].Name != "Giro" {
		t.Fatalf("after a fetch: %+v", f)
	}
	f.Accounts[0].Name = "changed by the renderer"

	if !a.Snapshot(now.Add(31 * time.Minute)).Finances.Stale {
		t.Error("figures older than three intervals are not stale")
	}
	src.err = errors.New("down")
	a.doFinances(t.Context())
	f = a.Snapshot(now).Finances
	if !f.Stale || f.Balance != 12.5 || f.Accounts[0].Name != "Giro" {
		t.Errorf("after a failed refresh: %+v", f)
	}

	// Without a configured server nothing is fetched and the page stays out.
	off := New(config.Config{}, slog.New(slog.DiscardHandler), Deps{})
	off.doFinances(t.Context())
	if off.Snapshot(now).Finances.Available() {
		t.Error("finances without a source")
	}
}
