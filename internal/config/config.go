// Package config loads the service configuration from environment variables
// (12-factor). Values have sensible defaults; a variable that is *present but
// invalid* is a hard error (no silent fallback), and ranges are validated so a
// typo surfaces at startup rather than as confusing runtime behaviour.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

// Config is the fully resolved configuration.
type Config struct {
	Device      Device
	Freedom     Freedom
	Firefly     Firefly
	Immich      Immich
	Favqs       Favqs
	Weather     Weather
	Claude      Claude
	Codex       Codex
	Antigravity Antigravity
	Intervals   Intervals
	// BrightnessSchedule sets the display brightness at fixed times of day (in
	// CLOCK_TZ). Empty disables the scheduler. The user drops brightness to 0 at
	// night manually; these points ramp it back up in the morning.
	BrightnessSchedule []BrightnessPoint
	Ambient            Ambient
	ClockTZ            string
	LogLevel           string
	// StateDir keeps the little state that must survive a restart (a display
	// recovery that may have left the screen off). CLOCK_STATE_DIR, else the
	// first entry of systemd's STATE_DIRECTORY; empty disables persistence.
	StateDir string
	// Obsolete lists retired variables that are still set, even to an empty
	// value. They are ignored; the service logs them so the old Freedom24
	// login and password get removed from the environment files.
	Obsolete []string
}

// BrightnessPoint is one scheduled brightness change: at Hour:Min (in CLOCK_TZ)
// the display is set to Level on the 0–100 scale.
type BrightnessPoint struct {
	Hour  int
	Min   int
	Level int
}

// Ambient configures the side RGB light strip: when it is lit (Schedule, in
// CLOCK_TZ) and the pool each day's look is drawn from. Every switch-on picks a
// fresh random effect and colour, so no two days look the same.
type Ambient struct {
	// Schedule turns the strip on and off at fixed times of day. Empty disables
	// the scheduler and leaves the strip untouched.
	Schedule []AmbientPoint
	// Brightness is the level the strip is lit at (1–100).
	Brightness int
	// Effects are the glow modes to draw from (device values 0–7). Effect 0 lights
	// only the bottom of the strip, so the default pool leaves it out.
	Effects []int
	// Colors are the "#rrggbb" colours to draw from.
	Colors []string
	// CycleChance is the percent chance (0–100) that a day glows through the whole
	// spectrum instead of a single colour.
	CycleChance int
}

// AmbientPoint is one scheduled switch of the side light: at Hour:Min (in
// CLOCK_TZ) the strip is lit with a fresh random look (On) or blanked.
type AmbientPoint struct {
	Hour int
	Min  int
	On   bool
}

// Device holds Divoom LAN connection settings.
type Device struct {
	Host    string
	Port    int
	Timeout time.Duration
	// ClockID and ClockIDAlt are the two dials the frame loop alternates
	// between: the firmware only redraws the backdrop when a select names a
	// different dial than the one on screen, so a single dial freezes on its
	// first page. Either being 0 makes the service create that dial on startup.
	// Negative values and two equal positive ids are rejected at load.
	ClockID    int
	ClockIDAlt int
	// ClockIDVideo is the dial that plays the videos of the photo page; 0 makes
	// the service create it with the first video.
	ClockIDVideo int
	ClockFont    int // device font id for the native disp 4 clock layer
}

// Freedom holds the Tradernet API key pair and the instrument symbols. Every
// request to the Tradernet API v3 is signed with the key pair; there is no
// login, password or session.
type Freedom struct {
	APIURL     string // API v3 gateway; the command name is appended to it
	PublicKey  string
	PrivateKey string
	ETFSymbols []string
	// IndexSymbols are the stock indices charted on the markets page.
	IndexSymbols []string
	// BrentSymbol is the oil quote: "BR" follows the front-month MOEX Brent
	// future (dollars per barrel, rolled automatically); any other value is a
	// fixed ticker, such as the BRNT.EU tracker.
	BrentSymbol string
	FXSymbols   []string
	LogBodies   bool // when true, debug-log redacted response bodies for E2E
}

