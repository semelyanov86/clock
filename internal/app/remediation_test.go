package app

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/divoom"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
)

// pinnedApp returns an app with both dials pinned to 555/556.
func pinnedApp(dev *fakeDevice) *App {
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockFont: 24, ClockID: 555, ClockIDAlt: 556}}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})
	a.recoverPause = time.Millisecond
	return a
}

// TestFailedWriteRetriesTheOffScreenDial pins D03: when one dial of the pair
// keeps failing, the loop must not fall back to re-selecting the dial already
// on screen (a silent no-op on the Times Frame) — it retries the off-screen one.
func TestFailedWriteRetriesTheOffScreenDial(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{failPatchID: 556}
	a := pinnedApp(dev)

	for frame := range 6 {
		err := a.pushFrame(t.Context(), frame)
		if frame == 0 && err != nil {
			t.Fatalf("frame 0: %v", err)
		}
		if frame > 0 && err == nil {
			t.Fatalf("frame %d succeeded although dial 556 always fails", frame)
		}
	}
	if dev.noopSelects != 0 {
		t.Errorf("re-selected the dial on screen %d times: selects %v", dev.noopSelects, dev.selectIDs)
	}
	if want := []int{555, 556, 556, 556, 556, 556}; !slices.Equal(dev.patchIDs, want) {
		t.Errorf("patched %v, want %v", dev.patchIDs, want)
	}

	dev.mu.Lock()
	dev.failPatchID = 0
	dev.mu.Unlock()
	if err := a.pushFrame(t.Context(), 6); err != nil {
		t.Fatalf("recovered frame: %v", err)
	}
	if dev.onScreen != 556 || dev.noopSelects != 0 {
		t.Errorf("after recovery on screen %d, no-op selects %d", dev.onScreen, dev.noopSelects)
	}
}

func TestFailedSelectRereadsTheDialOnScreen(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{}
	a := pinnedApp(dev)
	if err := a.pushFrame(t.Context(), 0); err != nil { // 555 on screen
		t.Fatal(err)
	}
	dev.mu.Lock()
	dev.failSelectID = 556
	dev.mu.Unlock()
	if err := a.pushFrame(t.Context(), 1); err == nil {
		t.Fatal("failed select reported as success")
	}
	dev.mu.Lock()
	dev.failSelectID = 0
	dev.mu.Unlock()
	if err := a.pushFrame(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if want := []int{555, 556, 556}; !slices.Equal(dev.patchIDs, want) {
		t.Errorf("patched %v, want %v (the select of 556 never happened)", dev.patchIDs, want)
	}
	if dev.noopSelects != 0 {
		t.Errorf("no-op selects = %d", dev.noopSelects)
	}
}

func TestStartupPicksTheDialThatIsNotOnScreen(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		onScreen  int
		fail      bool
		wantFirst int
	}{
		{"second dial on screen", 556, false, 555},
		{"first dial on screen", 555, false, 556},
		{"foreign dial on screen", 218, false, 555},
		{"unreadable", 556, true, 555},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dev := &fakeDevice{onScreen: tt.onScreen, failCurrent: tt.fail}
			a := pinnedApp(dev)
			if err := a.pushFrame(t.Context(), 0); err != nil {
				t.Fatal(err)
			}
			if dev.patchIDs[0] != tt.wantFirst {
				t.Errorf("first write went to %d, want %d", dev.patchIDs[0], tt.wantFirst)
			}
		})
	}
}

func TestCreateRejectsTheIDOfTheOtherDial(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{createID: func(int) int { return 555 }}
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockID: 555}}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})
	a.resync, a.next = false, 1

	err := a.pushFrame(t.Context(), 0)
	var pe *PushError
	if !errors.As(err, &pe) || pe.Stage != stageCreate {
		t.Fatalf("err = %v, want a create failure", err)
	}
	if a.dials[1] != 0 {
		t.Errorf("duplicate id stored as the second dial: %v", a.dials)
	}
}

type failingRenderer struct{}

func (failingRenderer) Render(model.Snapshot, int) ([]byte, error) {
	return nil, errors.New("simulated render failure")
}

