// Command clock renders an 800×1280 dashboard (clock, weather, Freedom24
// finance, Firefly III accounts, calendar, news, quote, Immich photos) and
// pushes it to a Divoom Times Frame over the LAN. It runs the same on a
// local-network machine and on a remote host that can reach the device (e.g. via
// a WireGuard tunnel).
//
// Modes (mutually exclusive):
//
//	clock                          run the service loop (render + push on interval)
//	clock --once [--out f.jpg]     render one frame to a file (default preview.jpg) and exit
//	clock --once --fake            use built-in sample data (no network/credentials)
//	clock --once --push            also show the frame on the real device; with
//	                               --push the file is only written when --out is given
//	clock --ambient on|off         switch the side RGB light now and exit
//	clock --refresh-claude-token   force one Claude OAuth refresh and exit
//
// --fake, --frame, --out and --push are only valid with --once; --once --fake
// --push deliberately sends the sample frame to the device. Exit status: 0 on
// success, 1 when the command failed (including a device state that does not
// match the request, or a push whose redraw cannot happen), 2 on invalid
// arguments.
//
// The service is meant to be the only writer of its dial pair; run one-shot
// pushes against a device whose service is stopped, or accept that the next
// service frame may land on a dial the one-shot push just selected.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/semelyanov86/clock/internal/antigravityusage"
	"github.com/semelyanov86/clock/internal/app"
	"github.com/semelyanov86/clock/internal/claudeusage"
	"github.com/semelyanov86/clock/internal/clip"
	"github.com/semelyanov86/clock/internal/codexusage"
	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/divoom"
	"github.com/semelyanov86/clock/internal/favqs"
	"github.com/semelyanov86/clock/internal/firefly"
	"github.com/semelyanov86/clock/internal/freedom"
	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/immich"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
	"github.com/semelyanov86/clock/internal/weather"
	"github.com/semelyanov86/clock/internal/wikiquote"
)

const (
	httpTimeout = 15 * time.Second
	// primeTimeout bounds the data fetch of a one-shot preview.
	primeTimeout = 45 * time.Second
	// defaultPreview is the --once output file when neither --out nor --push is
	// given.
	defaultPreview = "preview.jpg"
	// previewPerm keeps a rendered frame (balance, positions) private to the
	// user; it is applied on every write, also when replacing a file.
	previewPerm = 0o600
)

// Exit statuses.
const (
	exitOK    = 0
	exitFail  = 1
	exitUsage = 2
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.LookupEnv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// options are the parsed command-line flags.
type options struct {
	once, fake, push, refreshToken bool
	out                            string
	frame                          int
	ambient                        string
}

// errUsage marks invalid arguments (exit status 2).
var errUsage = errors.New("invalid arguments")

// parseArgs parses and cross-checks the flags before anything touches the
// network, the device or the file system.
func parseArgs(args []string, stderr io.Writer) (options, error) {
	var opt options
	fs := flag.NewFlagSet("clock", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.BoolVar(&opt.once, "once", false, "render a single frame and exit")
	fs.StringVar(&opt.out, "out", "", "with --once: output file (default "+defaultPreview+" unless --push is given)")
	fs.BoolVar(&opt.fake, "fake", false, "with --once: use built-in sample data (no network)")
	fs.IntVar(&opt.frame, "frame", 0, "with --once: frame index (selects page / news / quote)")
	fs.BoolVar(&opt.push, "push", false, "with --once: also show the frame on the device")
	fs.BoolVar(&opt.refreshToken, "refresh-claude-token", false, "force-refresh the Claude OAuth token, then exit (setup/verification)")
	fs.StringVar(&opt.ambient, "ambient", "", "switch the side RGB light now and exit: on (random look) or off")
	if err := fs.Parse(args); err != nil {
		return opt, err
	}

	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })

	var problems []string
	if fs.NArg() > 0 {
		problems = append(problems, fmt.Sprintf("unexpected arguments %q", fs.Args()))
	}
	modes := 0
	for _, m := range []string{"once", "ambient", "refresh-claude-token"} {
		if set[m] {
			modes++
		}
	}
	if modes > 1 {
		problems = append(problems, "--once, --ambient and --refresh-claude-token are mutually exclusive")
	}
	if !opt.once {
		for _, f := range []string{"fake", "push", "frame", "out"} {
			if set[f] {
				problems = append(problems, "--"+f+" needs --once")
			}
		}
	}
	if opt.frame < 0 {
		problems = append(problems, "--frame must not be negative")
	}
	if set["out"] && strings.TrimSpace(opt.out) == "" {
		problems = append(problems, "--out must not be empty")
	}
	if set["ambient"] {
		opt.ambient = strings.ToLower(strings.TrimSpace(opt.ambient))
		if opt.ambient != "on" && opt.ambient != "off" {
			problems = append(problems, fmt.Sprintf("--ambient %q: want on or off", opt.ambient))
		}
	}
	if len(problems) > 0 {
		return opt, fmt.Errorf("%w: %s", errUsage, strings.Join(problems, "; "))
	}
	if opt.once && !opt.push && opt.out == "" {
		opt.out = defaultPreview
	}
	return opt, nil
}