// Firefly holds the optional Firefly III connection behind the "Мои финансы"
// page. Server and Token are set together; without them the page is left out.
type Firefly struct {
	Server string // base URL, without /api
	Token  string // personal access token
	// ExcludeAccounts are the names of asset accounts the page leaves out.
	ExcludeAccounts []string
}

// Immich holds the optional Immich connection behind the photo page. Server and
// Key are set together; without them the page is left out.
type Immich struct {
	Server string // base URL
	Key    string // API key with asset.read and asset.view
	// VideoChance is the percent chance (0–100) that a pick is a video instead of
	// a picture. Videos need FFmpeg; without it only pictures are shown.
	VideoChance int
	FFmpeg      string // ffmpeg binary
}

// Favqs holds the favqs.com API token.
type Favqs struct {
	Token string
}

// Weather holds the Open-Meteo location (no API key required).
type Weather struct {
	Lat  float64
	Lon  float64
	City string
	TZ   string
}

// Claude holds settings for the optional Claude-usage widget. When enabled, the
// service reads the Claude Code OAuth token from CredentialsPath and probes the
// Anthropic API to read the unified rate-limit headers — the same 5-hour and
// weekly windows shown by Claude Code's /usage. This relies on the subscription
// OAuth token and undocumented response headers, so it is opt-in (off by
// default) and each poll consumes a negligible amount of the reported quota.
type Claude struct {
	Enabled         bool
	CredentialsPath string
	Model           string
	APIURL          string

	// OAuth token refresh. When OAuthRefresh is on, the service exchanges the
	// stored refresh token for a fresh access token as it nears expiry, so the
	// widget keeps working on an idle server without Claude Code running. The
	// endpoint and client id are configurable because they are undocumented and
	// have moved before.
	OAuthRefresh  bool
	OAuthTokenURL string
	OAuthClientID string
}

// Codex holds settings for the optional Codex usage widget. The service invokes
// the local CLI's app-server protocol and reads the main account rate-limit
// bucket without starting a model turn.
type Codex struct {
	Enabled bool
	Bin     string
}

// Antigravity holds settings for the optional Gemini usage widget. The service
// runs the local Antigravity CLI's /usage command, which reports the account
// quota without starting a model turn.
type Antigravity struct {
	Enabled bool
	Bin     string
}

// Intervals controls refresh cadence and frame rotation.
type Intervals struct {
	Frame time.Duration
	// Photo is how long the photo page stays, instead of Frame.
	Photo     time.Duration
	Weather   time.Duration
	Markets   time.Duration
	Portfolio time.Duration
	Finances  time.Duration
	News      time.Duration
	Quote     time.Duration
	// History refreshes the daily closes behind the markets-page charts; the
	// newest point follows every quote round in between.
	History     time.Duration
	Claude      time.Duration
	Codex       time.Duration
	Antigravity time.Duration
}

// HasFreedom reports whether the Tradernet API key pair is present.
func (c Config) HasFreedom() bool { return c.Freedom.PublicKey != "" && c.Freedom.PrivateKey != "" }

// HasFirefly reports whether the Firefly III server and token are present.
func (c Config) HasFirefly() bool { return c.Firefly.Server != "" && c.Firefly.Token != "" }

// HasImmich reports whether the Immich server and API key are present.
func (c Config) HasImmich() bool { return c.Immich.Server != "" && c.Immich.Key != "" }

// HasFavqs reports whether a favqs token is present.
func (c Config) HasFavqs() bool { return c.Favqs.Token != "" }

// HasClaude reports whether the Claude-usage widget is enabled and has a
// credentials path to read the OAuth token from.
func (c Config) HasClaude() bool { return c.Claude.Enabled && c.Claude.CredentialsPath != "" }

// HasCodex reports whether the Codex-usage widget is enabled and has a CLI
// executable configured.
func (c Config) HasCodex() bool { return c.Codex.Enabled && c.Codex.Bin != "" }

// HasAntigravity reports whether the Gemini-usage widget is enabled and has an
// Antigravity CLI executable configured.
func (c Config) HasAntigravity() bool { return c.Antigravity.Enabled && c.Antigravity.Bin != "" }

