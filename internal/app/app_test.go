package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/divoom"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
)

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type fakeQuotes struct{ m map[string]model.Instrument }

func (f fakeQuotes) Quotes(_ context.Context, _ []string) (map[string]model.Instrument, error) {
	return f.m, nil
}

type fakeUsage struct {
	usage model.ProviderUsage
	err   error
}

func (f fakeUsage) Fetch(context.Context) (model.ProviderUsage, error) {
	return f.usage, f.err
}

type fakeRenderer struct{}

func (fakeRenderer) Render(_ model.Snapshot, _ int) (render.Frame, error) { return testFrame, nil }

var testFrame = render.Frame{JPEG: []byte{0xFF, 0xD8}}

// fakeDevice records every call. It is safe for concurrent use, as Run drives
// it from the frame loop and the schedulers at once, and it honours ctx like
// the real client.
type fakeDevice struct {
	mu                        sync.Mutex
	creates, patches, selects int
	lastClockID               int
	onScreen                  int   // dial currently shown (0 = unknown)
	noopSelects               int   // selects of the dial already on screen
	patchIDs, selectIDs       []int // ids in call order, to assert the alternation
	brightness                []int
	setCalls                  int
	failSetTimes              int             // return an error on the first N SetBrightness calls
	failPatchTimes            int             // return an error on the first N PatchDialBg calls
	failPatchID               int             // PatchDialBg of this id always fails
	failSelectID              int             // SetClockSelect of this id always fails
	failCurrent               bool            // CurrentClockID fails
	failOnTimes               int             // fail the first N "screen on" calls
	onCalls                   int             // "screen on" attempts
	onoffs                    []bool          // sequence of accepted OnOffScreen calls (true=on)
	onOff                     func(bool)      // hook run on every OnOffScreen call
	createID                  func(n int) int // id for the n-th create (default 554+n)

	ambient        []divoom.AmbientLight // sequence of accepted SetAmbientLight states
	ambientState   divoom.AmbientLight   // what GetAmbientLight reports
	ambientGets    int
	ambientSets    int
	failAmbientSet int  // return an error on the first N SetAmbientLight calls
	failAmbientGet bool // GetAmbientLight always fails

	bundleCreates int                // video dials created
	bundleIDs     []int              // ids of PatchDialBundle calls
	bundles       []divoom.Bundle    // bundles of creates and patches
	itemPatches   []divoom.ItemPatch // of the last PatchDialBundle
	failBundle    bool               // PatchDialBundle fails

	patchDelay   time.Duration // PatchDialBg waits this long (or until ctx ends)
	currentReads int           // CurrentClockID calls
}

func (f *fakeDevice) Ping(ctx context.Context) error { return ctx.Err() }

func (f *fakeDevice) OnOffScreen(ctx context.Context, on bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	if on {
		f.onCalls++
		if f.onCalls <= f.failOnTimes {
			f.mu.Unlock()
			return errors.New("simulated screen-on failure")
		}
	}
	f.onoffs = append(f.onoffs, on)
	f.mu.Unlock()
	if f.onOff != nil {
		f.onOff(on) // after the device applied the command
	}
	return nil
}

func (f *fakeDevice) SetBrightness(ctx context.Context, level int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.setCalls++
	if f.setCalls <= f.failSetTimes {
		return errors.New("simulated device error")
	}
	f.brightness = append(f.brightness, level)
	return nil
}

func (f *fakeDevice) GetBrightness(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.brightness) == 0 {
		return 0, nil
	}
	return f.brightness[len(f.brightness)-1], nil
}

func (f *fakeDevice) SetAmbientLight(ctx context.Context, l divoom.AmbientLight) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ambientSets++
	if f.ambientSets <= f.failAmbientSet {
		return errors.New("simulated ambient failure")
	}
	f.ambient = append(f.ambient, l)
	f.ambientState = l
	return nil
}

