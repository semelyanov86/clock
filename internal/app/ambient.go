package app

import (
	"context"
	"math/rand/v2"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/divoom"
)

// runAmbientSchedule switches the side RGB strip on and off at the configured
// times of day (in CLOCK_TZ, the zone the native clock uses). Each switch-on
// draws a fresh random look — effect, colour, and now and then a full-spectrum
// cycle — so the strip never glows the same two days running. It loops until ctx
// is cancelled. No-op when the schedule is empty.
func (a *App) runAmbientSchedule(ctx context.Context) {
	if len(a.cfg.Ambient.Schedule) == 0 {
		return
	}
	loc, err := time.LoadLocation(a.cfg.ClockTZ)
	if err != nil { // CLOCK_TZ is validated at load, so this is defensive.
		a.log.Error("ambient light schedule disabled: load timezone", "tz", a.cfg.ClockTZ, "err", err)
		return
	}
	a.log.Info("ambient light schedule active", "tz", a.cfg.ClockTZ,
		"points", len(a.cfg.Ambient.Schedule), "effects", a.cfg.Ambient.Effects,
		"colors", len(a.cfg.Ambient.Colors))

	// The first point is fixed before the start-up correction, so a correction
	// that runs past it (a slow read at 22:29:55) cannot skip it: the schedule
	// below applies it as soon as the correction returns.
	start := time.Now().In(loc)
	next := func(t time.Time) (time.Duration, config.AmbientPoint) {
		return nextAmbientEvent(t, a.cfg.Ambient.Schedule)
	}
	wait, _ := next(start)
	a.syncAmbientToSchedule(ctx, start, start.Add(wait))

	followSchedule(ctx, start, next,
		func(at time.Time, p config.AmbientPoint) {
			a.log.Info("next ambient light change", "at", at.Format("2006-01-02T15:04 MST"),
				"on", p.On, "in", time.Until(at).Round(time.Second).String())
		},
		func(p config.AmbientPoint, until time.Time) { a.applyAmbient(ctx, p.On, until) })
}

// syncAmbientToSchedule aligns the strip with what the schedule says it should
// be doing right now. The device keeps its strip state across reboots, so a
// service that was down over a switch-over point (an overnight restart, a fresh
// deploy) would otherwise leave the strip dark all day or lit all night. It only
// writes when the device disagrees, so a routine restart does not re-roll the
// day's look.
//
// now is when the check started and until the next scheduled point: the read,
// the correction and its read-back all end by until, after which that point
// takes over. A lit strip also tells which effect is showing, so the next
// switch-on avoids it even across a restart.
func (a *App) syncAmbientToSchedule(ctx context.Context, now, until time.Time) {
	rctx, cancel := a.deviceCtx(ctx, until)
	got, err := a.deps.Device.GetAmbientLight(rctx)
	cancel()
	if err != nil {
		// Leave the strip alone: the next scheduled point will set it anyway, and
		// guessing here could light it up in the middle of the night.
		a.log.Warn("ambient light: read state at startup", "err", err)
		return
	}
	if got.On() {
		a.lastAmbientEffect = got.SelectEffect
	}
	wantOn := ambientStateAt(now, a.cfg.Ambient.Schedule)
	if got.On() == wantOn {
		a.log.Info("ambient light already matches schedule", "on", wantOn,
			"effect", got.SelectEffect, "color", got.Color)
		return
	}
	a.log.Info("ambient light out of sync with schedule; correcting", "deviceOn", got.On(), "wantOn", wantOn)
	a.applyAmbient(ctx, wantOn, until)
}

// applyAmbient lights the strip with a freshly drawn look or blanks it, retrying
// transient device/network failures until until (the next scheduled point),
// then reads the state back to confirm.
func (a *App) applyAmbient(ctx context.Context, on bool, until time.Time) {
	want := AmbientOff()
	if on {
		want = a.nextAmbientLook()
	}

	ok := a.applyWithRetry(ctx, "ambient light", until, func(c context.Context) error {
		return a.deps.Device.SetAmbientLight(c, want)
	}, "on", on, "effect", want.SelectEffect, "color", want.Color, "cycle", want.ColorCycle)
	if !ok {
		return
	}
	if on {
		a.lastAmbientEffect = want.SelectEffect
	}
	a.verifyAmbient(ctx, want, until)
}

