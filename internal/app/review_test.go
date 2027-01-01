package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
)

// TestUnreadableScreenIsAskedAgain pins the review's D03 finding: a failed read
// of the dial on screen keeps the resync pending, so the next frame asks again
// instead of trusting the guess.
func TestUnreadableScreenIsAskedAgain(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{onScreen: 555, failCurrent: true}
	a := pinnedApp(dev)
	if err := a.pushFrame(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	if !a.resync {
		t.Fatal("resync cleared although the read failed")
	}
	dev.mu.Lock()
	dev.failCurrent = false
	dev.mu.Unlock()
	if err := a.pushFrame(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if a.resync || dev.currentReads != 2 {
		t.Errorf("resync = %v after %d reads, want cleared after the second read", a.resync, dev.currentReads)
	}
	// Frame 0 guessed 555 (a no-op, 555 was shown); frame 1 read the screen and
	// switched to 556.
	if want := []int{555, 556}; !slices.Equal(dev.patchIDs, want) || dev.onScreen != 556 {
		t.Errorf("patched %v, on screen %d", dev.patchIDs, dev.onScreen)
	}
}

// TestScreenMarkerSurvivesRestart pins the review's D02 finding: a recovery
// whose "on" never got through is finished by the next process.
func TestScreenMarkerSurvivesRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
		ClockTZ:   "UTC",
		Intervals: config.Intervals{Frame: time.Hour},
		StateDir:  dir,
	}
	marker := filepath.Join(dir, screenMarkerName)

	// First process: the device takes "off", then the tunnel drops.
	dead := &fakeDevice{failPatchTimes: 1 << 30, failOnTimes: 1 << 30}
	first := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dead})
	first.recoverAfter, first.recoverPause = 1, time.Millisecond
	_, _ = first.pushAndMaybeRecover(t.Context(), 0, 0)
	first.restoreScreen(t.Context())
	if !slices.Equal(dead.onoffs, []bool{false}) {
		t.Fatalf("first run on/off = %v, want only the off", dead.onoffs)
	}
	if info, err := os.Stat(marker); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("marker after an unconfirmed on: %v %v", info, err)
	}

	// Second process: a working device; "on" goes out before anything else.
	dev := &fakeDevice{}
	second := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- second.Run(ctx) }()
	waitFor(t, func() bool {
		dev.mu.Lock()
		defer dev.mu.Unlock()
		return dev.selects > 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(dev.onoffs) == 0 || !dev.onoffs[0] {
		t.Errorf("second run on/off = %v, want an on first", dev.onoffs)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("marker still present after a confirmed on: %v", err)
	}
}

// TestNoStateDirKeepsTheMarkerInMemory: without a state directory nothing is
// written, and the in-memory flag still drives the retries.
func TestNoStateDirKeepsTheMarkerInMemory(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{failPatchTimes: 1 << 30, failOnTimes: 1}
	a := pinnedApp(dev)
	a.recoverAfter = 1
	_, _ = a.pushAndMaybeRecover(t.Context(), 0, 0)
	if !a.screenOffPending || a.screenMarker() != "" {
		t.Fatalf("pending = %v marker = %q", a.screenOffPending, a.screenMarker())
	}
	a.restoreScreen(t.Context())
	if a.screenOffPending {
		t.Error("on not confirmed at shutdown")
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
}

// stoppingRenderer cancels the run while rendering the given frame and then
// lingers, so a tick is pending together with the shutdown.
type stoppingRenderer struct {
	renders atomic.Int32
	stopAt  int32
	cancel  context.CancelFunc
}

func (r *stoppingRenderer) Render(model.Snapshot, int) (render.Frame, error) {
	if r.renders.Add(1) == r.stopAt {
		r.cancel()
		time.Sleep(5 * time.Millisecond)
	}
	return testFrame, nil
}

// TestNoFrameAfterShutdown pins the review's D02/D07 finding: once the
// shutdown began, a pending tick must not start another frame. The race is
// decided by select at random, so the scenario is repeated.
func TestNoFrameAfterShutdown(t *testing.T) {
	t.Parallel()
	for range 30 {
		ctx, cancel := context.WithCancel(t.Context())
		rnd := &stoppingRenderer{stopAt: 2, cancel: cancel}
		cfg := config.Config{
			Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
			ClockTZ:   "UTC",
			Intervals: config.Intervals{Frame: time.Millisecond},
		}
		a := New(cfg, testLogger(), Deps{Renderer: rnd, Device: &fakeDevice{}})
		if err := a.Run(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		if n := rnd.renders.Load(); n != 2 {
			t.Fatalf("rendered %d frames, want 2: a tick started a frame after the shutdown", n)
		}
	}
}

// TestReadinessHasABudget pins the review's R07 finding: a first frame slower
// than the budget is reported as degraded on time, and only once.
func TestReadinessHasABudget(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{patchDelay: 200 * time.Millisecond}
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
		ClockTZ:   "UTC",
		Intervals: config.Intervals{Frame: time.Hour},
	}
	var (
		mu    sync.Mutex
		ready []string
		at    time.Duration
	)
	start := time.Now()
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev, Ready: func(s string) {
		mu.Lock()
		ready = append(ready, s)
		at = time.Since(start)
		mu.Unlock()
	}})
	a.readyBudget = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	waitFor(t, func() bool {
		dev.mu.Lock()
		defer dev.mu.Unlock()
		return dev.selects > 0
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ready) != 1 || !strings.Contains(ready[0], "first frame still pending") {
		t.Fatalf("ready = %q, want one degraded notice", ready)
	}
	if at >= 200*time.Millisecond {
		t.Errorf("readiness sent after %v, want it before the slow first frame finished", at)
	}
}

// TestFollowScheduleNeverSkipsAPointItOverran pins the review's R02 finding
// with a synthetic schedule of one point every period.
func TestFollowScheduleNeverSkipsAPointItOverran(t *testing.T) {
	t.Parallel()
	const period = 100 * time.Millisecond
	base := time.Now().Round(0)
	next := func(t time.Time) (time.Duration, int) {
		k := int(t.Sub(base)/period) + 1
		return base.Add(time.Duration(k) * period).Sub(t), k
	}

	t.Run("a start-up correction past the first point", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var applied []int
		start := base.Add(period / 2) // the first point is at 1×period
		time.Sleep(time.Until(base.Add(period + period/5)))
		followSchedule(ctx, start, next, func(time.Time, int) {}, func(p int, _ time.Time) {
			applied = append(applied, p)
			cancel()
		})
		if !slices.Equal(applied, []int{1}) {
			t.Errorf("applied %v, want the overrun point 1 right away", applied)
		}
	})

	t.Run("a stall over several points applies only the latest", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var applied []int
		followSchedule(ctx, base, next, func(time.Time, int) {}, func(p int, until time.Time) {
			applied = append(applied, p)
			switch len(applied) {
			case 1:
				time.Sleep(time.Until(until.Add(period + period/2))) // past points 2 and 3's start
			default:
				cancel()
			}
		})
		if len(applied) != 2 || applied[0] != 1 || applied[1] != 3 {
			t.Errorf("applied %v, want [1 3]", applied)
		}
	})
}

