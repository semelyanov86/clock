// Package app wires the data sources, renderer, and device together: it keeps a
// snapshot store fed by periodic fetchers and a frame loop that renders and
// pushes the background to the device on a fixed cadence. The live clock is the
// device's native layer, created once and kept on top across background pushes.
//
// The service is the only writer of the dial pair: a one-shot --push run while
// it is active costs at most one displayed frame (the loop re-reads the dial on
// screen after any uncertain switch), but it is not coordinated with the loop.
package app

import (
	"context"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/divoom"
	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
)

const (
	// fetchTimeout bounds every external fetch.
	fetchTimeout = 30 * time.Second
	// defaultPrimeWait is how long the first frame waits for the initial round of
	// fetches; a slow optional source then fills in on a later frame.
	defaultPrimeWait = 15 * time.Second
	// defaultShutdownBudget bounds how long Run waits for its workers to stop.
	defaultShutdownBudget = 10 * time.Second
	// defaultReadyBudget bounds the wait for the first frame before readiness
	// is reported as degraded; it stays well under the unit's TimeoutStartSec.
	defaultReadyBudget = 90 * time.Second
	// defaultRecoverCooldown is the minimum time between two display power
	// cycles, so a device that stays unreachable is not flashed every minute.
	defaultRecoverCooldown = 5 * time.Minute
	// maxScreenOnTimeout caps the compensating "screen on" command; it is tiny
	// and must fit into the shutdown window even with a long device timeout.
	maxScreenOnTimeout = 15 * time.Second
	// photoTimeout bounds fetching one photo, which may include converting a
	// video.
	photoTimeout = 2 * time.Minute
	// photoPoll is how often the app checks whether the last photo was shown
	// and fetches the next one; it is also the pause after a failure.
	photoPoll = time.Minute
	// newsCount is how many headlines are kept for rotation.
	newsCount = 9
)

// WeatherSource fetches the weather.
type WeatherSource interface {
	Fetch(ctx context.Context) (model.Weather, error)
}

// PortfolioSource fetches the portfolio.
type PortfolioSource interface {
	Portfolio(ctx context.Context) (model.Portfolio, error)
}

// FinanceSource fetches the personal finances of the current month.
type FinanceSource interface {
	Fetch(ctx context.Context) (model.Finances, error)
}

// NewsSource fetches market-review headlines.
type NewsSource interface {
	News(ctx context.Context, n int) ([]model.NewsItem, error)
}

// QuoteSource fetches instrument quotes by symbol.
type QuoteSource interface {
	Quotes(ctx context.Context, symbols []string) (map[string]model.Instrument, error)
}

// QuoteTextSource fetches text quotes (Wikiquote, favqs).
type QuoteTextSource interface {
	Fetch(ctx context.Context) ([]model.Quote, error)
}

// UsageSource fetches one provider's short and long rate-limit windows.
type UsageSource interface {
	Fetch(ctx context.Context) (model.ProviderUsage, error)
}

// PhotoSource picks a random picture or video from the photo library.
type PhotoSource interface {
	Random(ctx context.Context) (model.Photo, error)
}

// Renderer renders one frame.
type Renderer interface {
	Render(snap model.Snapshot, frame int) (render.Frame, error)
}

// Device is the subset of the divoom client the app needs. The wire format
// (command payloads, item fields, multipart layout) lives in package divoom;
// the app only decides what to show and when.
type Device interface {
	Ping(ctx context.Context) error
	CreateLocalClock(ctx context.Context, name string, items []divoom.ClockItem, itemIDList []string, background []byte) (int, error)
	PatchDialBg(ctx context.Context, clockID int, background []byte) error
	CreateBundleClock(ctx context.Context, name string, items []divoom.ClockItem, itemIDList []string, b divoom.Bundle) (int, error)
	PatchDialBundle(ctx context.Context, clockID int, b divoom.Bundle, patches []divoom.ItemPatch) error
	SetClockSelect(ctx context.Context, clockID int) error
	CurrentClockID(ctx context.Context) (int, error)
	SetBrightness(ctx context.Context, level int) error
	GetBrightness(ctx context.Context) (int, error)
	OnOffScreen(ctx context.Context, on bool) error
	SetAmbientLight(ctx context.Context, light divoom.AmbientLight) error
	GetAmbientLight(ctx context.Context) (divoom.AmbientLight, error)
}

// Deps are the wired dependencies. Source fields may be nil when their
// credentials are absent; the app skips them and logs a warning.
type Deps struct {
	Weather     WeatherSource
	Portfolio   PortfolioSource
	Finances    FinanceSource
	News        NewsSource
	Quotes      QuoteSource
	History     HistorySource
	QuoteText   QuoteTextSource
	QuoteBackup QuoteTextSource // fills the quote card until QuoteText answers
	Claude      UsageSource
	Codex       UsageSource
	Antigravity UsageSource
	Photos      PhotoSource
	Renderer    Renderer
	Device      Device
	// Ready, when set, is called once after the first frame was attempted,
	// with a short status ("ok" or the reason the frame did not reach the
	// device). The command uses it for the systemd readiness notification.
	Ready func(status string)
}