// verifyAmbient reads the strip state back and warns when it does not match what
// was just written — the firmware accepts an out-of-range effect and silently
// stores 0 instead, which a successful set alone cannot catch. A failed read-back
// is only a warning: the write itself succeeded. The read ends by until, the
// next scheduled point.
func (a *App) verifyAmbient(ctx context.Context, want divoom.AmbientLight, until time.Time) {
	vctx, cancel := a.deviceCtx(ctx, until)
	defer cancel()

	got, err := a.deps.Device.GetAmbientLight(vctx)
	if err != nil {
		a.log.Warn("verify ambient light: read-back failed", "err", err)
		return
	}
	if !got.SameAs(want) {
		a.log.Warn("verify ambient light: mismatch after set", "want", want, "got", got)
		return
	}
	a.log.Info("verify ambient light: confirmed", "on", got.On(),
		"brightness", got.Brightness, "effect", got.SelectEffect, "color", got.Color, "cycle", got.ColorCycle)
}

// nextAmbientLook draws the look for one switch-on: a random effect and colour
// from the configured pools, and, with CycleChance percent probability, a drift
// through the whole spectrum instead of a single colour. It avoids repeating the
// previous effect so consecutive days differ visibly.
func (a *App) nextAmbientLook() divoom.AmbientLight {
	return AmbientLook(a.cfg.Ambient, a.rnd, a.lastAmbientEffect)
}

// AmbientLook builds one random look for the side strip. avoidEffect is the
// previously used effect (-1 for none); it is never drawn again while the pool
// holds any other effect.
func AmbientLook(cfg config.Ambient, rnd *rand.Rand, avoidEffect int) divoom.AmbientLight {
	pool := make([]int, 0, len(cfg.Effects))
	for _, e := range cfg.Effects {
		if e != avoidEffect {
			pool = append(pool, e)
		}
	}
	if len(pool) == 0 {
		pool = cfg.Effects // a single-effect pool can only repeat
	}
	effect := pool[rnd.IntN(len(pool))]
	cycle := 0
	if rnd.IntN(100) < cfg.CycleChance {
		cycle = 1
	}
	return divoom.AmbientLight{
		Brightness:   cfg.Brightness,
		Color:        cfg.Colors[rnd.IntN(len(cfg.Colors))],
		ColorCycle:   cycle,
		EqOnOff:      0, // never sound-reactive: the strip would twitch at every noise
		SelectEffect: effect,
	}
}

// AmbientOff is the blanked strip: dark, static, no animation. Every field is
// written because a partial Channel/SetAmbientLight zeroes the whole structure
// on the device.
func AmbientOff() divoom.AmbientLight {
	return divoom.AmbientLight{
		Brightness:   0,
		Color:        "#000000",
		ColorCycle:   0,
		EqOnOff:      0,
		SelectEffect: divoom.AmbientEffectBottomOnly,
	}
}

// nextAmbientEvent returns how long to wait until the next scheduled switch and
// the point to apply then. now must already be in the schedule's timezone;
// schedule must be non-empty.
func nextAmbientEvent(now time.Time, schedule []config.AmbientPoint) (time.Duration, config.AmbientPoint) {
	return nextScheduledEvent(now, schedule, func(p config.AmbientPoint) (int, int) { return p.Hour, p.Min })
}

// ambientStateAt reports whether the strip should be lit at now according to the
// schedule: the state set by the most recent point at or before now, wrapping to
// the last point of the previous day when every point is still ahead. now must
// already be in the schedule's timezone; schedule must be non-empty.
func ambientStateAt(now time.Time, schedule []config.AmbientPoint) bool {
	var (
		bestPast, bestAny time.Duration = -1, -1
		pastOn, anyOn     bool
	)
	nowOfDay := time.Duration(now.Hour())*time.Hour + time.Duration(now.Minute())*time.Minute
	for _, p := range schedule {
		at := time.Duration(p.Hour)*time.Hour + time.Duration(p.Min)*time.Minute
		if at <= nowOfDay && at > bestPast {
			bestPast, pastOn = at, p.On
		}
		if at > bestAny {
			bestAny, anyOn = at, p.On
		}
	}
	if bestPast >= 0 {
		return pastOn
	}
	return anyOn
}