func (f *fakeDevice) GetAmbientLight(ctx context.Context) (divoom.AmbientLight, error) {
	if err := ctx.Err(); err != nil {
		return divoom.AmbientLight{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ambientGets++
	if f.failAmbientGet {
		return divoom.AmbientLight{}, errors.New("simulated read failure")
	}
	return f.ambientState, nil
}

func (f *fakeDevice) CreateLocalClock(ctx context.Context, _ string, items []divoom.ClockItem, _ []string, _ []byte) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(items) != 1 || items[0].Disp != 4 || items[0].Transp != 100 {
		return 0, fmt.Errorf("unexpected native clock layer %+v", items)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	if f.createID != nil {
		return f.createID(f.creates), nil
	}
	return 554 + f.creates, nil // distinct id per dial: 555, 556, …
}

func (f *fakeDevice) PatchDialBg(ctx context.Context, clockID int, _ []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	delay := f.patchDelay
	f.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patches++
	f.lastClockID = clockID
	f.patchIDs = append(f.patchIDs, clockID)
	if f.patches <= f.failPatchTimes || clockID == f.failPatchID {
		return errors.New("simulated upload failure")
	}
	return nil
}

func (f *fakeDevice) CreateBundleClock(ctx context.Context, _ string, items []divoom.ClockItem, _ []string, b divoom.Bundle) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(items) != 2 || items[0].ImageAddr != b.Name || items[1].Disp != 4 {
		return 0, fmt.Errorf("unexpected video dial %+v", items)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bundleCreates++
	f.bundles = append(f.bundles, b)
	return 900, nil
}

func (f *fakeDevice) PatchDialBundle(ctx context.Context, clockID int, b divoom.Bundle, patches []divoom.ItemPatch) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.bundleIDs = append(f.bundleIDs, clockID)
	f.bundles = append(f.bundles, b)
	f.itemPatches = patches
	if f.failBundle {
		return errors.New("simulated bundle failure")
	}
	return nil
}

func (f *fakeDevice) SetClockSelect(ctx context.Context, clockID int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.selects++
	f.lastClockID = clockID
	f.selectIDs = append(f.selectIDs, clockID)
	if clockID == f.failSelectID {
		return errors.New("simulated select failure")
	}
	if clockID == f.onScreen {
		f.noopSelects++
	}
	f.onScreen = clockID
	return nil
}

func (f *fakeDevice) CurrentClockID(ctx context.Context) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.currentReads++
	if f.failCurrent || f.onScreen == 0 {
		return 0, errors.New("simulated read failure")
	}
	return f.onScreen, nil
}

func TestStoreSnapshotIsolation(t *testing.T) {
	t.Parallel()
	s := newStore(config.Intervals{})
	now := time.Now()

	s.setMarkets(marketRound{etfs: []model.Instrument{{Symbol: "A"}}})
	snap1 := s.snapshot(now)

	s.setMarkets(marketRound{etfs: []model.Instrument{{Symbol: "B"}}})
	snap2 := s.snapshot(now)

	if snap1.ETFs[0].Symbol != "A" {
		t.Errorf("snap1 mutated: got %q", snap1.ETFs[0].Symbol)
	}
	if snap2.ETFs[0].Symbol != "B" {
		t.Errorf("snap2 = %q, want B", snap2.ETFs[0].Symbol)
	}
}

func TestDoMarketsMapping(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Device: config.Device{Timeout: time.Second},
		Freedom: config.Freedom{
			ETFSymbols:  []string{"A", "B"},
			BrentSymbol: "BRNT.EU",
			FXSymbols:   []string{"EUR/RUB", "USD/RUB"},
		},
	}
	deps := Deps{Quotes: fakeQuotes{m: map[string]model.Instrument{
		"A":       {Symbol: "A", Last: 1},
		"B":       {Symbol: "B", Last: 2},
		"BRNT.EU": {Symbol: "BRNT.EU", Last: 80},
		"EUR/RUB": {Symbol: "EUR/RUB", Last: 98},
		"USD/RUB": {Symbol: "USD/RUB", Last: 91},
	}}}
	a := New(cfg, testLogger(), deps)
	a.doMarkets(context.Background())

	snap := a.Snapshot(time.Now())
	if len(snap.ETFs) != 2 || snap.ETFs[0].Symbol != "A" || snap.ETFs[1].Symbol != "B" {
		t.Fatalf("ETFs = %+v", snap.ETFs)
	}
	if snap.Brent.Name != "Brent Crude" || snap.Brent.Last != 80 {
		t.Errorf("Brent = %+v", snap.Brent)
	}
	if len(snap.FX) != 2 || snap.FX[0].Symbol != "EUR/RUB" || snap.FX[0].Name != "Евро" || snap.FX[0].Currency != "₽" {
		t.Fatalf("FX = %+v", snap.FX)
	}
}

// seqQuotes answers each Quotes call with the next batch in order.
type seqQuotes struct {
	batches []map[string]model.Instrument
	n       int
}

func (f *seqQuotes) Quotes(context.Context, []string) (map[string]model.Instrument, error) {
	b := f.batches[f.n]
	f.n++
	return b, nil
}