// App is the running service.
type App struct {
	cfg   config.Config
	log   *slog.Logger
	deps  Deps
	store *store

	// dials are the two identical dials the frame loop alternates between. The
	// Times Frame redraws the backdrop only when Channel/SetClockSelectId names a
	// dial other than the one on screen: pushing every frame to the same id
	// leaves the display frozen on whatever page it booted with, even though the
	// device stores each new background. Alternating makes every select a real
	// switch, and the dial being switched to already carries the fresh frame, so
	// no stale or foreign page is ever shown. A 0 slot is created on first use.
	dials [2]int
	// next is the slot the next frame is written to — the dial believed to be
	// off screen. It only flips after a confirmed patch and select, so a failed
	// write retries the same off-screen dial instead of re-selecting the one
	// already shown (a select of the dial on screen is a silent no-op).
	next int
	// resync asks the next push to read which dial is on screen before
	// choosing next: at startup and after a select whose outcome is unknown.
	resync bool
	// videoDial is a third dial, with an image element that plays the clips of
	// the photo page. It is not part of the pair: after it, either dial of the
	// pair is a real switch. 0 = created on first use.
	videoDial int
	// onPhoto is set while the last frame was the photo page, which stays for
	// Intervals.Photo. Only the frame loop uses it.
	onPhoto bool

	// Scheduled-write retry policy (brightness, ambient light). Overridable in
	// tests; the night-time WireGuard tunnel can briefly drop, and a scheduled
	// write is a single shot (unlike the frame loop, which retries every tick), so
	// retry to ride it out — but never past the next scheduled point.
	retryInitial  time.Duration
	retryMax      time.Duration
	retryDeadline time.Duration

	// Side-light randomiser. rnd is only touched by the ambient scheduler
	// goroutine; lastAmbientEffect is the effect used on the previous switch-on
	// (-1 = none yet) so today's look differs from yesterday's.
	rnd               *rand.Rand
	lastAmbientEffect int

	// lastQuotes is the latest quote seen per requested symbol, so a symbol
	// missing from a partial batch keeps its last value instead of vanishing
	// from the page. Only touched by doMarkets, which never runs concurrently.
	lastQuotes map[string]model.Instrument

	// Display-recovery policy. After running a background push every frame for
	// hours, the Times Frame starts rejecting uploads ("dial image upload
	// failed" / timeouts) until the screen is power-cycled. recoverAfter is the
	// number of consecutive failed device writes that triggers an automatic
	// off→on cycle; recoverPause is the settle time between off and on;
	// recoverCooldown spaces two cycles apart. Overridable in tests.
	recoverAfter    int
	recoverPause    time.Duration
	recoverCooldown time.Duration
	lastRecovery    time.Time
	// screenOffPending is set while a recovery may have left the screen off
	// and no "on" has been confirmed yet; every tick and shutdown retry it.
	// With a state directory it is also kept on disk (screenMarker), so a
	// restart that follows an unconfirmed "on" still turns the screen back on.
	screenOffPending bool

	primeWait      time.Duration
	readyBudget    time.Duration
	shutdownBudget time.Duration
	now            func() time.Time
	readyOnce      sync.Once
}

// New constructs the application.
func New(cfg config.Config, log *slog.Logger, deps Deps) *App {
	a := &App{
		cfg:               cfg,
		log:               log,
		deps:              deps,
		store:             newStore(cfg.Intervals),
		dials:             [2]int{cfg.Device.ClockID, cfg.Device.ClockIDAlt},
		videoDial:         cfg.Device.ClockIDVideo,
		retryInitial:      30 * time.Second,
		retryMax:          2 * time.Minute,
		retryDeadline:     10 * time.Minute,
		recoverAfter:      3,
		recoverPause:      3 * time.Second,
		recoverCooldown:   defaultRecoverCooldown,
		rnd:               NewRand(),
		lastAmbientEffect: -1,
		lastQuotes:        map[string]model.Instrument{},
		primeWait:         defaultPrimeWait,
		readyBudget:       defaultReadyBudget,
		shutdownBudget:    defaultShutdownBudget,
		now:               time.Now,
	}
	// A pinned dial may already be on screen after a restart; find out before
	// the first write instead of spending the first frame on a no-op select.
	a.resync = a.dials[0] != 0 || a.dials[1] != 0
	return a
}

// NewRand returns a seeded generator for the side-light randomiser. It is
// exported so one-shot commands can draw the same kind of look as the scheduler.
func NewRand() *rand.Rand { return rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64())) }

// Run starts the schedulers and fetchers, then renders and pushes on the frame
// interval until ctx is cancelled, alternating between the two dials (creating
// either one that is not pinned yet). Run owns every goroutine it starts: on
// return they have stopped, or the shutdown budget ran out (logged).
func (a *App) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		a.waitWorkers(&wg)
		a.restoreScreen(ctx)
	}()

	// A previous run may have switched the screen off for a recovery and died
	// before the "on" was confirmed; the first tick turns it back on.
	a.loadScreenMarker()

	// Readiness is reported after the first frame, or as degraded once
	// readyBudget passed — the first frame alone may take several device
	// timeouts, longer than the unit's start timeout.
	readyTimer := time.AfterFunc(a.readyBudget, func() {
		a.signalReady(fmt.Errorf("%w after %s", errFirstFramePending, a.readyBudget))
	})
	defer readyTimer.Stop()

	// The schedulers depend on neither the data nor the first frame.
	wg.Go(func() { a.runBrightnessSchedule(runCtx) })
	wg.Go(func() { a.runAmbientSchedule(runCtx) })

	// Data and the device check proceed together; the first frame waits for the
	// data at most primeWait.
	primed := a.startFetchers(runCtx, &wg)
	pctx, pcancel := context.WithTimeout(runCtx, a.cfg.Device.Timeout)
	if err := a.deps.Device.Ping(pctx); err != nil {
		a.log.Warn("device not reachable at startup; will keep retrying", "err", err)
	}
	pcancel()
	a.waitPrimed(runCtx, primed)
	if ctx.Err() != nil {
		a.log.Info("shutting down before the first frame")
		return nil
	}

	// No startup select is needed: every frame ends in a select of the dial it
	// just wrote, which also brings the dashboard back if the device drifted to
	// another clock.
	frame, started := 0, time.Now()
	fails, err := a.pushAndMaybeRecover(runCtx, frame, 0)
	readyTimer.Stop()
	a.signalReady(err)
	timer := time.NewTimer(a.untilNext(started))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			a.log.Info("shutting down")
			return nil
		case <-timer.C:
			// A tick and the shutdown can be ready together (after a long frame);
			// select picks at random, so the shutdown is checked again here.
			if ctx.Err() != nil {
				a.log.Info("shutting down")
				return nil
			}
			frame++
			started = time.Now()
			fails, _ = a.pushAndMaybeRecover(runCtx, frame, fails)
			timer.Reset(a.untilNext(started))
		}
	}
}

