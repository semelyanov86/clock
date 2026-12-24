package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
)

// fakeFrame is a local stand-in for the Times Frame LAN API. It records every
// command and keeps just enough state for the CLI paths.
type fakeFrame struct {
	mu       sync.Mutex
	commands []string
	paths    []string
	onScreen int
	ambient  map[string]any
	// effectOverride, when >= 0, replaces the stored SelectEffect (the firmware
	// maps unknown effects to 0).
	effectOverride int
}

func newFakeFrame(t *testing.T) (*fakeFrame, *httptest.Server) {
	t.Helper()
	f := &fakeFrame{effectOverride: -1}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeFrame) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.paths = append(f.paths, r.URL.Path)
	if r.URL.Path != "/divoom_api" { // multipart dial upload
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"ReturnCode": 0, "ClockId": 60010})
		return
	}
	var cmd map[string]any
	if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	name, _ := cmd["Command"].(string)
	f.commands = append(f.commands, name)
	switch name {
	case "Channel/SetAmbientLight":
		f.ambient = cmd
		if f.effectOverride >= 0 {
			f.ambient["SelectEffect"] = f.effectOverride
		}
		writeJSON(w, map[string]any{"ReturnCode": 0})
	case "Channel/GetAmbientLight":
		resp := map[string]any{"ReturnCode": 0}
		for _, k := range []string{"Brightness", "Color", "ColorCycle", "EqOnOff", "SelectEffect"} {
			resp[k] = f.ambient[k]
		}
		writeJSON(w, resp)
	case "Device/GetLocalClockInfo":
		writeJSON(w, map[string]any{"ReturnCode": 0, "ClockId": f.onScreen})
	case "Channel/SetClockSelectId":
		if id, ok := cmd["ClockId"].(float64); ok {
			f.onScreen = int(id)
		}
		writeJSON(w, map[string]any{"ReturnCode": 0})
	default:
		writeJSON(w, map[string]any{"ReturnCode": 0})
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (f *fakeFrame) seen() (commands, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...), append([]string(nil), f.paths...)
}

// testEnv is an isolated environment: nothing from the developer's shell or
// .env leaks into the command under test.
func testEnv(t *testing.T, srv *httptest.Server, extra map[string]string) config.LookupFunc {
	t.Helper()
	env := map[string]string{
		"HOME":               t.TempDir(),
		"CLOCK_TZ":           "UTC",
		"DIVOOM_DEVICE_HOST": "127.0.0.1",
		"DIVOOM_DEVICE_PORT": "1", // nothing listens: an unexpected device call fails
		"DIVOOM_TIMEOUT_MS":  "2000",
	}
	if srv != nil {
		host, port, err := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		env["DIVOOM_DEVICE_HOST"], env["DIVOOM_DEVICE_PORT"] = host, port
	}
	for k, v := range extra {
		env[k] = v
	}
	return func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}
}

func runCLI(t *testing.T, lookup config.LookupFunc, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	code := run(t.Context(), args, lookup, &out, &out)
	return code, out.String()
}

// TestArgumentErrorsDoNoIO pins R14: conflicting or misplaced flags are
// refused before any client, file or device is touched. Not parallel: it
// changes the working directory to catch stray preview files.
func TestArgumentErrorsDoNoIO(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	tests := [][]string{
		{"--fake"},
		{"--push"},
		{"--frame", "2"},
		{"--out", "x.jpg"},
		{"--once", "--ambient", "on"},
		{"--once", "--refresh-claude-token"},
		{"--ambient", "off", "--refresh-claude-token"},
		{"--ambient", "blink"},
		{"--once", "--frame", "-1"},
		{"--once", "--out", ""},
		{"--once", "extra"},
		{"--no-such-flag"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			frame, srv := newFakeFrame(t)
			code, out := runCLI(t, testEnv(t, srv, nil), args...)
			if code != exitUsage {
				t.Errorf("exit = %d, want %d; output %s", code, exitUsage, out)
			}
			if cmds, paths := frame.seen(); len(cmds)+len(paths) != 0 {
				t.Errorf("device touched: %v %v", cmds, paths)
			}
			if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
				t.Errorf("files written: %v (%v)", entries, err)
			}
		})
	}
}

