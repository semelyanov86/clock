package config

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// envMap is an isolated environment for LoadFrom: tests never read the
// developer's real environment (which `task` may have filled from .env).
type envMap map[string]string

func (m envMap) lookup(key string) (string, bool) {
	v, ok := m[key]
	return v, ok
}

func load(env envMap) (Config, error) { return LoadFrom(env.lookup) }

func TestLoadValidDefaults(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Device.Port != 9000 {
		t.Errorf("default port = %d, want 9000", c.Device.Port)
	}
	if c.Intervals.Frame <= 0 {
		t.Errorf("frame interval not defaulted: %v", c.Intervals.Frame)
	}
	if c.HasFreedom() || c.HasFavqs() {
		t.Errorf("expected no credentials in a clean env")
	}
	if c.HasCodex() {
		t.Error("Codex usage should be opt-in")
	}
	if c.Intervals.Codex <= 0 {
		t.Errorf("Codex interval not defaulted: %v", c.Intervals.Codex)
	}
	if c.HasAntigravity() {
		t.Error("Antigravity usage should be opt-in")
	}
	if c.Intervals.Antigravity <= 0 {
		t.Errorf("Antigravity interval not defaulted: %v", c.Intervals.Antigravity)
	}
	if len(c.Obsolete) != 0 {
		t.Errorf("Obsolete = %v in a clean env", c.Obsolete)
	}
	if c.Claude.CredentialsPath != "" {
		t.Errorf("CredentialsPath without HOME = %q, want empty", c.Claude.CredentialsPath)
	}
	if got := strings.Join(c.Freedom.IndexSymbols, ","); got != "SP500.IDX,DAX.IDX" {
		t.Errorf("default indices = %q", got)
	}
	if c.Freedom.BrentSymbol != "BR" {
		t.Errorf("default Brent = %q, want the rolling front-month future BR", c.Freedom.BrentSymbol)
	}
	if c.Intervals.History != 30*time.Minute {
		t.Errorf("history interval = %v, want 30m", c.Intervals.History)
	}
}