// TestRenderFailureDoesNotPowerCycle pins D06: a local render error says
// nothing about the device, so it must not blank the screen.
func TestRenderFailureDoesNotPowerCycle(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{}
	a := pinnedApp(dev)
	a.deps.Renderer = failingRenderer{}
	a.recoverAfter = 1

	fails := 0
	for frame := range 5 {
		var err error
		fails, err = a.pushAndMaybeRecover(t.Context(), frame, fails)
		var pe *PushError
		if !errors.As(err, &pe) || pe.Stage != stageRender {
			t.Fatalf("err = %v, want a render failure", err)
		}
	}
	if fails != 0 || len(dev.onoffs) != 0 || dev.patches != 0 {
		t.Errorf("fails=%d onoffs=%v patches=%d", fails, dev.onoffs, dev.patches)
	}
}

// TestRecoveryTurnsTheScreenBackOnWhenCancelled pins D02: a shutdown during
// the off→on pause must still switch the display back on.
func TestRecoveryTurnsTheScreenBackOnWhenCancelled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	dev := &fakeDevice{failPatchTimes: 1_000_000}
	dev.onOff = func(on bool) {
		if !on {
			cancel() // the service is stopped right after the screen went dark
		}
	}
	a := pinnedApp(dev)
	a.recoverAfter = 1
	a.recoverPause = time.Hour

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = a.pushAndMaybeRecover(ctx, 0, 0)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not return after cancellation")
	}
	if !slices.Equal(dev.onoffs, []bool{false, true}) {
		t.Fatalf("onoffs = %v, want off then on", dev.onoffs)
	}
	if a.screenOffPending {
		t.Error("screen-on confirmed but still pending")
	}
}

func TestScreenOnIsRetriedUntilConfirmed(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{failPatchTimes: 1, failOnTimes: 2}
	a := pinnedApp(dev)
	a.recoverAfter = 1

	if _, err := a.pushAndMaybeRecover(t.Context(), 0, 0); err == nil {
		t.Fatal("first frame should fail")
	}
	if !a.screenOffPending {
		t.Fatal("failed screen-on not remembered")
	}
	// Next tick retries "on" before pushing (fails once more), the one after
	// that confirms it.
	_, _ = a.pushAndMaybeRecover(t.Context(), 1, 0)
	if !a.screenOffPending {
		t.Fatal("second failed screen-on not remembered")
	}
	a.restoreScreen(t.Context()) // shutdown path
	if a.screenOffPending || !slices.Equal(dev.onoffs, []bool{false, true}) {
		t.Errorf("pending=%v onoffs=%v", a.screenOffPending, dev.onoffs)
	}
}

func TestRecoveryRespectsCooldown(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{failPatchTimes: 1_000_000}
	a := pinnedApp(dev)
	a.recoverAfter = 1
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }

	_, _ = a.pushAndMaybeRecover(t.Context(), 0, 0)
	fails, _ := a.pushAndMaybeRecover(t.Context(), 1, 0)
	if len(dev.onoffs) != 2 {
		t.Fatalf("cycled twice within the cooldown: %v", dev.onoffs)
	}
	now = now.Add(a.recoverCooldown + time.Second)
	_, _ = a.pushAndMaybeRecover(t.Context(), 2, fails)
	if len(dev.onoffs) != 4 {
		t.Errorf("no cycle after the cooldown: %v", dev.onoffs)
	}
}

type blockingSource struct {
	calls  atomic.Int32
	exited chan struct{}
	once   sync.Once
}

func (b *blockingSource) Fetch(ctx context.Context) (model.Weather, error) {
	if b.calls.Add(1) > 1 {
		<-ctx.Done()
		b.once.Do(func() { close(b.exited) })
		return model.Weather{}, ctx.Err()
	}
	return model.Weather{City: "Testburg", Now: model.WeatherNow{TempC: 3}}, nil
}

// TestRunLifecycle pins D07/R01/R07: fetchers start at once, the first frame
// goes out, readiness is reported, and Run only returns after its workers
// stopped.
func TestRunLifecycle(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{}
	weather := &blockingSource{exited: make(chan struct{})}
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
		ClockTZ:   "UTC",
		Intervals: config.Intervals{Frame: 5 * time.Millisecond, Weather: time.Millisecond},
	}
	var ready []string
	var readyMu sync.Mutex
	a := New(cfg, testLogger(), Deps{
		Renderer: fakeRenderer{},
		Device:   dev,
		Weather:  weather,
		Ready: func(s string) {
			readyMu.Lock()
			ready = append(ready, s)
			readyMu.Unlock()
		},
	})

	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- a.Run(ctx) }()

	deadline := time.After(5 * time.Second)
	for {
		dev.mu.Lock()
		n := dev.selects
		dev.mu.Unlock()
		if n >= 3 && weather.calls.Load() >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("no progress: selects=%d weather=%d", n, weather.calls.Load())
		case <-time.After(time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not stop")
	}
	select {
	case <-weather.exited:
	default:
		t.Error("Run returned before its fetcher stopped")
	}
	readyMu.Lock()
	defer readyMu.Unlock()
	if !slices.Equal(ready, []string{"ok"}) {
		t.Errorf("ready = %v, want one ok", ready)
	}
	if a.Snapshot(time.Now()).Weather.City != "Testburg" {
		t.Error("first fetch did not reach the store")
	}
	if dev.noopSelects != 0 {
		t.Errorf("no-op selects = %d", dev.noopSelects)
	}
}