// Load reads the configuration from the process environment. See LoadFrom.
func Load() (Config, error) { return LoadFrom(os.LookupEnv) }

// LookupFunc reports the value of an environment variable and whether it is
// set, like os.LookupEnv.
type LookupFunc func(key string) (string, bool)

// LoadFrom reads the configuration through lookup, applying defaults and
// validating every value. It returns the joined set of all problems found.
// Injecting lookup keeps tests independent of the developer's environment.
func LoadFrom(lookup LookupFunc) (Config, error) {
	e := envReader{lookup: lookup}
	var errs []error
	track := func(err error) {
		if err != nil {
			errs = append(errs, err)
		}
	}
	geti := func(key string, def int) int { v, err := e.integer(key, def); track(err); return v }
	getf := func(key string, def float64) float64 { v, err := e.float(key, def); track(err); return v }
	getd := func(key string, def time.Duration) time.Duration {
		v, err := e.duration(key, def)
		track(err)
		return v
	}
	getb := func(key string, def bool) bool { v, err := e.boolean(key, def); track(err); return v }

	// The schedules distinguish "unset" (use the default) from "set but empty"
	// (disable the scheduler), as documented in .env.example.
	brightness, err := parseBrightnessSchedule(e.raw("BRIGHTNESS_SCHEDULE", defaultBrightnessSchedule))
	track(err)
	ambientSchedule, err := parseAmbientSchedule(e.raw("AMBIENT_SCHEDULE", defaultAmbientSchedule))
	track(err)
	ambientEffects, err := parseIntList("AMBIENT_EFFECTS", e.str("AMBIENT_EFFECTS", defaultAmbientEffects))
	track(err)

	c := Config{
		Device: Device{
			Host:         e.str("DIVOOM_DEVICE_HOST", "192.168.178.45"),
			Port:         geti("DIVOOM_DEVICE_PORT", 9000),
			Timeout:      time.Duration(geti("DIVOOM_TIMEOUT_MS", 45000)) * time.Millisecond,
			ClockID:      geti("DIVOOM_CLOCK_ID", 0),
			ClockIDAlt:   geti("DIVOOM_CLOCK_ID_B", 0),
			ClockIDVideo: geti("DIVOOM_CLOCK_ID_VIDEO", 0),
			ClockFont:    geti("DIVOOM_CLOCK_FONT", 24),
		},
		Freedom: Freedom{
			APIURL:       e.str("FREEDOM_API_URL", "https://tradernet.com/api"),
			PublicKey:    e.str("TRADENET_PUBLIC_KEY", ""),
			PrivateKey:   e.str("TRADENET_PRIVATE_KEY", ""),
			ETFSymbols:   e.list("FREEDOM_ETF_SYMBOLS", "XEON.EU,IQQ0.EU,IBCI.EU,4GLD.EU"),
			IndexSymbols: e.list("FREEDOM_INDEX_SYMBOLS", "SP500.IDX,DAX.IDX"),
			BrentSymbol:  e.str("FREEDOM_BRENT_SYMBOL", "BR"),
			FXSymbols:    e.list("FREEDOM_FX_SYMBOLS", "EUR/RUR,USD/RUR,CNY/RUR"),
			LogBodies:    getb("FREEDOM_LOG_BODIES", false),
		},
		Firefly: Firefly{
			Server: e.str("FIREFLY_SERVER", ""),
			Token:  e.str("FIREFLY_TOKEN", ""),
			// raw: set but empty means "show every account".
			ExcludeAccounts: splitList(e.raw("FIREFLY_EXCLUDE_ACCOUNTS", defaultFireflyExclude)),
		},
		Immich: Immich{
			Server:      e.str("IMMICH_URL", ""),
			Key:         e.str("IMMICH_KEY", ""),
			VideoChance: geti("IMMICH_VIDEO_CHANCE", 30),
			FFmpeg:      e.str("FFMPEG_BIN", "ffmpeg"),
		},
		Favqs: Favqs{Token: e.str("FAVQS_API_TOKEN", "")},
		Weather: Weather{
			Lat:  getf("WEATHER_LAT", 53.55),
			Lon:  getf("WEATHER_LON", 9.99),
			City: e.str("WEATHER_CITY", "Гамбург"),
			TZ:   e.str("WEATHER_TZ", "Europe/Berlin"),
		},
		Claude: Claude{
			Enabled:         getb("CLAUDE_USAGE_ENABLED", false),
			CredentialsPath: e.str("CLAUDE_CREDENTIALS_PATH", defaultClaudeCredentialsPath(e)),
			Model:           e.str("CLAUDE_USAGE_MODEL", "claude-haiku-4-5-20251001"),
			APIURL:          e.str("CLAUDE_API_URL", "https://api.anthropic.com"),
			// Off by default: the in-process refresh is rejected (HTTP 429) by the
			// real token endpoint, which appears to distinguish the genuine Claude
			// Code client. Token freshness is handled out-of-process by the
			// claude-token-refresh systemd timer (see deploy/). Kept opt-in in case
			// the endpoint's behaviour changes.
			OAuthRefresh:  getb("CLAUDE_OAUTH_REFRESH", false),
			OAuthTokenURL: e.str("CLAUDE_OAUTH_TOKEN_URL", "https://platform.claude.com/v1/oauth/token"),
			OAuthClientID: e.str("CLAUDE_OAUTH_CLIENT_ID", "9d1c250a-e61b-44d9-88ed-5944d1962f5e"),
		},
		Codex: Codex{
			Enabled: getb("CODEX_USAGE_ENABLED", false),
			Bin:     e.str("CODEX_BIN", "codex"),
		},
		Antigravity: Antigravity{
			Enabled: getb("ANTIGRAVITY_USAGE_ENABLED", false),
			Bin:     e.str("ANTIGRAVITY_BIN", "agy"),
		},
		Intervals: Intervals{
			Frame:       getd("FRAME_INTERVAL", 13*time.Second),
			Weather:     getd("WEATHER_INTERVAL", 10*time.Minute),
			Markets:     getd("MARKETS_INTERVAL", 60*time.Second),
			Portfolio:   getd("PORTFOLIO_INTERVAL", 90*time.Second),
			Finances:    getd("FIREFLY_INTERVAL", 10*time.Minute),
			News:        getd("NEWS_INTERVAL", 5*time.Minute),
			Quote:       getd("QUOTE_INTERVAL", 30*time.Minute),
			History:     getd("HISTORY_INTERVAL", 30*time.Minute),
			Claude:      getd("CLAUDE_USAGE_INTERVAL", 5*time.Minute),
			Codex:       getd("CODEX_USAGE_INTERVAL", 5*time.Minute),
			Antigravity: getd("ANTIGRAVITY_USAGE_INTERVAL", 5*time.Minute),
		},
		BrightnessSchedule: brightness,
		Ambient: Ambient{
			Schedule:    ambientSchedule,
			Brightness:  geti("AMBIENT_BRIGHTNESS", 70),
			Effects:     ambientEffects,
			Colors:      e.list("AMBIENT_COLORS", defaultAmbientColors),
			CycleChance: geti("AMBIENT_COLOR_CYCLE_CHANCE", 30),
		},
		ClockTZ:  e.str("CLOCK_TZ", "Europe/Berlin"),
		LogLevel: e.str("LOG_LEVEL", "info"),
		StateDir: e.str("CLOCK_STATE_DIR", firstPath(e.str("STATE_DIRECTORY", ""))),
	}
	// The photo page stays a little shorter than the others unless told otherwise.
	c.Intervals.Photo = getd("IMMICH_FRAME_INTERVAL", c.Intervals.Frame*2/3)
	// Variables of the retired Freedom24 login/password session.
	for _, key := range [...]string{"FREEDOM_LOGIN", "FREEDOM_PASSWORD", "FREEDOM_USER_ID", "FREEDOM_VIEW_ONLY"} {
		if _, set := lookup(key); set {
			c.Obsolete = append(c.Obsolete, key)
		}
	}

	errs = append(errs, c.validate()...)
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}