// TestLoadIgnoresProcessEnvironment proves the loader reads only the injected
// lookup: a hostile process environment cannot change the result.
func TestLoadIgnoresProcessEnvironment(t *testing.T) {
	t.Setenv("CODEX_USAGE_ENABLED", "true")
	t.Setenv("BRIGHTNESS_SCHEDULE", "09:00=9")
	t.Setenv("TRADENET_PUBLIC_KEY", "pub")
	t.Setenv("TRADENET_PRIVATE_KEY", "priv")
	c, err := load(envMap{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.HasCodex() || c.HasFreedom() || len(c.BrightnessSchedule) != 5 {
		t.Errorf("process environment leaked into LoadFrom: codex=%v freedom=%v schedule=%v",
			c.HasCodex(), c.HasFreedom(), c.BrightnessSchedule)
	}
}

func TestLoadInvalidValuesAreErrors(t *testing.T) {
	tests := []struct {
		name, key, val string
	}{
		{"bad port", "DIVOOM_DEVICE_PORT", "abc"},
		{"port out of range", "DIVOOM_DEVICE_PORT", "99999"},
		{"bad duration", "FRAME_INTERVAL", "soon"},
		{"non-positive interval", "WEATHER_INTERVAL", "0s"},
		{"bad float", "WEATHER_LAT", "north"},
		{"lat out of range", "WEATHER_LAT", "200"},
		{"lon out of range", "WEATHER_LON", "-999"},
		{"bad bool", "FREEDOM_LOG_BODIES", "maybe"},
		{"bad api url", "FREEDOM_API_URL", "ftp://example.com"},
		{"plain http api url", "FREEDOM_API_URL", "http://tradernet.com/api"},
		{"negative clock id", "DIVOOM_CLOCK_ID", "-3"},
		{"negative alt clock id", "DIVOOM_CLOCK_ID_B", "-1"},
		{"non-numeric clock id", "DIVOOM_CLOCK_ID", "abc"},
		{"bad timezone", "CLOCK_TZ", "Mars/Phobos"},
		{"bad brightness entry", "BRIGHTNESS_SCHEDULE", "04:00"},
		{"bad brightness level", "BRIGHTNESS_SCHEDULE", "04:00=200"},
		{"bad brightness hour", "BRIGHTNESS_SCHEDULE", "25:00=1"},
		{"bad Codex enabled", "CODEX_USAGE_ENABLED", "maybe"},
		{"non-positive Codex interval", "CODEX_USAGE_INTERVAL", "0s"},
		{"bad Antigravity enabled", "ANTIGRAVITY_USAGE_ENABLED", "maybe"},
		{"non-positive Antigravity interval", "ANTIGRAVITY_USAGE_INTERVAL", "0s"},
		{"bad ambient entry", "AMBIENT_SCHEDULE", "07:00"},
		{"bad ambient state", "AMBIENT_SCHEDULE", "07:00=maybe"},
		{"bad ambient minute", "AMBIENT_SCHEDULE", "07:99=on"},
		{"bad ambient brightness", "AMBIENT_BRIGHTNESS", "150"},
		{"zero ambient brightness", "AMBIENT_BRIGHTNESS", "0"},
		{"bad ambient effect", "AMBIENT_EFFECTS", "1,9"},
		{"non-numeric ambient effect", "AMBIENT_EFFECTS", "solid"},
		{"bad ambient colour", "AMBIENT_COLORS", "#FFFFFF,red"},
		{"bad ambient cycle chance", "AMBIENT_COLOR_CYCLE_CHANCE", "120"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := load(envMap{tt.key: tt.val}); err == nil {
				t.Fatalf("expected error for %s=%q", tt.key, tt.val)
			}
		})
	}
}

func TestLoadClockIDPairs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		a, b    string
		wantErr string
	}{
		{name: "both unset create on demand"},
		{name: "distinct pinned", a: "7", b: "8"},
		{name: "only A pinned", a: "7"},
		{name: "equal positive ids", a: "7", b: "7", wantErr: "must differ"},
		{name: "negative A", a: "-3", b: "7", wantErr: "DIVOOM_CLOCK_ID must be >= 0"},
		{name: "negative B", a: "7", b: "-2", wantErr: "DIVOOM_CLOCK_ID_B must be >= 0"},
		{name: "only B pinned", b: "8", wantErr: "pin DIVOOM_CLOCK_ID first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			env := envMap{}
			if tt.a != "" {
				env["DIVOOM_CLOCK_ID"] = tt.a
			}
			if tt.b != "" {
				env["DIVOOM_CLOCK_ID_B"] = tt.b
			}
			_, err := load(env)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Load: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Load error = %v, want it to mention %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadExternalURLsRequireHTTPS(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		env     envMap
		wantErr bool
	}{
		{name: "loopback http freedom for tests", env: envMap{"FREEDOM_API_URL": "http://127.0.0.1:8080/api"}},
		{name: "remote http freedom", env: envMap{"FREEDOM_API_URL": "http://example.com/api"}, wantErr: true},
		{name: "remote http claude", env: envMap{"CLAUDE_USAGE_ENABLED": "true", "CLAUDE_CREDENTIALS_PATH": "/c", "CLAUDE_API_URL": "http://example.com"}, wantErr: true},
		{name: "remote http oauth", env: envMap{"CLAUDE_USAGE_ENABLED": "true", "CLAUDE_CREDENTIALS_PATH": "/c", "CLAUDE_OAUTH_REFRESH": "true", "CLAUDE_OAUTH_TOKEN_URL": "http://example.com/token"}, wantErr: true},
		{name: "https everywhere", env: envMap{"CLAUDE_USAGE_ENABLED": "true", "CLAUDE_CREDENTIALS_PATH": "/c", "CLAUDE_OAUTH_REFRESH": "true"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := load(tt.env); (err != nil) != tt.wantErr {
				t.Fatalf("Load error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestURLErrorsDoNotEchoTheURL pins the review's R09 finding: a rejected URL —
// which may embed a token in its query or userinfo — is named by its variable,
// never echoed into the startup error that lands in the journal.
func TestURLErrorsDoNotEchoTheURL(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"remote http with token": "http://example.com/api?token=URL-MARKER",
		"userinfo":               "https://user:URL-MARKER@example.com/api",
		"malformed":              "https://exa mple.com/URL-MARKER%zz",
		"wrong scheme":           "ftp://example.com/URL-MARKER",
	} {
		_, err := load(envMap{"FREEDOM_API_URL": raw})
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), "URL-MARKER") {
			t.Errorf("%s: error echoes the URL: %v", name, err)
		}
		if !strings.Contains(err.Error(), "FREEDOM_API_URL") {
			t.Errorf("%s: error does not name the variable: %v", name, err)
		}
	}
}

func TestLoadStateDir(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		env     envMap
		want    string
		wantErr bool
	}{
		{name: "unset disables persistence", env: envMap{}},
		{name: "systemd StateDirectory", env: envMap{"STATE_DIRECTORY": "/var/lib/clock:/var/lib/other"}, want: "/var/lib/clock"},
		{name: "explicit wins", env: envMap{"STATE_DIRECTORY": "/var/lib/clock", "CLOCK_STATE_DIR": "/srv/clock"}, want: "/srv/clock"},
		{name: "relative rejected", env: envMap{"CLOCK_STATE_DIR": "state"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := load(tt.env)
			if (err != nil) != tt.wantErr {
				t.Fatalf("Load error = %v, wantErr %v", err, tt.wantErr)
			}
			if err == nil && c.StateDir != tt.want {
				t.Errorf("StateDir = %q, want %q", c.StateDir, tt.want)
			}
		})
	}
}

// TestLoadMarketsCapacity pins the review's D19 follow-up: more symbols than
// the markets page has cards for is a configuration error, not a silent cut.
func TestLoadMarketsCapacity(t *testing.T) {
	t.Parallel()
	if _, err := load(envMap{"FREEDOM_ETF_SYMBOLS": "A,B,C,D,E"}); err == nil || !strings.Contains(err.Error(), "FREEDOM_ETF_SYMBOLS") {
		t.Errorf("5 ETFs: err = %v, want a capacity error", err)
	}
	if _, err := load(envMap{"FREEDOM_FX_SYMBOLS": "A/B,C/D,E/F,G/H"}); err == nil || !strings.Contains(err.Error(), "FREEDOM_FX_SYMBOLS") {
		t.Errorf("4 FX pairs: err = %v, want a capacity error", err)
	}
	if _, err := load(envMap{"FREEDOM_INDEX_SYMBOLS": "A.IDX,B.IDX,C.IDX"}); err == nil || !strings.Contains(err.Error(), "FREEDOM_INDEX_SYMBOLS") {
		t.Errorf("3 indices: err = %v, want a capacity error", err)
	}
	if _, err := load(envMap{"HISTORY_INTERVAL": "0s"}); err == nil || !strings.Contains(err.Error(), "HISTORY_INTERVAL") {
		t.Errorf("zero history interval: err = %v", err)
	}
	if _, err := load(envMap{"FREEDOM_ETF_SYMBOLS": "A,B,C,D", "FREEDOM_INDEX_SYMBOLS": "A.IDX,B.IDX", "FREEDOM_FX_SYMBOLS": "A/B,C/D,E/F"}); err != nil {
		t.Errorf("full page: %v", err)
	}
}

// TestLoadSchedulePresence pins the documented contract: an unset schedule takes
// the default, a set-but-empty (or blank) one disables the scheduler, and a
// malformed one is an error.
func TestLoadSchedulePresence(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name           string
		env            envMap
		wantBrightness int
		wantAmbient    int
		wantErr        bool
	}{
		{name: "unset uses defaults", env: envMap{}, wantBrightness: 5, wantAmbient: 2},
		{name: "empty disables", env: envMap{"BRIGHTNESS_SCHEDULE": "", "AMBIENT_SCHEDULE": ""}},
		{name: "blank disables", env: envMap{"BRIGHTNESS_SCHEDULE": "   ", "AMBIENT_SCHEDULE": " \t "}},
		{name: "explicit", env: envMap{"BRIGHTNESS_SCHEDULE": "06:00=10", "AMBIENT_SCHEDULE": "07:00=on"}, wantBrightness: 1, wantAmbient: 1},
		{name: "malformed brightness", env: envMap{"BRIGHTNESS_SCHEDULE": "06:00"}, wantErr: true},
		{name: "malformed ambient", env: envMap{"AMBIENT_SCHEDULE": "07:00=blue"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := load(tt.env)
			if tt.wantErr {
				if err == nil {
					t.Fatal("expected an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if len(c.BrightnessSchedule) != tt.wantBrightness || len(c.Ambient.Schedule) != tt.wantAmbient {
				t.Errorf("schedules = %d brightness / %d ambient points, want %d / %d",
					len(c.BrightnessSchedule), len(c.Ambient.Schedule), tt.wantBrightness, tt.wantAmbient)
			}
		})
	}
}

func TestLoadDefaultCredentialsPathFromHome(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{"HOME": "/home/u"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Claude.CredentialsPath != "/home/u/.claude/.credentials.json" {
		t.Errorf("CredentialsPath = %q", c.Claude.CredentialsPath)
	}
	if _, err := load(envMap{"CLAUDE_USAGE_ENABLED": "true"}); err == nil {
		t.Error("enabled Claude widget without HOME or CLAUDE_CREDENTIALS_PATH must be an error")
	}
}

func TestLoadCodexUsageEnabled(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{"CODEX_USAGE_ENABLED": "true", "CODEX_BIN": "/home/sergey/.local/bin/codex"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.HasCodex() {
		t.Error("HasCodex should be true")
	}
	if c.Codex.Bin != "/home/sergey/.local/bin/codex" {
		t.Errorf("Codex.Bin = %q", c.Codex.Bin)
	}
}

func TestLoadAntigravityUsage(t *testing.T) {
	tests := []struct {
		name    string
		enabled string
		bin     string
		want    bool
		wantBin string
	}{
		{name: "enabled with absolute path", enabled: "true", bin: "/home/sergey/.local/bin/agy", want: true, wantBin: "/home/sergey/.local/bin/agy"},
		{name: "blank binary falls back to PATH lookup", enabled: "true", bin: "  ", want: true, wantBin: "agy"},
		{name: "disabled", enabled: "false", bin: "/home/sergey/.local/bin/agy", wantBin: "/home/sergey/.local/bin/agy"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := load(envMap{"ANTIGRAVITY_USAGE_ENABLED": tt.enabled, "ANTIGRAVITY_BIN": tt.bin})
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if c.HasAntigravity() != tt.want {
				t.Errorf("HasAntigravity = %v, want %v", c.HasAntigravity(), tt.want)
			}
			if c.Antigravity.Bin != tt.wantBin {
				t.Errorf("Antigravity.Bin = %q, want %q", c.Antigravity.Bin, tt.wantBin)
			}
		})
	}
}

func TestLoadDefaultBrightnessSchedule(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []BrightnessPoint{{4, 0, 1}, {5, 0, 9}, {6, 0, 25}, {7, 0, 40}, {8, 0, 50}}
	if len(c.BrightnessSchedule) != len(want) {
		t.Fatalf("BrightnessSchedule = %+v, want %+v", c.BrightnessSchedule, want)
	}
	for i, p := range want {
		if c.BrightnessSchedule[i] != p {
			t.Errorf("point %d = %+v, want %+v", i, c.BrightnessSchedule[i], p)
		}
	}
}

func TestLoadDefaultAmbientSchedule(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := []AmbientPoint{{7, 0, true}, {22, 30, false}}
	if len(c.Ambient.Schedule) != len(want) {
		t.Fatalf("Ambient.Schedule = %+v, want %+v", c.Ambient.Schedule, want)
	}
	for i, p := range want {
		if c.Ambient.Schedule[i] != p {
			t.Errorf("point %d = %+v, want %+v", i, c.Ambient.Schedule[i], p)
		}
	}
	if c.Ambient.Brightness != 70 || c.Ambient.CycleChance != 30 {
		t.Errorf("brightness = %d, cycleChance = %d, want 70 / 30", c.Ambient.Brightness, c.Ambient.CycleChance)
	}
	// Effect 0 lights only the bottom of the strip and 7 duplicates 1: neither
	// belongs in the pool a random day is drawn from.
	for _, e := range c.Ambient.Effects {
		if e == 0 || e > 6 {
			t.Errorf("default effect pool contains %d: %v", e, c.Ambient.Effects)
		}
	}
	if len(c.Ambient.Effects) < 2 || len(c.Ambient.Colors) < 2 {
		t.Errorf("default pools too small: effects=%v colors=%v", c.Ambient.Effects, c.Ambient.Colors)
	}
}

func TestParseAmbientSchedule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want []AmbientPoint
	}{
		{"empty disables", "", nil},
		{"on and off", "07:00=on,22:30=off", []AmbientPoint{{7, 0, true}, {22, 30, false}}},
		{"spaces tolerated", " 07:00 = on , 22:30 = off ", []AmbientPoint{{7, 0, true}, {22, 30, false}}},
		{"booleans accepted", "06:15=true,23:45=0", []AmbientPoint{{6, 15, true}, {23, 45, false}}},
		{"case insensitive", "07:00=ON", []AmbientPoint{{7, 0, true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseAmbientSchedule(tt.raw)
			if err != nil {
				t.Fatalf("parseAmbientSchedule(%q): %v", tt.raw, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("point %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestParseBrightnessSchedule(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		raw  string
		want []BrightnessPoint
	}{
		{"empty disables", "", nil},
		{"single", "07:30=7", []BrightnessPoint{{7, 30, 7}}},
		{"spaces tolerated", " 04:00 = 1 , 05:00=3 ", []BrightnessPoint{{4, 0, 1}, {5, 0, 3}}},
		{"zero level allowed", "22:00=0", []BrightnessPoint{{22, 0, 0}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseBrightnessSchedule(tt.raw)
			if err != nil {
				t.Fatalf("parseBrightnessSchedule(%q): %v", tt.raw, err)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Errorf("point %d = %+v, want %+v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestLoadCredentialsDetected(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{"TRADENET_PUBLIC_KEY": " pub ", "TRADENET_PRIVATE_KEY": "priv", "FAVQS_API_TOKEN": "tok"})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !c.HasFreedom() || c.Freedom.PublicKey != "pub" || c.Freedom.PrivateKey != "priv" {
		t.Errorf("HasFreedom = %v, keys = %q/%q", c.HasFreedom(), c.Freedom.PublicKey, c.Freedom.PrivateKey)
	}
	if !c.HasFavqs() {
		t.Error("HasFavqs should be true")
	}
}

// TestLoadRejectsALoneTradernetKey: one key cannot sign a request, so a
// half-configured pair is an error rather than silently disabled pages.
func TestLoadRejectsALoneTradernetKey(t *testing.T) {
	t.Parallel()
	for _, env := range []envMap{
		{"TRADENET_PUBLIC_KEY": "pub"},
		{"TRADENET_PRIVATE_KEY": "priv"},
		{"TRADENET_PUBLIC_KEY": "pub", "TRADENET_PRIVATE_KEY": "  "},
	} {
		_, err := load(env)
		if err == nil || !strings.Contains(err.Error(), "must be set together") {
			t.Errorf("load(%v) err = %v, want a pairing error", env, err)
		}
		if err != nil && (strings.Contains(err.Error(), "pub") || strings.Contains(err.Error(), "priv")) {
			t.Errorf("error leaks a key value: %v", err)
		}
	}
}

// TestLoadReportsObsoleteLoginVariables: the retired login/password variables
// no longer enable anything and are listed — even when set to an empty value —
// so they get removed from the environment files.
func TestLoadReportsObsoleteLoginVariables(t *testing.T) {
	t.Parallel()
	c, err := load(envMap{"FREEDOM_LOGIN": "user@example.com", "FREEDOM_PASSWORD": "secret", "FREEDOM_VIEW_ONLY": "false", "FREEDOM_USER_ID": ""})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.HasFreedom() {
		t.Error("login and password must no longer enable Freedom24")
	}
	if want := []string{"FREEDOM_LOGIN", "FREEDOM_PASSWORD", "FREEDOM_USER_ID", "FREEDOM_VIEW_ONLY"}; !slices.Equal(c.Obsolete, want) {
		t.Errorf("Obsolete = %v, want %v", c.Obsolete, want)
	}
}