// TestDoMarketsKeepsLastQuoteForMissingSymbol pins the partial-batch merge: a
// symbol the gateway failed to resolve keeps its previous quote instead of
// dropping out of the page (the yuan vanished this way).
func TestDoMarketsKeepsLastQuoteForMissingSymbol(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Device:  config.Device{Timeout: time.Second},
		Freedom: config.Freedom{FXSymbols: []string{"EUR/RUR", "USD/RUR", "CNY/RUR"}},
	}
	deps := Deps{Quotes: &seqQuotes{batches: []map[string]model.Instrument{
		{
			"EUR/RUR": {Last: 98},
			"USD/RUR": {Last: 91},
			"CNY/RUR": {Last: 12.5},
		},
		{
			"EUR/RUR": {Last: 99},
			"USD/RUR": {Last: 92},
		},
	}}}
	a := New(cfg, testLogger(), deps)
	a.doMarkets(context.Background())
	a.doMarkets(context.Background())

	fx := a.Snapshot(time.Now()).FX
	if len(fx) != 3 {
		t.Fatalf("FX = %+v, want all three pairs", fx)
	}
	if fx[0].Last != 99 || fx[1].Last != 92 {
		t.Errorf("resolved pairs not refreshed: %+v", fx[:2])
	}
	if fx[2].Symbol != "CNY/RUB" || fx[2].Last != 12.5 {
		t.Errorf("missing pair = %+v, want last CNY/RUB quote 12.5", fx[2])
	}
}

func TestDoUsageSourcesRemainIndependent(t *testing.T) {
	t.Parallel()

	claude := model.ProviderUsage{
		Primary: model.UsageWindow{Utilization: 0.31, Valid: true},
	}
	codex := model.ProviderUsage{
		Primary: model.UsageWindow{Utilization: 0.12, Valid: true},
	}
	antigravity := model.ProviderUsage{
		Secondary: model.UsageWindow{Utilization: 0.27, Valid: true},
	}
	a := New(config.Config{}, testLogger(), Deps{
		Claude:      fakeUsage{usage: claude},
		Codex:       fakeUsage{usage: codex},
		Antigravity: fakeUsage{usage: antigravity},
	})

	a.doClaude(context.Background())
	a.doCodex(context.Background())
	a.doAntigravity(context.Background())

	snap := a.Snapshot(time.Now())
	if snap.Claude.Primary.Utilization != 0.31 || snap.Codex.Primary.Utilization != 0.12 ||
		snap.Antigravity.Secondary.Utilization != 0.27 {
		t.Fatalf("usage snapshot = Claude %+v, Codex %+v, Antigravity %+v",
			snap.Claude, snap.Codex, snap.Antigravity)
	}
	if snap.Claude.Stale || snap.Codex.Stale || snap.Antigravity.Stale {
		t.Fatal("successful usage fetch must not be stale")
	}
}

func TestDoAntigravityFailureMarksPreviousValueStale(t *testing.T) {
	t.Parallel()

	usage := model.ProviderUsage{
		Primary: model.UsageWindow{Utilization: 0.05, Valid: true},
	}
	a := New(config.Config{}, testLogger(), Deps{Antigravity: fakeUsage{usage: usage}})
	a.doAntigravity(context.Background())
	a.deps.Antigravity = fakeUsage{err: errors.New("quota service unavailable")}
	a.doAntigravity(context.Background())

	got := a.Snapshot(time.Now()).Antigravity
	if !got.Available() || !got.Stale || got.Primary.Utilization != 0.05 {
		t.Fatalf("Antigravity usage after error = %+v, want last valid data marked stale", got)
	}

	a.deps.Antigravity = fakeUsage{usage: usage}
	a.doAntigravity(context.Background())
	if a.Snapshot(time.Now()).Antigravity.Stale {
		t.Error("a successful refresh must clear the stale flag")
	}
}

func TestDoCodexFailureMarksPreviousValueStale(t *testing.T) {
	t.Parallel()

	codex := model.ProviderUsage{
		Primary: model.UsageWindow{Utilization: 0.42, Valid: true},
	}
	a := New(config.Config{}, testLogger(), Deps{Codex: fakeUsage{usage: codex}})
	a.doCodex(context.Background())
	a.deps.Codex = fakeUsage{err: errors.New("temporarily unavailable")}
	a.doCodex(context.Background())

	got := a.Snapshot(time.Now()).Codex
	if !got.Available() || !got.Stale {
		t.Fatalf("Codex usage after error = %+v, want valid stale data", got)
	}
	if got.Primary.Utilization != 0.42 {
		t.Errorf("stale utilization = %v, want 0.42", got.Primary.Utilization)
	}

	freshApp := New(config.Config{}, testLogger(), Deps{
		Codex: fakeUsage{err: errors.New("initial failure")},
	})
	freshApp.doCodex(context.Background())
	if initial := freshApp.Snapshot(time.Now()).Codex; initial.Available() || initial.Stale {
		t.Errorf("initial failure produced usage: %+v", initial)
	}
}