func TestParseArgsDefaults(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args    []string
		wantOut string
	}{
		{[]string{"--once"}, defaultPreview},
		{[]string{"--once", "--push"}, ""},
		{[]string{"--once", "--push", "--out", "a.jpg"}, "a.jpg"},
		{[]string{"--once", "--fake", "--frame", "3"}, defaultPreview},
	}
	for _, tt := range tests {
		opt, err := parseArgs(tt.args, io.Discard)
		if err != nil {
			t.Fatalf("parseArgs(%v): %v", tt.args, err)
		}
		if opt.out != tt.wantOut {
			t.Errorf("parseArgs(%v).out = %q, want %q", tt.args, opt.out, tt.wantOut)
		}
	}
	if code, _ := runCLI(t, testEnv(t, nil, nil), "-h"); code != exitOK {
		t.Errorf("-h exit = %d", code)
	}
}

func TestConfigErrorFails(t *testing.T) {
	t.Parallel()
	code, out := runCLI(t, testEnv(t, nil, map[string]string{"DIVOOM_DEVICE_PORT": "not-a-port"}), "--once", "--fake")
	if code != exitFail || !strings.Contains(out, "DIVOOM_DEVICE_PORT") {
		t.Errorf("exit = %d, output %s", code, out)
	}
}

// TestPreviewIsPrivate pins D32: the frame (balance, positions) is written
// 0600, also when it replaces a world-readable file, and atomically.
func TestPreviewIsPrivate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	out := filepath.Join(dir, "preview.jpg")
	if err := os.WriteFile(out, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(out, 0o644); err != nil {
		t.Fatal(err)
	}
	code, log := runCLI(t, testEnv(t, nil, nil), "--once", "--fake", "--frame", "1", "--out", out)
	if code != exitOK {
		t.Fatalf("exit = %d: %s", code, log)
	}
	info, err := os.Stat(out)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != previewPerm {
		t.Errorf("mode = %v, want %v", info.Mode().Perm(), os.FileMode(previewPerm))
	}
	data, err := os.ReadFile(out)
	if err != nil || len(data) < 2 || data[0] != 0xFF || data[1] != 0xD8 {
		t.Errorf("not a JPEG (%d bytes, %v)", len(data), err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("temporary files left behind: %v (%v)", entries, err)
	}
}

// TestPushWithoutOutStaysInMemory pins D32/R06/R08: --push without --out
// writes no file and uses the double buffer (off-screen dial, then select).
// Not parallel: it changes the working directory.
func TestPushWithoutOutStaysInMemory(t *testing.T) {
	frame, srv := newFakeFrame(t)
	frame.onScreen = 555
	dir := t.TempDir()
	t.Chdir(dir)
	env := testEnv(t, srv, map[string]string{"DIVOOM_CLOCK_ID": "555", "DIVOOM_CLOCK_ID_B": "556"})

	code, log := runCLI(t, env, "--once", "--fake", "--push")
	if code != exitOK {
		t.Fatalf("exit = %d: %s", code, log)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("--push without --out wrote %v (%v)", entries, err)
	}
	cmds, paths := frame.seen()
	if !strings.Contains(strings.Join(paths, " "), "/patch_local_clock") {
		t.Errorf("no dial patch: %v", paths)
	}
	if frame.onScreen != 556 {
		t.Errorf("on screen = %d, want the off-screen dial 556 (commands %v)", frame.onScreen, cmds)
	}
}

// TestPushToTheDialOnScreenFails pins D30: with a single dial that is
// already shown, the redraw cannot happen, so the command must not report 0.
func TestPushToTheDialOnScreenFails(t *testing.T) {
	t.Parallel()
	frame, srv := newFakeFrame(t)
	frame.onScreen = 555
	env := testEnv(t, srv, map[string]string{"DIVOOM_CLOCK_ID": "555"})
	code, log := runCLI(t, env, "--once", "--fake", "--push")
	if code != exitFail || !strings.Contains(log, "DIVOOM_CLOCK_ID_B") {
		t.Errorf("exit = %d, output %s", code, log)
	}
}

func TestAmbientExitStatus(t *testing.T) {
	t.Parallel()
	t.Run("matching read-back", func(t *testing.T) {
		t.Parallel()
		frame, srv := newFakeFrame(t)
		for _, state := range []string{"on", "off", "ON"} {
			if code, log := runCLI(t, testEnv(t, srv, nil), "--ambient", state); code != exitOK {
				t.Errorf("--ambient %s exit = %d: %s", state, code, log)
			}
		}
		// on: read, set, read back; off: set, read back.
		if cmds, _ := frame.seen(); len(cmds) != 8 {
			t.Errorf("commands = %v, want get+set+get per on and set+get per off", cmds)
		}
	})
	t.Run("on never repeats the effect already lit", func(t *testing.T) {
		t.Parallel()
		frame, srv := newFakeFrame(t)
		env := testEnv(t, srv, map[string]string{"AMBIENT_EFFECTS": "3,6", "AMBIENT_COLOR_CYCLE_CHANCE": "0"})
		prev := -1.0
		for range 12 {
			if code, log := runCLI(t, env, "--ambient", "on"); code != exitOK {
				t.Fatalf("exit = %d: %s", code, log)
			}
			frame.mu.Lock()
			effect, _ := frame.ambient["SelectEffect"].(float64)
			frame.mu.Unlock()
			if effect == prev {
				t.Fatalf("effect %v drawn twice in a row", effect)
			}
			prev = effect
		}
	})
	t.Run("device keeps a different state", func(t *testing.T) {
		t.Parallel()
		frame, srv := newFakeFrame(t)
		frame.effectOverride = 0 // what the firmware does with an unknown effect
		code, log := runCLI(t, testEnv(t, srv, map[string]string{"AMBIENT_EFFECTS": "6"}), "--ambient", "on")
		if code != exitFail || !strings.Contains(log, "different ambient light state") {
			t.Errorf("exit = %d, output %s", code, log)
		}
	})
	t.Run("unreachable device", func(t *testing.T) {
		t.Parallel()
		if code, _ := runCLI(t, testEnv(t, nil, nil), "--ambient", "off"); code != exitFail {
			t.Errorf("exit = %d, want %d", code, exitFail)
		}
	})
}

func TestRefreshTokenNeedsExplicitOptIn(t *testing.T) {
	t.Parallel()
	code, log := runCLI(t, testEnv(t, nil, nil), "--refresh-claude-token")
	if code != exitFail || !strings.Contains(log, "CLAUDE_USAGE_ENABLED") {
		t.Errorf("exit = %d, output %s", code, log)
	}
	code, log = runCLI(t, testEnv(t, nil, map[string]string{"CLAUDE_USAGE_ENABLED": "true"}), "--refresh-claude-token")
	if code != exitFail || !strings.Contains(log, "CLAUDE_OAUTH_REFRESH") {
		t.Errorf("exit = %d, output %s", code, log)
	}
}

func TestServeStopsOnCancelledContext(t *testing.T) {
	t.Parallel()
	frame, srv := newFakeFrame(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out bytes.Buffer
	code := run(ctx, nil, testEnv(t, srv, nil), &out, &out)
	if code != exitOK {
		t.Errorf("exit = %d: %s", code, out.String())
	}
	if _, paths := frame.seen(); strings.Contains(strings.Join(paths, " "), "clock") {
		t.Errorf("a frame was pushed after cancellation: %v", paths)
	}
}

// TestRunWarnsAboutObsoleteFreedomVariables: a leftover login/password
// configuration is named in the startup log, without its values, and does not
// stop the service.
func TestRunWarnsAboutObsoleteFreedomVariables(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "preview.jpg")
	env := testEnv(t, nil, map[string]string{
		"FREEDOM_LOGIN": "login-marker@example.test", "FREEDOM_PASSWORD": "password-marker", "FREEDOM_USER_ID": "",
	})
	code, log := runCLI(t, env, "--once", "--fake", "--frame", "0", "--out", out)
	if code != exitOK {
		t.Fatalf("exit = %d: %s", code, log)
	}
	if !strings.Contains(log, "obsolete variables") ||
		!strings.Contains(log, "FREEDOM_LOGIN FREEDOM_PASSWORD FREEDOM_USER_ID") {
		t.Errorf("no obsolete-variable warning naming all three: %s", log)
	}
	for _, secret := range []string{"login-marker", "password-marker"} {
		if strings.Contains(log, secret) {
			t.Errorf("log leaks %q: %s", secret, log)
		}
	}

	_, clean := runCLI(t, testEnv(t, nil, nil), "--once", "--fake", "--frame", "0", "--out", out)
	if strings.Contains(clean, "obsolete variables") {
		t.Errorf("warning without obsolete variables: %s", clean)
	}
}

func TestWireRespectsOptIns(t *testing.T) {
	t.Parallel()
	cfg, err := config.LoadFrom(testEnv(t, nil, map[string]string{
		"TRADENET_PUBLIC_KEY": "pub-marker", "TRADENET_PRIVATE_KEY": "priv-marker",
		"CLAUDE_USAGE_ENABLED": "true", "CODEX_USAGE_ENABLED": "true", "ANTIGRAVITY_USAGE_ENABLED": "true",
	}))
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	deps := wire(cfg, newLogger("info", &log), nil)
	if deps.Portfolio == nil || deps.News == nil || deps.Quotes == nil || deps.Claude == nil ||
		deps.Codex == nil || deps.Antigravity == nil || deps.Weather == nil || deps.QuoteText == nil || deps.QuoteBackup == nil {
		t.Errorf("deps not wired: %+v", deps)
	}
	if !strings.Contains(log.String(), "API key pair") {
		t.Errorf("Freedom24 auth mode not reported: %s", log.String())
	}
	for _, secret := range []string{"pub-marker", "priv-marker"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("log leaks %q: %s", secret, log.String())
		}
	}

	bare, err := config.LoadFrom(testEnv(t, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	deps = wire(bare, newLogger("error", io.Discard), nil)
	if deps.Portfolio != nil || deps.Claude != nil || deps.Codex != nil || deps.Antigravity != nil {
		t.Errorf("disabled sources wired: %+v", deps)
	}
}

// TestNotifyReady pins R07: readiness reaches a systemd notification socket.
// TestNotifyDoesNotBlockOnAFullSocket pins the review's R07 finding: a
// notification socket whose queue is full costs at most notifyTimeout.
func TestNotifyDoesNotBlockOnAFullSocket(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	addr := &net.UnixAddr{Name: filepath.Join(dir, "n"), Net: "unixgram"}
	listener, err := net.ListenUnixgram("unixgram", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := listener.Close(); err != nil {
			t.Error(err)
		}
	})
	// Nobody reads: fill the receiver's queue. One sender runs out of its own
	// send buffer first, so senders are added until a fresh one cannot write.
	full := false
	for range 64 {
		filler, err := net.DialUnix("unixgram", nil, addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := filler.Close(); err != nil {
				t.Error(err)
			}
		})
		if err := filler.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
			t.Fatal(err)
		}
		sent := 0
		for ; sent < 1<<16; sent++ {
			if _, err := filler.Write([]byte{'x'}); err != nil {
				break
			}
		}
		if sent == 0 {
			full = true
			break
		}
	}
	if !full {
		t.Skip("could not fill the notification queue on this kernel")
	}
	start := time.Now()
	if err := sdNotify(addr.Name, "READY=1"); err == nil {
		t.Fatal("write to a full socket reported success")
	}
	if took := time.Since(start); took > notifyTimeout+2*time.Second {
		t.Errorf("sdNotify blocked for %v", took)
	}
}