// untilNext is how long the frame whose push began at started stays before the
// next one is due; the photo page has a shorter time of its own.
func (a *App) untilNext(started time.Time) time.Duration {
	stay := a.cfg.Intervals.Frame
	if a.onPhoto && a.cfg.Intervals.Photo > 0 {
		stay = a.cfg.Intervals.Photo
	}
	return max(0, stay-time.Since(started))
}

// errFirstFramePending is the readiness status when the first frame has not
// finished within readyBudget.
var errFirstFramePending = errors.New("first frame still pending")

// waitPrimed waits until every source finished its first round or primeWait
// passed, whichever comes first.
func (a *App) waitPrimed(ctx context.Context, primed <-chan struct{}) {
	timer := time.NewTimer(a.primeWait)
	defer timer.Stop()
	select {
	case <-primed:
	case <-timer.C:
		a.log.Info("first frame without the slowest sources; they fill in on later frames",
			"waited", a.primeWait.String())
	case <-ctx.Done():
	}
}

// waitWorkers waits for the goroutines Run started, within shutdownBudget.
func (a *App) waitWorkers(wg *sync.WaitGroup) {
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	timer := time.NewTimer(a.shutdownBudget)
	defer timer.Stop()
	select {
	case <-done:
	case <-timer.C:
		a.log.Warn("shutdown budget exceeded; some workers are still stopping", "budget", a.shutdownBudget.String())
	}
}

// signalReady reports readiness once: with the first frame's outcome, or as
// degraded when readyBudget ran out first.
func (a *App) signalReady(err error) {
	if a.deps.Ready == nil {
		return
	}
	a.readyOnce.Do(func() {
		status := "ok"
		if err != nil {
			status = "degraded: first frame not shown: " + err.Error()
		}
		a.deps.Ready(status)
	})
}

// pushStage names where a frame failed.
type pushStage string

const (
	stageRender pushStage = "render"
	stageCreate pushStage = "create"
	stagePatch  pushStage = "patch"
	stageSelect pushStage = "select"
)

// PushError is a frame that did not reach the display, with the stage that
// failed. Only device stages count towards display recovery.
type PushError struct {
	Stage   pushStage
	ClockID int
	Err     error
}

func (e *PushError) Error() string {
	if e.ClockID != 0 {
		return fmt.Sprintf("%s dial %d: %v", e.Stage, e.ClockID, e.Err)
	}
	return fmt.Sprintf("%s: %v", e.Stage, e.Err)
}

func (e *PushError) Unwrap() error { return e.Err }

// deviceFault reports whether err is a failed device write (as opposed to a
// local render failure, which a display power cycle cannot fix).
func deviceFault(err error) bool {
	var pe *PushError
	return errors.As(err, &pe) && pe.Stage != stageRender
}

// pushAndMaybeRecover pushes one frame and tracks consecutive device failures
// across calls via failCount. Once a run of failures reaches recoverAfter (and
// the cooldown since the last cycle has passed), it power-cycles the display to
// clear the device's wedged upload path. Returns the updated count and the
// frame's error.
func (a *App) pushAndMaybeRecover(ctx context.Context, frame, failCount int) (int, error) {
	// While stopping, the shutdown path (restoreScreen) makes the one bounded
	// attempt; a tick must not add another.
	if a.screenOffPending && ctx.Err() == nil {
		a.screenOn(ctx)
	}
	err := a.pushFrame(ctx, frame)
	switch {
	case err == nil:
		return 0, nil
	case !deviceFault(err):
		return failCount, err // a render failure says nothing about the device
	}
	failCount++
	if a.recoverAfter <= 0 || failCount < a.recoverAfter {
		return failCount, err
	}
	if !a.lastRecovery.IsZero() && a.now().Sub(a.lastRecovery) < a.recoverCooldown {
		return failCount, err
	}
	a.recoverDisplay(ctx, failCount)
	return 0, err
}