func (c Config) validate() []error {
	var errs []error
	add := func(ok bool, msg string) {
		if !ok {
			errs = append(errs, errors.New(msg))
		}
	}

	add(c.Device.Host != "", "DIVOOM_DEVICE_HOST must not be empty")
	add(c.Device.Port >= 1 && c.Device.Port <= 65535, fmt.Sprintf("DIVOOM_DEVICE_PORT out of range: %d", c.Device.Port))
	add(c.Device.Timeout > 0, "DIVOOM_TIMEOUT_MS must be > 0")
	add(c.Device.ClockID >= 0, fmt.Sprintf("DIVOOM_CLOCK_ID must be >= 0 (0 = create on first frame), got %d", c.Device.ClockID))
	add(c.Device.ClockIDAlt >= 0, fmt.Sprintf("DIVOOM_CLOCK_ID_B must be >= 0 (0 = create on first frame), got %d", c.Device.ClockIDAlt))
	// The two dials must differ: the firmware redraws only when a select names a
	// dial other than the one on screen, so equal ids would freeze the display.
	add(c.Device.ClockID == 0 || c.Device.ClockID != c.Device.ClockIDAlt,
		fmt.Sprintf("DIVOOM_CLOCK_ID and DIVOOM_CLOCK_ID_B must differ, both are %d", c.Device.ClockID))
	// The second dial is pinned only together with the first: a lone B would
	// make the service create a dial for A while B may be the one on screen.
	add(c.Device.ClockIDAlt == 0 || c.Device.ClockID != 0,
		"DIVOOM_CLOCK_ID_B is set but DIVOOM_CLOCK_ID is not; pin DIVOOM_CLOCK_ID first")
	add(c.Device.ClockIDVideo >= 0, fmt.Sprintf("DIVOOM_CLOCK_ID_VIDEO must be >= 0 (0 = create with the first video), got %d", c.Device.ClockIDVideo))
	add(c.Device.ClockIDVideo == 0 || (c.Device.ClockIDVideo != c.Device.ClockID && c.Device.ClockIDVideo != c.Device.ClockIDAlt),
		"DIVOOM_CLOCK_ID_VIDEO must differ from DIVOOM_CLOCK_ID and DIVOOM_CLOCK_ID_B")
	// The markets page has a fixed number of cards; extra symbols would be
	// fetched every round and never shown.
	add(c.StateDir == "" || filepath.IsAbs(c.StateDir),
		"CLOCK_STATE_DIR must be an absolute path")
	add(len(c.Freedom.ETFSymbols) <= model.MaxETFs,
		fmt.Sprintf("FREEDOM_ETF_SYMBOLS lists %d symbols, the page shows at most %d", len(c.Freedom.ETFSymbols), model.MaxETFs))
	add(len(c.Freedom.IndexSymbols) <= model.MaxIndices,
		fmt.Sprintf("FREEDOM_INDEX_SYMBOLS lists %d symbols, the page shows at most %d", len(c.Freedom.IndexSymbols), model.MaxIndices))
	add(len(c.Freedom.FXSymbols) <= model.MaxFX,
		fmt.Sprintf("FREEDOM_FX_SYMBOLS lists %d pairs, the page shows at most %d", len(c.Freedom.FXSymbols), model.MaxFX))

	for name, d := range map[string]time.Duration{
		"FRAME_INTERVAL":             c.Intervals.Frame,
		"IMMICH_FRAME_INTERVAL":      c.Intervals.Photo,
		"WEATHER_INTERVAL":           c.Intervals.Weather,
		"MARKETS_INTERVAL":           c.Intervals.Markets,
		"PORTFOLIO_INTERVAL":         c.Intervals.Portfolio,
		"FIREFLY_INTERVAL":           c.Intervals.Finances,
		"NEWS_INTERVAL":              c.Intervals.News,
		"QUOTE_INTERVAL":             c.Intervals.Quote,
		"HISTORY_INTERVAL":           c.Intervals.History,
		"CLAUDE_USAGE_INTERVAL":      c.Intervals.Claude,
		"CODEX_USAGE_INTERVAL":       c.Intervals.Codex,
		"ANTIGRAVITY_USAGE_INTERVAL": c.Intervals.Antigravity,
	} {
		add(d > 0, name+" must be > 0")
	}

	add(c.Weather.Lat >= -90 && c.Weather.Lat <= 90, fmt.Sprintf("WEATHER_LAT out of range: %v", c.Weather.Lat))
	add(c.Weather.Lon >= -180 && c.Weather.Lon <= 180, fmt.Sprintf("WEATHER_LON out of range: %v", c.Weather.Lon))

	if _, err := time.LoadLocation(c.ClockTZ); err != nil {
		errs = append(errs, fmt.Errorf("invalid CLOCK_TZ %q: %w", c.ClockTZ, err))
	}
	if _, err := time.LoadLocation(c.Weather.TZ); err != nil {
		errs = append(errs, fmt.Errorf("invalid WEATHER_TZ %q: %w", c.Weather.TZ, err))
	}
	// A lone key cannot sign anything: say so instead of silently disabling the
	// Freedom24 pages.
	add((c.Freedom.PublicKey == "") == (c.Freedom.PrivateKey == ""),
		"TRADENET_PUBLIC_KEY and TRADENET_PRIVATE_KEY must be set together")
	// Credentials travel to these endpoints, so they must be https (plain http
	// is accepted only for a loopback test server).
	if err := hardening.CheckExternalURL(c.Freedom.APIURL); err != nil {
		errs = append(errs, fmt.Errorf("invalid FREEDOM_API_URL: %w", err))
	}
	add((c.Firefly.Server == "") == (c.Firefly.Token == ""),
		"FIREFLY_SERVER and FIREFLY_TOKEN must be set together")
	if c.Firefly.Server != "" {
		if err := hardening.CheckExternalURL(c.Firefly.Server); err != nil {
			errs = append(errs, fmt.Errorf("invalid FIREFLY_SERVER: %w", err))
		}
	}
	add((c.Immich.Server == "") == (c.Immich.Key == ""),
		"IMMICH_URL and IMMICH_KEY must be set together")
	if c.Immich.Server != "" {
		if err := hardening.CheckExternalURL(c.Immich.Server); err != nil {
			errs = append(errs, fmt.Errorf("invalid IMMICH_URL: %w", err))
		}
	}
	add(c.Immich.VideoChance >= 0 && c.Immich.VideoChance <= 100,
		fmt.Sprintf("IMMICH_VIDEO_CHANCE out of range: %d (0-100)", c.Immich.VideoChance))
	if c.Claude.Enabled {
		add(c.Claude.CredentialsPath != "", "CLAUDE_CREDENTIALS_PATH must not be empty when CLAUDE_USAGE_ENABLED=true (could not resolve a default; set it explicitly)")
		add(c.Claude.Model != "", "CLAUDE_USAGE_MODEL must not be empty when CLAUDE_USAGE_ENABLED=true")
		if err := hardening.CheckExternalURL(c.Claude.APIURL); err != nil {
			errs = append(errs, fmt.Errorf("invalid CLAUDE_API_URL: %w", err))
		}
		if c.Claude.OAuthRefresh {
			add(c.Claude.OAuthClientID != "", "CLAUDE_OAUTH_CLIENT_ID must not be empty when CLAUDE_OAUTH_REFRESH=true")
			if err := hardening.CheckExternalURL(c.Claude.OAuthTokenURL); err != nil {
				errs = append(errs, fmt.Errorf("invalid CLAUDE_OAUTH_TOKEN_URL: %w", err))
			}
		}
	}
	if c.Codex.Enabled {
		add(c.Codex.Bin != "", "CODEX_BIN must not be empty when CODEX_USAGE_ENABLED=true")
	}
	if c.Antigravity.Enabled {
		add(c.Antigravity.Bin != "", "ANTIGRAVITY_BIN must not be empty when ANTIGRAVITY_USAGE_ENABLED=true")
	}
	// The side-light pools are validated even with an empty schedule: they are also
	// drawn from by `clock --ambient on`, and an out-of-range effect is stored by
	// the firmware as 0 (bottom-only) instead of being rejected, so a typo would
	// otherwise surface as a wrong-looking strip rather than an error.
	add(c.Ambient.Brightness >= 1 && c.Ambient.Brightness <= 100,
		fmt.Sprintf("AMBIENT_BRIGHTNESS out of range: %d (1-100)", c.Ambient.Brightness))
	add(c.Ambient.CycleChance >= 0 && c.Ambient.CycleChance <= 100,
		fmt.Sprintf("AMBIENT_COLOR_CYCLE_CHANCE out of range: %d (0-100)", c.Ambient.CycleChance))
	add(len(c.Ambient.Effects) > 0, "AMBIENT_EFFECTS must list at least one effect")
	for _, e := range c.Ambient.Effects {
		add(e >= 0 && e <= maxAmbientEffect, fmt.Sprintf("AMBIENT_EFFECTS value out of range: %d (0-%d)", e, maxAmbientEffect))
	}
	add(len(c.Ambient.Colors) > 0, "AMBIENT_COLORS must list at least one colour")
	for _, col := range c.Ambient.Colors {
		add(isHexColor(col), fmt.Sprintf("AMBIENT_COLORS value %q must be #rrggbb", col))
	}
	return errs
}