type stuckSource struct{ release chan struct{} }

func (s stuckSource) Fetch(context.Context) (model.Weather, error) {
	<-s.release // ignores ctx on purpose
	return model.Weather{}, errors.New("released")
}

func TestRunShutdownIsBounded(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
		ClockTZ:   "UTC",
		Intervals: config.Intervals{Frame: time.Hour, Weather: time.Hour},
	}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: &fakeDevice{}, Weather: stuckSource{release}})
	a.primeWait = 10 * time.Millisecond
	a.shutdownBudget = 50 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("Run took %v despite a 50ms shutdown budget", took)
	}
}

func TestRunStopsBeforeTheFirstFrame(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	dev := &fakeDevice{}
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556},
		ClockTZ:   "UTC",
		Intervals: config.Intervals{Frame: time.Hour, Weather: time.Hour},
	}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev, Weather: stuckSource{release}})
	a.primeWait = time.Hour
	a.shutdownBudget = 10 * time.Millisecond

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := a.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if dev.patches+dev.creates != 0 {
		t.Errorf("frame pushed during shutdown: patches=%d creates=%d", dev.patches, dev.creates)
	}
}

func TestPeriodicRunsAtOnceAndStops(t *testing.T) {
	t.Parallel()
	a := New(config.Config{}, testLogger(), Deps{})
	var calls atomic.Int32
	primed := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.periodic(ctx, time.Hour, func(context.Context) { calls.Add(1) }, func() { close(primed) })
	}()
	select {
	case <-primed:
	case <-time.After(5 * time.Second):
		t.Fatal("first run did not happen at once")
	}
	if calls.Load() != 1 {
		t.Errorf("calls = %d", calls.Load())
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("periodic did not stop")
	}

	// A non-positive interval runs once and returns.
	a.periodic(t.Context(), 0, func(context.Context) { calls.Add(1) }, func() {})
	if calls.Load() != 2 {
		t.Errorf("calls = %d after a one-shot run", calls.Load())
	}
}

type countingWeather struct{ n *atomic.Int32 }

func (c countingWeather) Fetch(context.Context) (model.Weather, error) {
	c.n.Add(1)
	return model.Weather{City: "X"}, nil
}

type countingPortfolio struct{ n *atomic.Int32 }

func (c countingPortfolio) Portfolio(context.Context) (model.Portfolio, error) {
	c.n.Add(1)
	return model.Portfolio{TotalValue: 1, TotalCurrency: "€"}, nil
}

type countingNews struct{ n *atomic.Int32 }

func (c countingNews) News(_ context.Context, n int) ([]model.NewsItem, error) {
	c.n.Add(1)
	if n != newsCount {
		return nil, errors.New("unexpected count")
	}
	return []model.NewsItem{{Title: "a"}}, nil
}

type countingQuoteText struct{ n *atomic.Int32 }

func (c countingQuoteText) Fetch(context.Context) ([]model.Quote, error) {
	c.n.Add(1)
	return []model.Quote{{Text: "q"}}, nil
}