func TestNotifyReady(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "sd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	sock := filepath.Join(dir, "n")
	conn, err := net.ListenUnixgram("unixgram", &net.UnixAddr{Name: sock, Net: "unixgram"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
	})

	lookup := func(k string) (string, bool) {
		return map[string]string{"NOTIFY_SOCKET": sock}[k], k == "NOTIFY_SOCKET"
	}
	notify := notifier(lookup, newLogger("error", io.Discard))
	if notify == nil {
		t.Fatal("no notifier with NOTIFY_SOCKET set")
	}
	notify("degraded: first frame not shown:\nhttp 500")

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	got := string(buf[:n])
	if got != "READY=1\nSTATUS=degraded: first frame not shown: http 500" {
		t.Errorf("datagram = %q", got)
	}
	if notifier(func(string) (string, bool) { return "", false }, nil) != nil {
		t.Error("notifier without a socket")
	}
	if err := sdNotify(filepath.Join(dir, "missing"), "READY=1"); err == nil {
		t.Error("missing socket accepted")
	}
}

func TestNewLoggerLevels(t *testing.T) {
	t.Parallel()
	for level, wantDebug := range map[string]bool{"debug": true, "info": false, "warn": false, "error": false, "": false} {
		var buf bytes.Buffer
		newLogger(level, &buf).Debug("probe")
		if got := buf.Len() > 0; got != wantDebug {
			t.Errorf("level %q: debug logged = %v", level, got)
		}
	}
	if fmtExpiry(time.Time{}) != "unknown" || fmtExpiry(time.Unix(0, 0).UTC()) != "1970-01-01T00:00:00Z" {
		t.Error("fmtExpiry")
	}
}