// recoverDisplay power-cycles the screen (off→on) to clear the device's wedged
// image-upload path after repeated failed pushes — the automated equivalent of
// toggling the screen by hand. Once "off" may have reached the device, an "on"
// is always sent, on a context detached from cancellation (see screenOn), and
// retried on later ticks and at shutdown until it is confirmed.
func (a *App) recoverDisplay(ctx context.Context, failures int) {
	a.log.Warn("background push failing repeatedly; power-cycling display to recover",
		"consecutiveFailures", failures)
	a.lastRecovery = a.now()

	// Pending before the command: a timed-out "off" may still have been applied.
	a.screenOffPending = true
	a.saveScreenMarker()
	offCtx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	err := a.deps.Device.OnOffScreen(offCtx, false)
	cancel()
	if err != nil {
		a.log.Warn("recovery: screen off", "err", err)
	} else {
		timer := time.NewTimer(a.recoverPause)
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
		timer.Stop()
	}
	if a.screenOn(ctx) {
		a.log.Info("recovery: display power-cycled")
	}
}

// screenOn sends the compensating "screen on". It runs detached from ctx's
// cancellation — a shutdown must not leave the display dark — but bounded by a
// short timeout. It reports whether the device confirmed.
func (a *App) screenOn(ctx context.Context) bool {
	onCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), min(a.cfg.Device.Timeout, maxScreenOnTimeout))
	defer cancel()
	if err := a.deps.Device.OnOffScreen(onCtx, true); err != nil {
		a.log.Warn("recovery: screen on failed; will retry", "err", err)
		return false
	}
	a.screenOffPending = false
	a.clearScreenMarker()
	return true
}

// screenMarkerName is the file in the state directory that records a recovery
// whose compensating "on" is not confirmed yet.
const screenMarkerName = "screen-off-pending"

func (a *App) screenMarker() string {
	if a.cfg.StateDir == "" {
		return ""
	}
	return filepath.Join(a.cfg.StateDir, screenMarkerName)
}

// saveScreenMarker records, before the "off" is sent, that the screen may be
// left off. A failure only costs the restart guarantee, so it is logged.
func (a *App) saveScreenMarker() {
	path := a.screenMarker()
	if path == "" {
		return
	}
	stamp := []byte(a.now().UTC().Format(time.RFC3339) + "\n")
	if err := hardening.WriteFileAtomic(path, stamp, 0o600); err != nil {
		a.log.Warn("recovery: record pending screen-on; a restart will not retry it", "err", err)
	}
}

func (a *App) clearScreenMarker() {
	path := a.screenMarker()
	if path == "" {
		return
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		a.log.Warn("recovery: clear pending screen-on marker", "err", err)
	}
}

// loadScreenMarker picks up a recovery a previous run left unconfirmed.
func (a *App) loadScreenMarker() {
	path := a.screenMarker()
	if path == "" {
		return
	}
	_, err := os.Stat(path)
	switch {
	case err == nil:
		a.screenOffPending = true
		a.log.Warn("a previous run may have left the screen off; turning it on")
	case !errors.Is(err, fs.ErrNotExist):
		a.log.Warn("read pending screen-on marker", "err", err)
	}
}

// restoreScreen is the shutdown path of screenOn.
func (a *App) restoreScreen(ctx context.Context) {
	if a.screenOffPending {
		a.screenOn(ctx)
	}
}

// pushFrame renders the current snapshot and shows it on the device.
func (a *App) pushFrame(ctx context.Context, frame int) error {
	start := time.Now()
	snap := a.store.snapshot(a.now())
	out, err := a.deps.Renderer.Render(snap, frame)
	if err != nil {
		a.log.Error("render frame", "frame", frame, "err", err)
		return &PushError{Stage: stageRender, Err: err}
	}
	a.onPhoto = out.Photo
	if out.Photo {
		// Used up even when the push fails: a picture the device rejects must not
		// come back on every turn.
		a.store.usePhoto()
	}
	rendered := time.Now()
	err = a.showFrame(ctx, out)
	took := time.Since(start)
	if err != nil {
		a.log.Warn("push frame", "frame", frame, "took", took.String(), "err", err)
		return err
	}
	a.log.Debug("frame shown", "frame", frame, "bytes", len(out.JPEG), "clip", len(out.Clip),
		"render", rendered.Sub(start).String(), "device", time.Since(rendered).String())
	if iv := a.cfg.Intervals.Frame; iv > 0 && took > iv {
		// The ticker drops the ticks this frame overran; say so.
		a.log.Warn("frame took longer than the frame interval; ticks were skipped",
			"took", took.String(), "interval", iv.String())
	}
	return nil
}

// showFrame puts a frame on screen: a video on its own dial, anything else on
// the off-screen dial of the pair.
func (a *App) showFrame(ctx context.Context, f render.Frame) error {
	if len(f.Clip) > 0 {
		return a.showClip(ctx, f)
	}
	return a.show(ctx, f.JPEG)
}

// clipName is the name of the video element's file inside a bundle.
const clipName = "clip.webp"

// showClip writes the clip and its still into the video dial and selects it.
// Another dial is always on screen before it (the photo page is one of several),
// so the select is a real switch. If it fails, the dial of the pair that is next
// stays off screen either way, so the pair needs no resync.
func (a *App) showClip(ctx context.Context, f render.Frame) error {
	bundle := divoom.Bundle{Background: f.JPEG, Name: clipName, Image: f.Clip}
	if a.videoDial == 0 {
		if err := a.createVideoDial(ctx, bundle, f.ClipBox); err != nil {
			return err
		}
	} else {
		s, b := render.NativeClockSlot(), f.ClipBox
		pctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
		err := a.deps.Device.PatchDialBundle(pctx, a.videoDial, bundle, []divoom.ItemPatch{
			{Index: 0, Patch: divoom.ItemFields{BundleImage: clipName, X: b.Min.X, Y: b.Min.Y, W: b.Dx(), H: b.Dy()}},
			{Index: 1, Patch: divoom.ItemFields{X: s.X, Y: s.Y, W: s.W, H: s.H, Size: s.Size}},
		})
		cancel()
		if err != nil {
			return &PushError{Stage: stagePatch, ClockID: a.videoDial, Err: err}
		}
	}
	sctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	defer cancel()
	if err := a.deps.Device.SetClockSelect(sctx, a.videoDial); err != nil {
		return &PushError{Stage: stageSelect, ClockID: a.videoDial, Err: err}
	}
	return nil
}