func TestPrimeFetchesEverySourceOnce(t *testing.T) {
	t.Parallel()
	var n atomic.Int32
	usage := fakeUsage{usage: model.ProviderUsage{Primary: model.UsageWindow{Valid: true}}}
	cfg := config.Config{Freedom: config.Freedom{ETFSymbols: []string{"A"}}}
	a := New(cfg, testLogger(), Deps{
		Weather:     countingWeather{&n},
		Portfolio:   countingPortfolio{&n},
		News:        countingNews{&n},
		QuoteText:   countingQuoteText{&n},
		Quotes:      fakeQuotes{m: map[string]model.Instrument{"A": {Symbol: "A", Last: 1}}},
		Claude:      usage,
		Codex:       usage,
		Antigravity: usage,
	})
	a.Prime(t.Context())
	if n.Load() != 4 {
		t.Errorf("counted fetches = %d, want 4", n.Load())
	}
	snap := a.Snapshot(time.Now())
	if snap.Weather.City != "X" || snap.Portfolio.TotalValue != 1 || len(snap.News) != 1 || len(snap.Quotes) != 1 ||
		len(snap.ETFs) != 1 || !snap.Claude.Available() || !snap.Codex.Available() || !snap.Antigravity.Available() {
		t.Errorf("snapshot after prime = %+v", snap)
	}
	if !snap.Weather.Available() || snap.Weather.Stale || !snap.Portfolio.Available() {
		t.Error("fresh data not marked available")
	}
}

// TestApplyWithRetryStopsAtTheNextPoint pins R02: a retry that outlives the
// next scheduled point would apply a superseded command.
func TestApplyWithRetryStopsAtTheNextPoint(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{failSetTimes: 1_000_000}
	a := New(config.Config{Device: config.Device{Timeout: time.Second}}, testLogger(), Deps{Device: dev})
	a.retryInitial, a.retryMax, a.retryDeadline = 5*time.Millisecond, 5*time.Millisecond, time.Hour

	start := time.Now()
	a.setBrightness(t.Context(), 7, start.Add(40*time.Millisecond))
	if took := time.Since(start); took > time.Second {
		t.Errorf("retries ran for %v past the next point", took)
	}
	if dev.setCalls < 2 {
		t.Errorf("setCalls = %d, want retries before the next point", dev.setCalls)
	}
}

// TestSyncAmbientRemembersTheEffectOnScreen pins D09 across restarts.
func TestSyncAmbientRemembersTheEffectOnScreen(t *testing.T) {
	t.Parallel()
	amb := testAmbient()
	amb.Schedule = []config.AmbientPoint{{Hour: 0, Min: 0, On: true}}
	dev := &fakeDevice{ambientState: divoom.AmbientLight{Brightness: 70, Color: "#ffffff", SelectEffect: 4}}
	a := testApp(t, dev, amb)

	a.syncAmbientToSchedule(t.Context(), time.Now().UTC(), time.Now().Add(time.Hour))
	if a.lastAmbientEffect != 4 {
		t.Fatalf("lastAmbientEffect = %d, want 4 (read from the device)", a.lastAmbientEffect)
	}
	for range 50 {
		if a.nextAmbientLook().SelectEffect == 4 {
			t.Fatal("next look repeated the effect already on the strip")
		}
		a.lastAmbientEffect = 4
	}
}

// TestStoreIsolatesNestedSlices pins R04.
func TestStoreIsolatesNestedSlices(t *testing.T) {
	t.Parallel()
	s := newStore(config.Intervals{})
	now := time.Now()
	hours := []model.WeatherHour{{TempC: 1}}
	positions := []model.Position{{Symbol: "A"}}
	s.setWeather(model.Weather{Hours: hours}, now)
	s.setPortfolio(model.Portfolio{Positions: positions}, now)

	hours[0].TempC, positions[0].Symbol = 99, "MUTATED"
	snap := s.snapshot(now)
	if snap.Weather.Hours[0].TempC != 1 || snap.Portfolio.Positions[0].Symbol != "A" {
		t.Fatal("store shares slices with the fetcher")
	}
	snap.Weather.Hours[0].TempC, snap.Portfolio.Positions[0].Symbol = 42, "X"
	again := s.snapshot(now)
	if again.Weather.Hours[0].TempC != 1 || again.Portfolio.Positions[0].Symbol != "A" {
		t.Fatal("snapshot shares slices with the store")
	}
}