// run is the whole command; main only adds the process environment and the
// exit. It returns the exit status.
func run(ctx context.Context, args []string, lookup config.LookupFunc, stdout, stderr io.Writer) int {
	// Until the configuration names a log level, problems go to stderr.
	early := slog.New(slog.NewTextHandler(stderr, nil))
	opt, err := parseArgs(args, stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return exitOK
	case err != nil:
		early.Error("clock: see -h for usage", "err", err)
		return exitUsage
	}

	cfg, err := config.LoadFrom(lookup)
	if err != nil {
		early.Error("invalid configuration", "err", err)
		return exitFail
	}
	log := newLogger(cfg.LogLevel, stdout)
	if len(cfg.Obsolete) > 0 {
		log.Warn("obsolete variables are set and ignored (Freedom24 now signs requests with TRADENET_PUBLIC_KEY/TRADENET_PRIVATE_KEY); remove them",
			"vars", cfg.Obsolete)
	}

	switch {
	case opt.refreshToken:
		err = refreshClaudeToken(ctx, cfg, log)
	case opt.ambient != "":
		err = switchAmbient(ctx, cfg, log, opt.ambient)
	case opt.once:
		err = runOnce(ctx, cfg, log, opt)
	default:
		err = serve(ctx, cfg, log, lookup)
	}
	if err != nil {
		log.Error("clock failed", "err", err)
		return exitFail
	}
	return exitOK
}

// serve runs the service loop until ctx ends.
func serve(ctx context.Context, cfg config.Config, log *slog.Logger, lookup config.LookupFunc) error {
	rnd, err := render.New(cfg.ClockTZ)
	if err != nil {
		return fmt.Errorf("init renderer: %w", err)
	}
	deps := wire(cfg, log, rnd)
	deps.Ready = notifier(lookup, log)
	return app.New(cfg, log, deps).Run(ctx)
}

func newDevice(cfg config.Config) *divoom.Client {
	return divoom.New(cfg.Device.Host, cfg.Device.Port, cfg.Device.Timeout)
}

func wire(cfg config.Config, log *slog.Logger, rnd *render.Renderer) app.Deps {
	deps := app.Deps{
		Renderer: rnd,
		Device:   newDevice(cfg),
	}

	if w, err := weather.New(cfg.Weather.Lat, cfg.Weather.Lon, cfg.Weather.TZ, cfg.Weather.City, httpTimeout); err != nil {
		log.Error("init weather", "err", err)
	} else {
		deps.Weather = w
	}

	deps.QuoteText = wikiquote.New(httpTimeout)
	deps.QuoteBackup = favqs.New(cfg.Favqs.Token, httpTimeout)
	if !cfg.HasFavqs() {
		log.Info("FAVQS_API_TOKEN not set; the backup for Wikiquote is one English quote of the day")
	}

	if cfg.HasFirefly() {
		if loc, err := time.LoadLocation(cfg.ClockTZ); err != nil {
			log.Error("init firefly", "err", err)
		} else {
			deps.Finances = firefly.New(cfg.Firefly.Server, cfg.Firefly.Token, httpTimeout,
				firefly.WithLocation(loc), firefly.WithExcludedAccounts(cfg.Firefly.ExcludeAccounts))
			log.Info("Firefly III finances page enabled", "excluded", cfg.Firefly.ExcludeAccounts)
		}
	} else {
		log.Info("Firefly III finances page disabled (set FIREFLY_SERVER and FIREFLY_TOKEN to enable)")
	}

	if cfg.HasImmich() {
		deps.Photos = newImmichClient(cfg, log)
	} else {
		log.Info("photo page disabled (set IMMICH_URL and IMMICH_KEY to enable)")
	}

	if cfg.HasClaude() {
		deps.Claude = newClaudeClient(cfg, log)
		log.Info("Claude usage widget enabled", "credentials", cfg.Claude.CredentialsPath,
			"model", cfg.Claude.Model, "oauthRefresh", cfg.Claude.OAuthRefresh)
	} else {
		log.Info("Claude usage widget disabled (set CLAUDE_USAGE_ENABLED=true to enable)")
	}

	if cfg.HasCodex() {
		deps.Codex = codexusage.New(cfg.Codex.Bin)
		log.Info("Codex usage widget enabled", "binary", cfg.Codex.Bin)
	} else {
		log.Info("Codex usage widget disabled (set CODEX_USAGE_ENABLED=true to enable)")
	}

	if cfg.HasAntigravity() {
		deps.Antigravity = antigravityusage.New(cfg.Antigravity.Bin)
		log.Info("Antigravity usage widget enabled", "binary", cfg.Antigravity.Bin)
	} else {
		log.Info("Antigravity usage widget disabled (set ANTIGRAVITY_USAGE_ENABLED=true to enable)")
	}

	if !cfg.HasFreedom() {
		log.Warn("Tradernet API keys not set (TRADENET_PUBLIC_KEY/TRADENET_PRIVATE_KEY); portfolio, news and market quotes disabled")
		return deps
	}
	fr, err := freedom.New(cfg.Freedom.PublicKey, cfg.Freedom.PrivateKey,
		freedom.WithAPIURL(cfg.Freedom.APIURL),
		freedom.WithTimeout(30*time.Second),
		freedom.WithLogger(log),
		freedom.WithBodyLogging(cfg.Freedom.LogBodies))
	if err != nil {
		log.Error("init freedom", "err", err)
		return deps
	}
	log.Info("Freedom24 via Tradernet API v3, requests signed with the API key pair; the service only sends read commands")
	deps.Portfolio = fr
	deps.News = fr
	deps.Quotes = fr
	deps.History = fr
	return deps
}