// TestDeviceCtxEndsAtTheNextPoint pins the bound on read-backs and start-up
// reads: never past the point that takes over.
func TestDeviceCtxEndsAtTheNextPoint(t *testing.T) {
	t.Parallel()
	a := pinnedApp(&fakeDevice{})
	until := time.Now().Add(50 * time.Millisecond)
	ctx, cancel := a.deviceCtx(t.Context(), until)
	defer cancel()
	if d, ok := ctx.Deadline(); !ok || !d.Equal(until) {
		t.Errorf("deadline = %v, want %v", d, until)
	}
	ctx2, cancel2 := a.deviceCtx(t.Context(), time.Time{})
	defer cancel2()
	if d, ok := ctx2.Deadline(); !ok || time.Until(d) > a.cfg.Device.Timeout {
		t.Errorf("deadline without a point = %v", d)
	}
}

type failingQuotes struct{}

func (failingQuotes) Quotes(context.Context, []string) (map[string]model.Instrument, error) {
	return nil, errors.New("gateway down")
}

// TestMarketCardsExistWhenTheFirstRoundFails pins the review's D19 finding.
func TestMarketCardsExistWhenTheFirstRoundFails(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Freedom: config.Freedom{
		ETFSymbols: []string{"A.EU", "B.EU"}, BrentSymbol: "BRNT.EU", FXSymbols: []string{"EUR/RUR"},
	}}
	a := New(cfg, testLogger(), Deps{Quotes: failingQuotes{}})
	a.doMarkets(t.Context())
	snap := a.Snapshot(time.Now())
	if len(snap.ETFs) != 2 || len(snap.FX) != 1 || snap.ETFs[1].Symbol != "B.EU" || snap.FX[0].Symbol != "EUR/RUB" {
		t.Fatalf("cards = %+v / %+v", snap.ETFs, snap.FX)
	}
	if snap.ETFs[0].Available() || snap.Brent.Available() {
		t.Error("placeholder shown as data")
	}
}

// TestDayOldNewsAndUsageAreHidden pins the review's D19/D20 finding: past
// MaxDataAge, headlines and AI limits disappear instead of staying on screen
// with a stale marker; the quote of the day is exempt.
func TestDayOldNewsAndUsageAreHidden(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	s := newStore(config.Intervals{News: time.Minute, Claude: time.Minute})
	s.setNews([]model.NewsItem{{Title: "a"}}, t0)
	s.setQuotes([]model.Quote{{Text: "q"}})
	s.setClaude(model.ProviderUsage{Updated: t0, Primary: model.UsageWindow{Valid: true, Utilization: 0.3}})

	recent := s.snapshot(t0.Add(2 * time.Hour))
	if len(recent.News) != 1 || !recent.NewsStale || !recent.Claude.Available() || !recent.Claude.Stale {
		t.Errorf("2h old: news %v stale %v, claude %+v", recent.News, recent.NewsStale, recent.Claude)
	}
	old := s.snapshot(t0.Add(model.MaxDataAge + time.Minute))
	if len(old.News) != 0 || old.NewsStale || old.Claude.Available() {
		t.Errorf("day old: news %v stale %v, claude %+v", old.News, old.NewsStale, old.Claude)
	}
	if len(old.Quotes) != 1 {
		t.Error("the quote of the day was dropped")
	}
}