// createVideoDial creates the video dial: the clip as an image element under
// the native clock.
func (a *App) createVideoDial(ctx context.Context, bundle divoom.Bundle, box image.Rectangle) error {
	items := append([]divoom.ClockItem{{
		ItemID:    "clip",
		Disp:      13, // NET_PIC, the image slot that animates a WebP
		X:         box.Min.X,
		Y:         box.Min.Y,
		W:         box.Dx(),
		H:         box.Dy(),
		Font:      a.cfg.Device.ClockFont, // unused, but must be a valid id
		Alig:      4,
		Color1:    "#FFFFFF",
		Color2:    "#000000",
		ImageAddr: clipName,
		Transp:    100,
		Hier:      1,
	}}, a.clockItems()...)
	const name = "Clock Video"
	cctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	defer cancel()
	id, err := a.deps.Device.CreateBundleClock(cctx, name, items, []string{"clip", "time_main"}, bundle)
	if err != nil {
		return &PushError{Stage: stageCreate, Err: err}
	}
	if id == a.dials[0] || id == a.dials[1] {
		return &PushError{Stage: stageCreate, ClockID: id, Err: errors.New("device returned the id of a dashboard dial")}
	}
	a.videoDial = id
	a.log.Info("created local clock", "clockId", id, "name", name,
		"hint", "pin it via DIVOOM_CLOCK_ID_VIDEO to reuse across restarts")
	return nil
}

// show writes jpeg into the off-screen dial of the pair and selects it,
// creating that dial first when its slot is not pinned yet. Write and select
// each get their own device timeout.
func (a *App) show(ctx context.Context, jpeg []byte) error {
	if a.resync {
		a.syncSlot(ctx)
	}
	slot := a.next
	id := a.dials[slot]
	if id == 0 {
		return a.createDial(ctx, slot, jpeg)
	}

	// Write the frame into the dial that is currently off screen, then select it.
	// ReplaceDialBg only updates a cache the Times Frame never displays, and a
	// select of the dial already on screen is a no-op, so this alternation is what
	// actually puts a new page in front of the user.
	pctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	err := a.deps.Device.PatchDialBg(pctx, id, jpeg)
	cancel()
	if err != nil {
		// The dial on screen did not change: retry this same slot next tick.
		return &PushError{Stage: stagePatch, ClockID: id, Err: err}
	}
	sctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	err = a.deps.Device.SetClockSelect(sctx, id)
	cancel()
	if err != nil {
		// The switch may or may not have happened: ask the device next time.
		a.resync = true
		return &PushError{Stage: stageSelect, ClockID: id, Err: err}
	}
	a.next = 1 - slot
	return nil
}

// syncSlot reads which dial is on screen and points next at the other one of
// the pair. When a foreign dial is on screen, next stays: either dial of the
// pair is then a real switch. A failed read keeps resync set, so every frame
// asks again until the device answers; meanwhile the frames keep alternating,
// which makes at least every other select a real switch.
func (a *App) syncSlot(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	cur, err := a.deps.Device.CurrentClockID(cctx)
	cancel()
	if err != nil {
		a.log.Warn("read current dial; keeping the planned slot and asking again next frame", "slot", a.next, "err", err)
		return
	}
	a.resync = false
	a.planAround(cur)
}

// planAround points next at the dial of the pair that is not cur.
func (a *App) planAround(cur int) {
	for slot, id := range a.dials {
		if id != 0 && id == cur {
			a.next = 1 - slot
			return
		}
	}
}

// dialEnv names the variable that pins each dial slot across restarts.
var dialEnv = [2]string{"DIVOOM_CLOCK_ID", "DIVOOM_CLOCK_ID_B"}

// createDial creates the dial for one buffer slot with the freshly rendered
// frame as its backdrop and brings it on screen.
func (a *App) createDial(ctx context.Context, slot int, background []byte) error {
	name := "Clock Dashboard"
	if slot > 0 {
		name = fmt.Sprintf("Clock Dashboard %d", slot+1)
	}

	cctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	id, err := a.deps.Device.CreateLocalClock(cctx, name, a.clockItems(), []string{"time_main"}, background)
	cancel()
	if err != nil {
		return &PushError{Stage: stageCreate, Err: err}
	}
	if other := a.dials[1-slot]; other != 0 && other == id {
		return &PushError{Stage: stageCreate, ClockID: id,
			Err: fmt.Errorf("device returned the id of the other dial (%s)", dialEnv[1-slot])}
	}
	a.dials[slot] = id
	a.log.Info("created local clock", "clockId", id, "name", name,
		"hint", "pin it via "+dialEnv[slot]+" to reuse across restarts")

	sctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	err = a.deps.Device.SetClockSelect(sctx, id)
	cancel()
	if err != nil {
		a.resync = true
		return &PushError{Stage: stageSelect, ClockID: id, Err: err}
	}
	a.next = 1 - slot
	return nil
}