// newImmichClient builds the photo source, with videos when they are wanted and
// ffmpeg is installed.
func newImmichClient(cfg config.Config, log *slog.Logger) *immich.Client {
	opts := []immich.Option{immich.WithLogger(log)}
	videos := cfg.Immich.VideoChance
	if videos > 0 {
		if bin, err := exec.LookPath(cfg.Immich.FFmpeg); err != nil {
			videos = 0
			log.Warn("ffmpeg not found; the photo page shows pictures only", "binary", cfg.Immich.FFmpeg)
		} else {
			opts = append(opts, immich.WithVideos(clip.New(bin), videos,
				func(size image.Point) image.Point { return render.PhotoBox(size).Size() }))
		}
	}
	log.Info("Immich photo page enabled", "videoPercent", videos, "stays", cfg.Intervals.Photo.String())
	return immich.New(cfg.Immich.Server, cfg.Immich.Key, 30*time.Second, opts...)
}

// newClaudeClient builds the Claude-usage client, enabling in-process OAuth
// refresh only when configured (by default the official CLI renews the token).
func newClaudeClient(cfg config.Config, log *slog.Logger) *claudeusage.Client {
	opts := []claudeusage.Option{
		claudeusage.WithBaseURL(cfg.Claude.APIURL),
		claudeusage.WithModel(cfg.Claude.Model),
		claudeusage.WithLogger(log),
	}
	if cfg.Claude.OAuthRefresh {
		opts = append(opts, claudeusage.WithOAuthRefresh(cfg.Claude.OAuthTokenURL, cfg.Claude.OAuthClientID))
	}
	return claudeusage.New(cfg.Claude.CredentialsPath, httpTimeout, opts...)
}

// refreshClaudeToken forces one OAuth token refresh and reports the result. It
// powers `clock --refresh-claude-token`, used to verify the refresh flow and to
// re-arm a freshly authenticated server.
func refreshClaudeToken(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	if !cfg.HasClaude() {
		return errors.New("widget disabled: set CLAUDE_USAGE_ENABLED=true (and CLAUDE_CREDENTIALS_PATH)")
	}
	if !cfg.Claude.OAuthRefresh {
		return errors.New("oauth refresh disabled: set CLAUDE_OAUTH_REFRESH=true")
	}
	ctx, cancel := context.WithTimeout(ctx, httpTimeout)
	defer cancel()

	old, fresh, err := newClaudeClient(cfg, log).ForceRefresh(ctx)
	if err != nil {
		return fmt.Errorf("refresh claude token: %w", err)
	}
	log.Info("claude oauth token refreshed",
		"oldExpiry", fmtExpiry(old), "newExpiry", fmtExpiry(fresh))
	return nil
}

// errAmbientMismatch reports a side-light state the device did not keep.
var errAmbientMismatch = errors.New("device reports a different ambient light state than requested")