// defaultClaudeCredentialsPath returns the standard Claude Code credentials
// file path ($HOME/.claude/.credentials.json), or "" when HOME is not set (in
// which case CLAUDE_CREDENTIALS_PATH must be set when the widget is enabled).
func defaultClaudeCredentialsPath(e envReader) string {
	home := e.str("HOME", "")
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".claude", ".credentials.json")
}

// envReader reads typed values through an injected lookup. A variable that is
// unset or blank takes the default; one that is set but invalid is an error.
type envReader struct {
	lookup LookupFunc
}

// str returns the trimmed value, or def when the variable is unset or blank.
// firstPath returns the first entry of a colon-separated path list (systemd
// passes one per StateDirectory= entry).
func firstPath(list string) string {
	first, _, _ := strings.Cut(list, ":")
	return first
}

func (e envReader) str(key, def string) string {
	if v, ok := e.lookup(key); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return def
}

// raw returns the trimmed value whenever the variable is set — even blank — and
// def only when it is unset. Used where "set but empty" means "disabled".
func (e envReader) raw(key, def string) string {
	if v, ok := e.lookup(key); ok {
		return strings.TrimSpace(v)
	}
	return def
}

func (e envReader) present(key string) (string, bool) {
	v, ok := e.lookup(key)
	if !ok || strings.TrimSpace(v) == "" {
		return "", false
	}
	return strings.TrimSpace(v), true
}