// TestStoreStaleness pins D19: unavailable, fresh, failed and aged data are
// told apart.
func TestStoreStaleness(t *testing.T) {
	t.Parallel()
	iv := config.Intervals{Weather: time.Minute, Portfolio: time.Hour, News: time.Minute}
	s := newStore(iv)
	t0 := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

	snap := s.snapshot(t0)
	if snap.Weather.Available() || snap.Weather.Stale || snap.Portfolio.Available() || snap.NewsStale {
		t.Fatalf("never fetched data must be unavailable, not stale: %+v", snap)
	}
	s.fail(srcPortfolio)
	if s.snapshot(t0).Portfolio.Stale {
		t.Error("a failure before any data marked a placeholder stale")
	}

	s.setWeather(model.Weather{City: "X"}, t0)
	s.setPortfolio(model.Portfolio{TotalValue: 10}, t0)
	s.setNews([]model.NewsItem{{Title: "a"}}, t0)
	snap = s.snapshot(t0.Add(time.Minute))
	if snap.Weather.Stale || snap.Portfolio.Stale || snap.NewsStale {
		t.Fatal("fresh data marked stale")
	}
	if snap.Weather.Updated != t0 {
		t.Errorf("Updated = %v", snap.Weather.Updated)
	}

	// Weather may age three intervals (3m, above the 2m floor).
	if !s.snapshot(t0.Add(4 * time.Minute)).Weather.Stale {
		t.Error("weather older than three intervals not stale")
	}
	if s.snapshot(t0.Add(4 * time.Minute)).Portfolio.Stale {
		t.Error("portfolio stale long before three hourly intervals")
	}

	s.fail(srcPortfolio)
	s.fail(srcNews)
	snap = s.snapshot(t0.Add(time.Minute))
	if !snap.Portfolio.Stale || snap.Portfolio.TotalValue != 10 || !snap.NewsStale {
		t.Errorf("failed refresh must keep the data, flagged: %+v", snap.Portfolio)
	}
	s.setPortfolio(model.Portfolio{TotalValue: 11}, t0.Add(time.Minute))
	if s.snapshot(t0.Add(time.Minute)).Portfolio.Stale {
		t.Error("success did not clear the failure flag")
	}

	s.setClaude(model.ProviderUsage{Primary: model.UsageWindow{Valid: true}, Updated: t0})
	if !s.snapshot(t0.Add(time.Hour)).Claude.Stale {
		t.Error("an hour-old usage reading must be stale")
	}
}

// TestDoMarketsGivesEveryConfiguredSymbolACard pins D19/D21 for quotes.
func TestDoMarketsGivesEveryConfiguredSymbolACard(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Intervals: config.Intervals{Markets: time.Minute},
		Freedom: config.Freedom{
			ETFSymbols:  []string{"A", "NEVER"},
			BrentSymbol: "BRNT.EU",
			FXSymbols:   []string{"EUR/RUR", "EUR/USD", "CNY/RUR"},
		},
	}
	src := &seqQuotes{batches: []map[string]model.Instrument{
		{"A": {Symbol: "A", Last: 1}, "BRNT.EU": {Symbol: "BRNT.EU", Last: 80}, "EUR/RUR": {Last: 98}, "EUR/USD": {Last: 1.1}, "CNY/RUR": {Last: 12}},
		{"A": {Symbol: "A", Last: 2}, "EUR/RUR": {Last: 99}, "EUR/USD": {Last: 1.2}},
	}}
	a := New(cfg, testLogger(), Deps{Quotes: src})
	a.doMarkets(t.Context())
	a.doMarkets(t.Context())

	snap := a.Snapshot(time.Now())
	if len(snap.ETFs) != 2 || snap.ETFs[0].Last != 2 || snap.ETFs[0].Stale {
		t.Fatalf("ETFs = %+v", snap.ETFs)
	}
	if never := snap.ETFs[1]; never.Symbol != "NEVER" || never.Available() || never.Last != 0 {
		t.Errorf("never quoted symbol = %+v, want an unavailable placeholder", never)
	}
	if !snap.Brent.Stale || snap.Brent.Last != 80 || snap.Brent.Name != "Brent Crude" {
		t.Errorf("Brent missed this round = %+v, want last value, stale", snap.Brent)
	}
	if snap.FX[0].Currency != "₽" || snap.FX[1].Currency != "$" || snap.FX[1].Symbol != "EUR/USD" {
		t.Errorf("FX currencies = %q %q", snap.FX[0].Currency, snap.FX[1].Currency)
	}
	if !snap.FX[2].Stale || snap.FX[2].Last != 12 || snap.FX[0].Stale {
		t.Errorf("FX staleness = %+v", snap.FX)
	}
}

type errQuotes struct{}

func (errQuotes) Quotes(context.Context, []string) (map[string]model.Instrument, error) {
	return nil, errors.New("gateway down")
}

type errSource struct{}

func (errSource) Fetch(context.Context) (model.Weather, error) {
	return model.Weather{}, errors.New("down")
}
func (errSource) Portfolio(context.Context) (model.Portfolio, error) {
	return model.Portfolio{}, errors.New("down")
}
func (errSource) News(context.Context, int) ([]model.NewsItem, error) { return nil, errors.New("down") }