// switchAmbient applies one side-light state — a freshly drawn random look, or
// blanked — and reads it back. It powers `clock --ambient on|off`; a read-back
// that differs from the request (the firmware silently maps an unknown effect
// to 0) is a failure. "on" first reads the strip, so a lit strip's effect is
// not drawn again — the scheduler's rule, applied to a manual switch too.
func switchAmbient(ctx context.Context, cfg config.Config, log *slog.Logger, state string) error {
	ctx, cancel := context.WithTimeout(ctx, cfg.Device.Timeout)
	defer cancel()

	dev := newDevice(cfg)
	want := app.AmbientOff()
	if state == "on" {
		avoid := -1
		cur, err := dev.GetAmbientLight(ctx)
		switch {
		case err != nil:
			// Only the variety is at stake; the switch itself still goes ahead.
			log.Warn("read ambient light before switching; the effect may repeat", "err", err)
		case cur.On():
			avoid = cur.SelectEffect
		}
		want = app.AmbientLook(cfg.Ambient, app.NewRand(), avoid)
	}

	if err := dev.SetAmbientLight(ctx, want); err != nil {
		return fmt.Errorf("switch ambient light %s: %w", state, err)
	}
	got, err := dev.GetAmbientLight(ctx)
	if err != nil {
		return fmt.Errorf("read back ambient light: %w", err)
	}
	log.Info("ambient light set", "on", got.On(), "brightness", got.Brightness,
		"effect", got.SelectEffect, "color", got.Color, "cycle", got.ColorCycle)
	if !got.SameAs(want) {
		return fmt.Errorf("%w: want %+v, got %+v", errAmbientMismatch, want, got)
	}
	return nil
}

func fmtExpiry(t time.Time) string {
	if t.IsZero() {
		return "unknown"
	}
	return t.Format(time.RFC3339)
}

// runOnce renders one frame from live (or sample) data, saves it when asked,
// and shows it on the device with --push.
func runOnce(ctx context.Context, cfg config.Config, log *slog.Logger, opt options) error {
	rnd, err := render.New(cfg.ClockTZ)
	if err != nil {
		return fmt.Errorf("init renderer: %w", err)
	}
	loc, err := time.LoadLocation(cfg.ClockTZ)
	if err != nil {
		return fmt.Errorf("load timezone: %w", err)
	}

	var snap model.Snapshot
	if opt.fake {
		snap = model.SampleSnapshot(time.Now().In(loc))
	} else {
		application := app.New(cfg, log, wire(cfg, log, rnd))
		log.Info("priming data sources for preview")
		pctx, cancel := context.WithTimeout(ctx, primeTimeout)
		application.Prime(pctx)
		cancel()
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("preview interrupted: %w", err)
		}
		snap = application.Snapshot(time.Now())
	}

	frame, err := rnd.Render(snap, opt.frame)
	if err != nil {
		return fmt.Errorf("render: %w", err)
	}
	if opt.out != "" {
		if err := hardening.WriteFileAtomic(opt.out, frame.JPEG, previewPerm); err != nil {
			return fmt.Errorf("write preview: %w", err)
		}
		log.Info("wrote preview", "file", opt.out, "bytes", len(frame.JPEG))
	}
	if !opt.push {
		return nil
	}
	if err := app.New(cfg, log, app.Deps{Device: newDevice(cfg)}).PushOnce(ctx, frame); err != nil {
		return fmt.Errorf("push frame: %w", err)
	}
	log.Info("frame shown on the device", "bytes", len(frame.JPEG), "clip", len(frame.Clip))
	return nil
}

// notifier returns the readiness callback for a systemd Type=notify unit, or
// nil when the process was not started with a notification socket.
func notifier(lookup config.LookupFunc, log *slog.Logger) func(string) {
	socket, ok := lookup("NOTIFY_SOCKET")
	if !ok || socket == "" {
		return nil
	}
	return func(status string) {
		state := "READY=1\nSTATUS=" + hardening.Summarize(status, 200)
		if err := sdNotify(socket, state); err != nil {
			log.Warn("notify systemd", "err", err)
		}
	}
}

// notifyTimeout bounds one sd_notify write: a full socket queue must not hold
// up the frame loop (or the shutdown) behind a readiness message.
const notifyTimeout = time.Second

// sdNotify sends one sd_notify datagram. A leading "@" names an abstract
// socket, which the net package maps for us.
func sdNotify(socket, state string) error {
	conn, err := net.DialUnix("unixgram", nil, &net.UnixAddr{Name: socket, Net: "unixgram"})
	if err != nil {
		return fmt.Errorf("dial notify socket: %w", err)
	}
	var werr error
	if err := conn.SetWriteDeadline(time.Now().Add(notifyTimeout)); err != nil {
		werr = fmt.Errorf("set notify deadline: %w", err)
	} else if _, err := conn.Write([]byte(state)); err != nil {
		werr = fmt.Errorf("write notify socket: %w", err)
	}
	return errors.Join(werr, conn.Close())
}

func newLogger(level string, w io.Writer) *slog.Logger {
	var lv slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lv = slog.LevelDebug
	case "warn":
		lv = slog.LevelWarn
	case "error":
		lv = slog.LevelError
	default:
		lv = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: lv}))
}