func (e envReader) integer(key string, def int) (int, error) {
	v, ok := e.present(key)
	if !ok {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s=%q: must be an integer", key, v)
	}
	return n, nil
}

func (e envReader) float(key string, def float64) (float64, error) {
	v, ok := e.present(key)
	if !ok {
		return def, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return def, fmt.Errorf("invalid %s=%q: must be a number", key, v)
	}
	return f, nil
}

func (e envReader) duration(key string, def time.Duration) (time.Duration, error) {
	v, ok := e.present(key)
	if !ok {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s=%q: must be a Go duration (e.g. 30s, 10m)", key, v)
	}
	return d, nil
}

func (e envReader) boolean(key string, def bool) (bool, error) {
	v, ok := e.present(key)
	if !ok {
		return def, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def, fmt.Errorf("invalid %s=%q: must be a boolean", key, v)
	}
	return b, nil
}

func (e envReader) list(key, def string) []string { return splitList(e.str(key, def)) }

// splitList splits a comma-separated list, dropping blank entries.
func splitList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// defaultFireflyExclude keeps the investment account (its value is on the
// portfolio page) and PayPal off the finances page.
const defaultFireflyExclude = "Инвестиционный счёт,Paypal"

// defaultBrightnessSchedule ramps the display up in the morning (Berlin time):
// the user blanks it at night, these points restore it. Override via
// BRIGHTNESS_SCHEDULE; set it to an empty value to disable the scheduler.
const defaultBrightnessSchedule = "04:00=1,05:00=9,06:00=25,07:00=40,08:00=50"