func TestUnavailableSourcesKeepLastData(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Freedom: config.Freedom{ETFSymbols: []string{"A"}}}
	a := New(cfg, testLogger(), Deps{
		Weather:   countingWeather{new(atomic.Int32)},
		Portfolio: countingPortfolio{new(atomic.Int32)},
		News:      countingNews{new(atomic.Int32)},
		Quotes:    fakeQuotes{m: map[string]model.Instrument{"A": {Symbol: "A", Last: 3}}},
	})
	a.Prime(t.Context())
	a.deps.Weather, a.deps.Portfolio, a.deps.News, a.deps.Quotes = errSource{}, errSource{}, errSource{}, errQuotes{}
	a.Prime(t.Context())

	snap := a.Snapshot(time.Now())
	if !snap.Weather.Stale || snap.Weather.City != "X" {
		t.Errorf("weather = %+v", snap.Weather)
	}
	if !snap.Portfolio.Stale || snap.Portfolio.TotalValue != 1 {
		t.Errorf("portfolio = %+v", snap.Portfolio)
	}
	if !snap.NewsStale || len(snap.News) != 1 {
		t.Errorf("news stale=%v %v", snap.NewsStale, snap.News)
	}
	if !snap.ETFs[0].Stale || snap.ETFs[0].Last != 3 {
		t.Errorf("ETF = %+v", snap.ETFs[0])
	}
}

func TestPushOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		a, b        int
		onScreen    int
		failCurrent bool
		wantErr     error
		wantPatch   []int
		wantCreate  int
	}{
		{name: "pair, first on screen", a: 555, b: 556, onScreen: 555, wantPatch: []int{556}},
		{name: "pair, foreign on screen", a: 555, b: 556, onScreen: 218, wantPatch: []int{555}},
		{name: "single dial, foreign on screen", a: 555, onScreen: 218, wantPatch: []int{555}},
		{name: "single dial already on screen", a: 555, onScreen: 555, wantPatch: []int{555}, wantErr: ErrRedrawUnconfirmed},
		// The review's D03/D30 finding: an unreadable screen is never reported as
		// a redraw, for a single dial or a pair (A may well be the one shown).
		{name: "single dial, unreadable", a: 555, wantPatch: []int{555}, wantErr: ErrRedrawUnconfirmed},
		{name: "pair, unreadable while A is on screen", a: 555, b: 556, onScreen: 555, failCurrent: true,
			wantPatch: []int{555}, wantErr: ErrRedrawUnconfirmed},
		{name: "nothing pinned", wantCreate: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dev := &fakeDevice{onScreen: tt.onScreen, failCurrent: tt.failCurrent}
			cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockID: tt.a, ClockIDAlt: tt.b}}
			err := New(cfg, testLogger(), Deps{Device: dev}).PushOnce(t.Context(), []byte{0xFF, 0xD8})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if !slices.Equal(dev.patchIDs, tt.wantPatch) || dev.creates != tt.wantCreate {
				t.Errorf("patched %v created %d", dev.patchIDs, dev.creates)
			}
			if dev.selects != 1 {
				t.Errorf("selects = %d, want 1", dev.selects)
			}
		})
	}
	dev := &fakeDevice{failPatchID: 555}
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockID: 555}}
	if err := New(cfg, testLogger(), Deps{Device: dev}).PushOnce(t.Context(), []byte{0xFF, 0xD8}); err == nil {
		t.Error("failed patch reported as success")
	}
}

func TestClockItemsFollowTheRendererSlot(t *testing.T) {
	t.Parallel()
	items := ClockItems(24)
	s := render.NativeClockSlot()
	if len(items) != 1 {
		t.Fatalf("items = %+v", items)
	}
	it := items[0]
	if it.ItemID != "time_main" || it.Disp != 4 || it.Font != 24 || it.X != s.X || it.Y != s.Y ||
		it.W != s.W || it.H != s.H || it.Size != s.Size || it.Transp != 100 || it.Hier != 2 {
		t.Errorf("native clock item = %+v (slot %+v)", it, s)
	}
}

func TestPairQuoteCurrency(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"EUR/RUR": "RUR", "usd_rub": "RUB", "BRNT.EU": "", "EUR/": "", "/USD": ""} {
		if got := pairQuoteCurrency(in); got != want {
			t.Errorf("pairQuoteCurrency(%q) = %q, want %q", in, got, want)
		}
	}
}