func TestPushFrameCreatesThenPatches(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockFont: 24}}
	dev := &fakeDevice{}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})

	// With no pinned clocks the first two frames create one dial each.
	for frame := 0; frame < 2; frame++ {
		if err := a.pushFrame(context.Background(), frame); err != nil {
			t.Fatalf("push frame %d: %v", frame, err)
		}
	}
	if dev.creates != 2 || a.dials != [2]int{555, 556} {
		t.Fatalf("after the first two pushes: creates=%d dials=%v", dev.creates, a.dials)
	}
	if dev.patches != 0 {
		t.Fatalf("creating a dial also patched it: patches=%d", dev.patches)
	}

	// From then on each frame patches the dial that is off screen and selects it.
	for frame := 2; frame < 6; frame++ {
		if err := a.pushFrame(context.Background(), frame); err != nil {
			t.Fatalf("push frame %d: %v", frame, err)
		}
	}
	if dev.creates != 2 {
		t.Fatalf("pinned dials were re-created: creates=%d", dev.creates)
	}
	want := []int{555, 556, 555, 556}
	if !slices.Equal(dev.patchIDs, want) {
		t.Errorf("patched dials = %v, want %v", dev.patchIDs, want)
	}
	if got := dev.selectIDs[2:]; !slices.Equal(got, want) {
		t.Errorf("selected dials = %v, want %v", got, want)
	}
}

// The Times Frame ignores a select of the dial already on screen, so two
// consecutive frames must never land on the same dial — that is what froze the
// display on its first page.
func TestPushFrameNeverSelectsTheSameDialTwice(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockFont: 24, ClockID: 555, ClockIDAlt: 556}}
	dev := &fakeDevice{}
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})

	for frame := 0; frame < 8; frame++ {
		if err := a.pushFrame(context.Background(), frame); err != nil {
			t.Fatalf("push frame %d: %v", frame, err)
		}
	}
	if dev.creates != 0 {
		t.Fatalf("pinned dials were re-created: creates=%d", dev.creates)
	}
	for i := 1; i < len(dev.selectIDs); i++ {
		if dev.selectIDs[i] == dev.selectIDs[i-1] {
			t.Fatalf("frame %d re-selected dial %d, which the device ignores: %v",
				i, dev.selectIDs[i], dev.selectIDs)
		}
	}
	// Every frame reaches the screen: the dial selected is the one just written.
	if !slices.Equal(dev.patchIDs, dev.selectIDs) {
		t.Errorf("patched %v but selected %v, want the same dial each frame", dev.patchIDs, dev.selectIDs)
	}
}

func TestFrameRecoveryPowerCyclesDisplay(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockFont: 24}}
	dev := &fakeDevice{failPatchTimes: 1_000_000} // every background push fails
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})
	a.dials = [2]int{555, 556} // pinned dials: skip the create path
	a.recoverAfter = 3
	a.recoverPause = time.Millisecond

	fails := 0
	for i := 0; i < 3; i++ {
		fails, _ = a.pushAndMaybeRecover(context.Background(), i, fails)
	}
	if len(dev.onoffs) != 2 || dev.onoffs[0] != false || dev.onoffs[1] != true {
		t.Fatalf("after %d failures, onoffs = %v, want one off→on cycle", a.recoverAfter, dev.onoffs)
	}
	if fails != 0 {
		t.Fatalf("fail counter after recovery = %d, want 0", fails)
	}

	// Recovery must not fire again until another full run of failures.
	fails, _ = a.pushAndMaybeRecover(context.Background(), 0, fails)
	fails, _ = a.pushAndMaybeRecover(context.Background(), 1, fails)
	if len(dev.onoffs) != 2 {
		t.Fatalf("recovery fired before threshold: onoffs = %v", dev.onoffs)
	}
	a.lastRecovery = time.Time{} // past the cooldown
	_, _ = a.pushAndMaybeRecover(context.Background(), 2, fails)
	if len(dev.onoffs) != 4 {
		t.Fatalf("recovery did not fire on next threshold: onoffs = %v", dev.onoffs)
	}
}