// parseBrightnessSchedule parses "HH:MM=LEVEL,HH:MM=LEVEL,…" into schedule
// points. An empty string disables the scheduler; a present-but-malformed value
// is an error (no silent fallback).
func parseBrightnessSchedule(raw string) ([]BrightnessPoint, error) {
	var points []BrightnessPoint
	err := eachScheduleEntry("BRIGHTNESS_SCHEDULE", raw, "HH:MM=LEVEL", func(entry string, hour, minute int, value string) error {
		level, err := strconv.Atoi(value)
		if err != nil || level < 0 || level > 100 {
			return fmt.Errorf("invalid BRIGHTNESS_SCHEDULE level in %q: must be 0-100", entry)
		}
		points = append(points, BrightnessPoint{Hour: hour, Min: minute, Level: level})
		return nil
	})
	return points, err
}

// defaultAmbientSchedule lights the side strip in the morning and blanks it for
// the night (Berlin time). Override via AMBIENT_SCHEDULE; set it empty to leave
// the strip alone.
const defaultAmbientSchedule = "07:00=on,22:30=off"

// defaultAmbientEffects is the pool of glow modes a day is drawn from. It omits
// effect 0 (lights only the bottom of the strip) and 7 (a visual duplicate of 1).
const defaultAmbientEffects = "1,2,3,4,5,6"