// ErrRedrawUnconfirmed reports a one-shot push whose frame may not be on
// screen: it went into the dial already shown (the Times Frame does not redraw
// on a re-select), or the dial on screen could not be read.
var ErrRedrawUnconfirmed = errors.New("redraw unconfirmed")

// PushOnce shows one already rendered frame, for the one-shot --push command.
// It uses the same double buffer as the service: it reads which dial is on
// screen and writes the other one. With no dial pinned it creates one (as the
// service does). With only DIVOOM_CLOCK_ID pinned it writes that dial and
// reports ErrRedrawUnconfirmed when that dial is already on screen, instead of
// creating a second dial on every run. A failed read of the dial on screen
// also ends in ErrRedrawUnconfirmed, after the frame was written. A video goes
// to the video dial, which is created when it is not pinned.
func (a *App) PushOnce(ctx context.Context, f render.Frame) error {
	if len(f.Clip) > 0 {
		return a.pushClipOnce(ctx, f)
	}
	jpeg := f.JPEG
	if a.dials[0] == 0 {
		// Nothing pinned (config rejects a lone DIVOOM_CLOCK_ID_B): the new dial
		// is created and selected, which is always a real switch.
		return a.show(ctx, jpeg)
	}

	cctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	cur, readErr := a.deps.Device.CurrentClockID(cctx)
	cancel()
	a.resync, a.next = false, 0
	if readErr == nil {
		a.planAround(cur)
	}
	single := a.dials[1] == 0
	if single {
		a.next = 0 // never create a second dial from a one-shot run
	}
	if err := a.show(ctx, jpeg); err != nil {
		return err
	}
	switch {
	case readErr != nil:
		return fmt.Errorf("%w: could not read the dial on screen: %w", ErrRedrawUnconfirmed, readErr)
	case single && cur == a.dials[0]:
		return fmt.Errorf("%w: frame written to the dial on screen; pin DIVOOM_CLOCK_ID_B for a second dial", ErrRedrawUnconfirmed)
	}
	return nil
}

// pushClipOnce is PushOnce for a video. There is one video dial, so a run while
// it is on screen cannot make the device redraw it.
func (a *App) pushClipOnce(ctx context.Context, f render.Frame) error {
	created := a.videoDial == 0
	cctx, cancel := context.WithTimeout(ctx, a.cfg.Device.Timeout)
	cur, readErr := a.deps.Device.CurrentClockID(cctx)
	cancel()
	if err := a.showClip(ctx, f); err != nil {
		return err
	}
	switch {
	case created:
		return nil
	case readErr != nil:
		return fmt.Errorf("%w: could not read the dial on screen: %w", ErrRedrawUnconfirmed, readErr)
	case cur == a.videoDial:
		return fmt.Errorf("%w: the video dial was already on screen", ErrRedrawUnconfirmed)
	}
	return nil
}

func (a *App) clockItems() []divoom.ClockItem { return ClockItems(a.cfg.Device.ClockFont) }

// ClockItems builds the native clock layer (disp 4 HOUR_MIN) overlaid on the
// background. The device must be set to Europe/Berlin + 24h in the Divoom app.
func ClockItems(font int) []divoom.ClockItem {
	s := render.NativeClockSlot()
	return []divoom.ClockItem{{
		ItemID: "time_main",
		Disp:   4,
		X:      s.X,
		Y:      s.Y,
		W:      s.W,
		H:      s.H,
		Size:   s.Size,
		Font:   font,
		Alig:   4, // left, hugging the clock box
		Color1: "#EAF2FF",
		Color2: "#0B0E14",
		Transp: 100,
		Hier:   2,
	}}
}

// Prime fetches every source once (used by the one-shot preview mode).
func (a *App) Prime(ctx context.Context) { a.refreshAll(ctx) }

// Snapshot returns the current data snapshot.
func (a *App) Snapshot(now time.Time) model.Snapshot { return a.store.snapshot(now) }

// fetchers lists every source refresh with its interval.
func (a *App) fetchers() []struct {
	interval time.Duration
	fn       func(context.Context)
} {
	iv := a.cfg.Intervals
	return []struct {
		interval time.Duration
		fn       func(context.Context)
	}{
		{iv.Weather, a.doWeather},
		{iv.Markets, a.doMarkets},
		{iv.History, a.doHistory},
		{iv.Portfolio, a.doPortfolio},
		{iv.Finances, a.doFinances},
		{iv.News, a.doNews},
		{iv.Quote, a.doQuoteText},
		{iv.Claude, a.doClaude},
		{iv.Codex, a.doCodex},
		{iv.Antigravity, a.doAntigravity},
		{photoPoll, a.doPhoto},
	}
}

// refreshAll fetches every source once, in parallel, and waits for all of them
// (each is bounded by fetchTimeout).
func (a *App) refreshAll(ctx context.Context) {
	var wg sync.WaitGroup
	for _, f := range a.fetchers() {
		wg.Go(func() { f.fn(ctx) })
	}
	wg.Wait()
}

// startFetchers launches one goroutine per source, tracked by wg. Each fetches
// at once and then on its own interval. The returned channel closes when every
// source has finished its first round.
func (a *App) startFetchers(ctx context.Context, wg *sync.WaitGroup) <-chan struct{} {
	fs := a.fetchers()
	var first sync.WaitGroup
	first.Add(len(fs))
	for _, f := range fs {
		wg.Go(func() { a.periodic(ctx, f.interval, f.fn, first.Done) })
	}
	primed := make(chan struct{})
	wg.Go(func() {
		first.Wait()
		close(primed)
	})
	return primed
}