func TestFrameRecoveryResetsOnSuccess(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second, ClockFont: 24}}
	dev := &fakeDevice{failPatchTimes: 2} // fail twice, then push succeeds
	a := New(cfg, testLogger(), Deps{Renderer: fakeRenderer{}, Device: dev})
	a.dials = [2]int{555, 556}
	a.recoverAfter = 3
	a.recoverPause = time.Millisecond

	fails := 0
	for i := 0; i < 3; i++ { // fail, fail, succeed
		fails, _ = a.pushAndMaybeRecover(context.Background(), i, fails)
	}
	if fails != 0 {
		t.Fatalf("fail counter after a success = %d, want 0", fails)
	}
	if len(dev.onoffs) != 0 {
		t.Fatalf("recovery fired despite a recovering device: onoffs = %v", dev.onoffs)
	}
}

func TestNextBrightnessEvent(t *testing.T) {
	t.Parallel()
	loc := time.UTC
	schedule := []config.BrightnessPoint{
		{Hour: 4, Min: 0, Level: 1},
		{Hour: 5, Min: 0, Level: 3},
		{Hour: 6, Min: 0, Level: 4},
		{Hour: 7, Min: 0, Level: 7},
	}
	at := func(h, m int) time.Time { return time.Date(2026, 7, 10, h, m, 0, 0, loc) }

	tests := []struct {
		name      string
		now       time.Time
		wantWait  time.Duration
		wantLevel int
	}{
		{"before first point", at(3, 30), 30 * time.Minute, 1},
		{"between points", at(4, 15), 45 * time.Minute, 3},
		{"exactly on a point rolls to next", at(5, 0), time.Hour, 4},
		{"after last point wraps to tomorrow", at(8, 0), 20 * time.Hour, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			gotWait, gotLevel := nextBrightnessEvent(tt.now, schedule)
			if gotWait != tt.wantWait || gotLevel != tt.wantLevel {
				t.Errorf("nextBrightnessEvent(%s) = (%s, %d), want (%s, %d)",
					tt.now.Format("15:04"), gotWait, gotLevel, tt.wantWait, tt.wantLevel)
			}
		})
	}
}

func TestSetBrightnessRetriesThenSucceeds(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second}}
	dev := &fakeDevice{failSetTimes: 2} // fail twice, then succeed
	a := New(cfg, testLogger(), Deps{Device: dev})
	a.retryInitial, a.retryMax, a.retryDeadline = time.Millisecond, time.Millisecond, time.Second

	a.setBrightness(context.Background(), 7, time.Time{})

	if dev.setCalls != 3 {
		t.Errorf("setCalls = %d, want 3 (2 failures + 1 success)", dev.setCalls)
	}
	if len(dev.brightness) != 1 || dev.brightness[0] != 7 {
		t.Errorf("brightness = %v, want [7]", dev.brightness)
	}
}

func TestSetBrightnessGivesUpAtDeadline(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second}}
	dev := &fakeDevice{failSetTimes: 1_000_000} // always fail
	a := New(cfg, testLogger(), Deps{Device: dev})
	a.retryInitial, a.retryMax, a.retryDeadline = time.Millisecond, time.Millisecond, 20*time.Millisecond

	a.setBrightness(context.Background(), 7, time.Time{})

	if len(dev.brightness) != 0 {
		t.Errorf("brightness = %v, want none applied", dev.brightness)
	}
	if dev.setCalls < 2 {
		t.Errorf("setCalls = %d, want >= 2 (retried before giving up)", dev.setCalls)
	}
}

func TestSetBrightnessCancelStopsRetry(t *testing.T) {
	t.Parallel()
	cfg := config.Config{Device: config.Device{Timeout: time.Second}}
	dev := &fakeDevice{failSetTimes: 1_000_000} // always fail
	a := New(cfg, testLogger(), Deps{Device: dev})
	a.retryInitial, a.retryMax, a.retryDeadline = 10*time.Millisecond, 10*time.Millisecond, time.Hour

	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	a.setBrightness(ctx, 7, time.Time{}) // must return on ctx cancel, not run to the 1h deadline

	if dev.setCalls == 0 {
		t.Error("expected at least one attempt")
	}
}

func TestFxName(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"EUR/RUB": "Евро", "USD/RUB": "Доллар", "CNY/RUB": "Юань",
		"GBP/RUB": "Фунт", "JPY_RUB": "JPY",
	}
	for in, want := range tests {
		if got := fxName(in); got != want {
			t.Errorf("fxName(%q) = %q, want %q", in, got, want)
		}
	}
}