// defaultAmbientColors mixes white with saturated hues so some days glow plain
// white and others in colour.
const defaultAmbientColors = "#FFFFFF,#FFD166,#FF8C42,#FF5C5C,#FF3CAC,#845EF7,#4C6EF5,#22D3EE,#2FD968"

// maxAmbientEffect mirrors divoom.AmbientEffectMax: the highest glow mode the
// firmware accepts. Anything above it is silently stored as 0.
const maxAmbientEffect = 7

// parseAmbientSchedule parses "HH:MM=on,HH:MM=off,…" into switch points. An
// empty string disables the scheduler; a present-but-malformed value is an error.
func parseAmbientSchedule(raw string) ([]AmbientPoint, error) {
	var points []AmbientPoint
	err := eachScheduleEntry("AMBIENT_SCHEDULE", raw, "HH:MM=on|off", func(entry string, hour, minute int, value string) error {
		var on bool
		switch strings.ToLower(value) {
		case "on", "1", "true":
			on = true
		case "off", "0", "false":
			on = false
		default:
			return fmt.Errorf("invalid AMBIENT_SCHEDULE state in %q: want on or off", entry)
		}
		points = append(points, AmbientPoint{Hour: hour, Min: minute, On: on})
		return nil
	})
	return points, err
}

// eachScheduleEntry splits a "HH:MM=VALUE,…" schedule, parses the time of day,
// and hands each entry's raw value to fn. want names the expected entry shape in
// error messages, key the environment variable being parsed.
func eachScheduleEntry(key, raw, want string, fn func(entry string, hour, minute int, value string) error) error {
	for entry := range strings.SplitSeq(strings.TrimSpace(raw), ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		hm, value, ok := strings.Cut(entry, "=")
		if !ok {
			return fmt.Errorf("invalid %s entry %q: want %s", key, entry, want)
		}
		hh, mm, ok := strings.Cut(strings.TrimSpace(hm), ":")
		if !ok {
			return fmt.Errorf("invalid %s time %q: want HH:MM", key, hm)
		}
		hour, err := strconv.Atoi(strings.TrimSpace(hh))
		if err != nil || hour < 0 || hour > 23 {
			return fmt.Errorf("invalid %s hour in %q: must be 0-23", key, entry)
		}
		minute, err := strconv.Atoi(strings.TrimSpace(mm))
		if err != nil || minute < 0 || minute > 59 {
			return fmt.Errorf("invalid %s minute in %q: must be 0-59", key, entry)
		}
		if err := fn(entry, hour, minute, strings.TrimSpace(value)); err != nil {
			return err
		}
	}
	return nil
}

// parseIntList parses a comma-separated list of integers, naming key in errors.
func parseIntList(key, raw string) ([]int, error) {
	var out []int
	for part := range strings.SplitSeq(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("invalid %s value %q: must be an integer", key, part)
		}
		out = append(out, n)
	}
	return out, nil
}

// isHexColor reports whether s is a "#rrggbb" colour literal.
func isHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