// periodic runs fn once, reports that through primed, then runs it on every
// tick until ctx ends. A non-positive interval runs fn only once.
func (a *App) periodic(ctx context.Context, interval time.Duration, fn func(context.Context), primed func()) {
	fn(ctx)
	primed()
	if interval <= 0 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			fn(ctx)
		}
	}
}

// runBrightnessSchedule sleeps until each configured time-of-day and sets the
// display brightness then, in CLOCK_TZ (the same zone the native clock uses).
// It loops forever, re-arming for the next point (today or tomorrow), until ctx
// is cancelled. No-op when the schedule is empty.
func (a *App) runBrightnessSchedule(ctx context.Context) {
	if len(a.cfg.BrightnessSchedule) == 0 {
		return
	}
	loc, err := time.LoadLocation(a.cfg.ClockTZ)
	if err != nil { // CLOCK_TZ is validated at load, so this is defensive.
		a.log.Error("brightness schedule disabled: load timezone", "tz", a.cfg.ClockTZ, "err", err)
		return
	}
	a.log.Info("brightness schedule active", "tz", a.cfg.ClockTZ, "points", len(a.cfg.BrightnessSchedule))

	followSchedule(ctx, time.Now().In(loc),
		func(t time.Time) (time.Duration, int) { return nextBrightnessEvent(t, a.cfg.BrightnessSchedule) },
		func(at time.Time, level int) {
			a.log.Info("next brightness change", "at", at.Format("2006-01-02T15:04 MST"),
				"level", level, "in", time.Until(at).Round(time.Second).String())
		},
		func(level int, until time.Time) { a.setBrightness(ctx, level, until) })
}

// followSchedule applies the points of a daily schedule at their times until
// ctx ends. next reports the wait from a time to the following point and that
// point; announce logs each upcoming point; apply performs one point and must
// finish by until, when the following point is due.
//
// The schedule advances from the points' own times, never from the clock after
// an apply: a write (with its retries and read-back) that runs past the
// following point therefore never skips it — that point is applied as soon as
// the write returns. A wake-up so late that further points have passed (a
// suspended host) applies only the latest point due, whose state is the one
// the schedule wants now.
func followSchedule[T any](ctx context.Context, start time.Time, next func(time.Time) (time.Duration, T),
	announce func(at time.Time, p T), apply func(p T, until time.Time),
) {
	// Wall-clock arithmetic: a schedule is about times of day, and the monotonic
	// clock stops while a VM is paused.
	start = start.Round(0)
	wait, point := next(start)
	at := start.Add(wait)
	for {
		announce(at, point)
		if !sleepUntil(ctx, time.Until(at)) {
			return
		}
		wait, following := next(at)
		until := at.Add(wait)
		for now := time.Now().Round(0); !until.After(now); {
			at, point = until, following
			wait, following = next(at)
			until = at.Add(wait)
		}
		apply(point, until)
		at, point = until, following
	}
}

// deviceCtx bounds one device call by the device timeout and by until, the
// time the next scheduled point takes over (zero: no such bound).
func (a *App) deviceCtx(ctx context.Context, until time.Time) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(a.cfg.Device.Timeout)
	if !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	return context.WithDeadline(ctx, deadline)
}

// sleepUntil waits for d or until ctx ends; it reports whether d elapsed.
func sleepUntil(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// setBrightness applies one brightness level and reads it back to confirm it
// took effect. until is when the next scheduled point takes over.
func (a *App) setBrightness(ctx context.Context, level int, until time.Time) {
	ok := a.applyWithRetry(ctx, "scheduled brightness", until, func(c context.Context) error {
		return a.deps.Device.SetBrightness(c, level)
	}, "level", level)
	if ok {
		a.verifyBrightness(ctx, level, until)
	}
}

// applyWithRetry performs one scheduled device write, retrying transient
// device/network failures with backoff (the tunnel can drop for a minute or
// two overnight). Attempts stop at retryDeadline or at until — the next
// scheduled point — whichever is earlier, so a late success can never apply a
// command that a newer point has already superseded. what names the write and
// attrs are added to every log line. It reports whether the write went through.
func (a *App) applyWithRetry(ctx context.Context, what string, until time.Time, write func(context.Context) error, attrs ...any) bool {
	deadline := time.Now().Add(a.retryDeadline)
	if !until.IsZero() && until.Before(deadline) {
		deadline = until
	}
	backoff := a.retryInitial

	for attempt := 1; ; attempt++ {
		attemptEnd := time.Now().Add(a.cfg.Device.Timeout)
		if deadline.Before(attemptEnd) {
			attemptEnd = deadline
		}
		wctx, cancel := context.WithDeadline(ctx, attemptEnd)
		err := write(wctx)
		cancel()
		if err == nil {
			a.log.Info("set "+what, append(attrs, "attempt", attempt)...)
			return true
		}

		if ctx.Err() != nil || time.Now().Add(backoff).After(deadline) {
			a.log.Warn("set "+what+": giving up", append(attrs, "attempts", attempt, "err", err)...)
			return false
		}
		a.log.Warn("set "+what+": will retry", append(attrs, "attempt", attempt, "backoff", backoff.String(), "err", err)...)

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		if backoff < a.retryMax {
			backoff = min(backoff*2, a.retryMax)
		}
	}
}

// verifyBrightness reads the brightness back and warns if it does not match what
// was just set (a "command accepted but no effect" case the set alone can't
// catch). A failed read-back is only a warning — the set itself succeeded. The
// read ends by until, the next scheduled point.
func (a *App) verifyBrightness(ctx context.Context, want int, until time.Time) {
	vctx, cancel := a.deviceCtx(ctx, until)
	defer cancel()
	got, err := a.deps.Device.GetBrightness(vctx)
	if err != nil {
		a.log.Warn("verify brightness: read-back failed", "want", want, "err", err)
		return
	}
	if got != want {
		a.log.Warn("verify brightness: mismatch after set", "want", want, "got", got)
		return
	}
	a.log.Info("verify brightness: confirmed", "level", got)
}

// nextBrightnessEvent returns how long to wait until the next scheduled point
// and the level to set then. now must already be in the schedule's timezone;
// schedule must be non-empty.
func nextBrightnessEvent(now time.Time, schedule []config.BrightnessPoint) (time.Duration, int) {
	wait, point := nextScheduledEvent(now, schedule, func(p config.BrightnessPoint) (int, int) {
		return p.Hour, p.Min
	})
	return wait, point.Level
}

// nextScheduledEvent returns how long to wait until the earliest upcoming point
// of a daily schedule and that point. timeOfDay reports a point's hour and
// minute. now must already be in the schedule's timezone; points must be
// non-empty. Points earlier than now roll over to tomorrow.
func nextScheduledEvent[T any](now time.Time, points []T, timeOfDay func(T) (hour, min int)) (time.Duration, T) {
	var (
		best time.Duration = -1
		next T
	)
	for _, p := range points {
		hour, minute := timeOfDay(p)
		t := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, now.Location())
		if !t.After(now) {
			t = t.AddDate(0, 0, 1)
		}
		if d := t.Sub(now); best < 0 || d < best {
			best, next = d, p
		}
	}
	return best, next
}

func (a *App) doWeather(ctx context.Context) {
	if a.deps.Weather == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	w, err := a.deps.Weather.Fetch(ctx)
	if err != nil {
		a.store.fail(srcWeather)
		a.log.Warn("fetch weather", "err", err)
		return
	}
	a.store.setWeather(w, a.now())
}

func (a *App) doPortfolio(ctx context.Context) {
	if a.deps.Portfolio == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	p, err := a.deps.Portfolio.Portfolio(ctx)
	if err != nil {
		a.store.fail(srcPortfolio)
		a.log.Warn("fetch portfolio", "err", err)
		return
	}
	a.store.setPortfolio(p, a.now())
}

func (a *App) doFinances(ctx context.Context) {
	if a.deps.Finances == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	f, err := a.deps.Finances.Fetch(ctx)
	if err != nil {
		a.store.fail(srcFinances)
		a.log.Warn("fetch finances", "err", err)
		return
	}
	a.store.setFinances(f, a.now())
}

func (a *App) doNews(ctx context.Context) {
	if a.deps.News == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	n, err := a.deps.News.News(ctx, newsCount)
	if err != nil {
		a.store.fail(srcNews)
		a.log.Warn("fetch news", "err", err)
		return
	}
	a.store.setNews(n, a.now())
}

// doQuoteText refreshes the quotes. A quote does not age, so after a failure the
// previous ones simply stay; the backup only fills an empty card.
func (a *App) doQuoteText(ctx context.Context) {
	if a.deps.QuoteText == nil {
		return
	}
	q, err := fetchQuoteText(ctx, a.deps.QuoteText)
	if err != nil {
		a.log.Warn("fetch quote", "err", err)
		if a.deps.QuoteBackup == nil || a.store.hasQuotes() {
			return
		}
		if q, err = fetchQuoteText(ctx, a.deps.QuoteBackup); err != nil {
			a.log.Warn("fetch backup quote", "err", err)
			return
		}
	}
	a.store.setQuotes(q)
}

func fetchQuoteText(ctx context.Context, src QuoteTextSource) ([]model.Quote, error) {
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	return src.Fetch(ctx)
}

func (a *App) doClaude(ctx context.Context) {
	a.doUsage(ctx, "claude", a.deps.Claude, srcClaude, a.store.setClaude)
}

func (a *App) doCodex(ctx context.Context) {
	a.doUsage(ctx, "codex", a.deps.Codex, srcCodex, a.store.setCodex)
}

func (a *App) doAntigravity(ctx context.Context) {
	a.doUsage(ctx, "antigravity", a.deps.Antigravity, srcAntigravity, a.store.setAntigravity)
}

// doPhoto fetches the next photo once the current one was shown. After a failure
// the old one stays in the rotation.
func (a *App) doPhoto(ctx context.Context) {
	if a.deps.Photos == nil || !a.store.needsPhoto() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, photoTimeout)
	defer cancel()
	p, err := a.deps.Photos.Random(ctx)
	if err != nil {
		a.log.Warn("fetch photo", "err", err)
		return
	}
	a.store.setPhoto(p)
}

func (a *App) doUsage(ctx context.Context, name string, src UsageSource, id source, set func(model.ProviderUsage)) {
	if src == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	u, err := src.Fetch(ctx)
	if err != nil {
		a.store.fail(id)
		a.log.Warn("fetch "+name+" usage", "err", err)
		return
	}
	set(u)
}
