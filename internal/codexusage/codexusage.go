// Package codexusage reads the main Codex rate-limit bucket through the
// official Codex app-server protocol. Each fetch starts a short-lived local
// app-server process, performs the JSONL handshake, reads account limits, and
// exits without starting a model turn.
//
// The child runs with a minimal environment (see hardening.ChildEnv): the
// service's own secrets are not inherited. Its stdout is a plain pipe whose
// read end is closed when the context ends, so a grandchild that inherited the
// write end cannot keep Fetch blocked.
package codexusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

const (
	defaultBinary          = "codex"
	maxProtocolBytes       = 1 << 20
	maxStderrBytes         = 16 << 10
	maxDiagnosticRunes     = 200
	fiveHourWindowDuration = 5 * time.Hour
	weeklyWindowDuration   = 7 * 24 * time.Hour
	// waitDelay bounds how long Wait lingers for the stderr copy after the
	// process exits or the context ends (a grandchild may hold the pipe).
	waitDelay = time.Second
)

// Client reads Codex rate limits by invoking a local Codex CLI installation.
type Client struct {
	binary string
}

// New creates a Codex usage client. An empty binary uses "codex" from PATH.
func New(binary string) *Client {
	if strings.TrimSpace(binary) == "" {
		binary = defaultBinary
	}
	return &Client{binary: binary}
}

// Fetch starts a short-lived app-server process and returns its main Codex
// rate-limit bucket. The CLI runs in its own process group: cancelling ctx
// kills the whole group and unblocks every read, and any helper still alive
// after the app-server exited is killed before Fetch returns.
func (c *Client) Fetch(ctx context.Context) (model.ProviderUsage, error) {
	cmd := exec.CommandContext(ctx, c.binary, "app-server", "--stdio")
	cmd.Env = hardening.ChildEnv(os.Environ(), "CODEX_", "OPENAI_")
	cmd.WaitDelay = waitDelay
	reap := hardening.IsolateProcessGroup(cmd)
	var stderr cappedBuffer
	cmd.Stderr = &stderr

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("open codex stdin: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return model.ProviderUsage{}, errors.Join(
			fmt.Errorf("open codex stdout: %w", err),
			closeError("close codex stdin", stdin),
		)
	}
	stdout := &onceCloser{f: outR}
	cmd.Stdout = outW

	startErr := cmd.Start()
	// The child holds its own copy of the write end; ours must go so EOF can
	// arrive when the child (and anything it spawned) is done.
	writerErr := closeError("close codex stdout writer", outW)
	if startErr != nil {
		return model.ProviderUsage{}, errors.Join(
			fmt.Errorf("start codex app-server: %w", startErr),
			writerErr,
			closeError("close codex stdin", stdin),
			stdout.Close(),
		)
	}
	// Closing the read end unblocks a read stuck on a pipe a grandchild keeps
	// open; the read then fails and the exchange returns.
	stopUnblock := context.AfterFunc(ctx, stdout.closeOnce)
	defer stopUnblock()

	usage, exchangeErr := exchange(io.LimitReader(stdout, maxProtocolBytes), stdin)
	stdinErr := closeError("close codex stdin", stdin)

	// Keep consuming stdout until the process exits, so it can never block on a
	// full pipe while shutting down; the copy ends once the read end is closed.
	drained := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, stdout)
		drained <- err
	}()
	waitErr := cmd.Wait()
	closeErr := stdout.Close()
	drainErr := <-drained
	// A helper left in the group would outlive every poll; it is killed here,
	// and a failure to do so is reported rather than leaking silently.
	reapErr := reap()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return model.ProviderUsage{}, fmt.Errorf("query codex rate limits: %w", ctxErr)
	}
	if exchangeErr != nil {
		return model.ProviderUsage{}, withStderr("query codex rate limits", exchangeErr, stderr.String())
	}
	// ErrWaitDelay means the app-server itself exited cleanly but a process it
	// left behind still held stderr; the answer was already complete.
	if waitErr != nil && !errors.Is(waitErr, exec.ErrWaitDelay) {
		return model.ProviderUsage{}, withStderr("wait for codex app-server", waitErr, stderr.String())
	}
	if drainErr != nil && !errors.Is(drainErr, os.ErrClosed) {
		return model.ProviderUsage{}, fmt.Errorf("drain codex stdout: %w", drainErr)
	}
	if err := errors.Join(writerErr, stdinErr, closeErr, reapErr); err != nil {
		return model.ProviderUsage{}, err
	}
	return usage, nil
}

// onceCloser closes the stdout read end exactly once, from either the
// cancellation hook or the normal path, and reports the first close error.
type onceCloser struct {
	f    *os.File
	once sync.Once
	err  error
}

func (o *onceCloser) Read(p []byte) (int, error) { return o.f.Read(p) }

// Close closes the read end (once) and returns the stored close error.
func (o *onceCloser) Close() error {
	o.closeOnce()
	return o.err
}

// closeOnce is also the cancellation hook: its error is kept and reported by
// the Close call on the normal path.
func (o *onceCloser) closeOnce() {
	o.once.Do(func() {
		if err := o.f.Close(); err != nil {
			o.err = fmt.Errorf("close codex stdout: %w", err)
		}
	})
}

// Requests of the app-server JSON-RPC handshake.
type (
	clientInfo struct {
		Name    string `json:"name"`
		Title   string `json:"title"`
		Version string `json:"version"`
	}
	initializeParams struct {
		ClientInfo clientInfo `json:"clientInfo"`
	}
	rpcRequest struct {
		ID     int    `json:"id,omitempty"`
		Method string `json:"method"`
		Params any    `json:"params,omitempty"`
	}
	emptyParams struct{}
)

func exchange(input io.Reader, output io.Writer) (model.ProviderUsage, error) {
	enc := json.NewEncoder(output)
	dec := json.NewDecoder(input)

	if err := enc.Encode(rpcRequest{ID: 1, Method: "initialize", Params: initializeParams{
		ClientInfo: clientInfo{Name: "clock_dashboard", Title: "Clock Dashboard", Version: "1.0.0"},
	}}); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("send codex initialize: %w", err)
	}
	if _, err := readResponse(dec, 1); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("initialize codex app-server: %w", err)
	}

	if err := enc.Encode(rpcRequest{Method: "initialized", Params: emptyParams{}}); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("send codex initialized: %w", err)
	}
	if err := enc.Encode(rpcRequest{ID: 2, Method: "account/rateLimits/read"}); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("request codex rate limits: %w", err)
	}

	result, err := readResponse(dec, 2)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("read codex rate limits: %w", err)
	}
	return parseResult(result)
}

type rpcMessage struct {
	ID     json.RawMessage `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func readResponse(dec *json.Decoder, id int) (json.RawMessage, error) {
	wantID := strconv.Itoa(id)
	for {
		var msg rpcMessage
		if err := dec.Decode(&msg); err != nil {
			return nil, fmt.Errorf("decode app-server message: %w", err)
		}
		if string(bytes.TrimSpace(msg.ID)) != wantID {
			continue
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("rpc error %d: %s", msg.Error.Code, hardening.Summarize(msg.Error.Message, maxDiagnosticRunes))
		}
		if len(msg.Result) == 0 || bytes.Equal(msg.Result, []byte("null")) {
			return nil, fmt.Errorf("app-server response %d has no result", id)
		}
		return msg.Result, nil
	}
}

type rateLimitsResult struct {
	RateLimits *rateLimitSnapshot `json:"rateLimits"`
}

type rateLimitSnapshot struct {
	Primary   *rateLimitWindow `json:"primary"`
	Secondary *rateLimitWindow `json:"secondary"`
}

type rateLimitWindow struct {
	UsedPercent       *float64 `json:"usedPercent"`
	WindowDurationMin *int64   `json:"windowDurationMins"`
	ResetsAt          *int64   `json:"resetsAt"`
}

func parseResult(raw json.RawMessage) (model.ProviderUsage, error) {
	var result rateLimitsResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return model.ProviderUsage{}, fmt.Errorf("decode rate-limit result: %w", err)
	}
	if result.RateLimits == nil {
		return model.ProviderUsage{}, errors.New("rate-limit result has no main bucket")
	}

	primary, err := toUsageWindow(result.RateLimits.Primary)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("decode primary codex window: %w", err)
	}
	secondary, err := toUsageWindow(result.RateLimits.Secondary)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("decode secondary codex window: %w", err)
	}
	fiveHour, weekly := normalizeWindows(primary, secondary)
	if !fiveHour.Valid && !weekly.Valid {
		// Windows of an unknown length (neither 5h nor weekly) are dropped by
		// normalizeWindows; with nothing left the answer is not usable, and the
		// previous data must stay rather than be replaced by an empty panel.
		return model.ProviderUsage{}, fmt.Errorf("main codex bucket has no 5h or weekly window (durations %v, %v)",
			primary.Duration, secondary.Duration)
	}
	primary, secondary = fiveHour, weekly
	return model.ProviderUsage{
		Updated:   time.Now(),
		Primary:   primary,
		Secondary: secondary,
	}, nil
}

func normalizeWindows(primary, secondary model.UsageWindow) (model.UsageWindow, model.UsageWindow) {
	var fiveHour model.UsageWindow
	var weekly model.UsageWindow
	for _, window := range []model.UsageWindow{primary, secondary} {
		switch window.Duration {
		case fiveHourWindowDuration:
			fiveHour = window
		case weeklyWindowDuration:
			weekly = window
		}
	}

	if primary.Valid && primary.Duration == 0 {
		fiveHour = primary
	}
	if secondary.Valid && secondary.Duration == 0 {
		weekly = secondary
	}
	return fiveHour, weekly
}

func toUsageWindow(window *rateLimitWindow) (model.UsageWindow, error) {
	if window == nil {
		return model.UsageWindow{}, nil
	}
	if window.UsedPercent == nil {
		return model.UsageWindow{}, errors.New("usedPercent is missing")
	}
	if *window.UsedPercent < 0 || *window.UsedPercent > 100 {
		return model.UsageWindow{}, fmt.Errorf("usedPercent out of range: %v", *window.UsedPercent)
	}

	var duration time.Duration
	if window.WindowDurationMin != nil {
		duration = time.Duration(*window.WindowDurationMin) * time.Minute
	}
	var resetAt time.Time
	if window.ResetsAt != nil && *window.ResetsAt > 0 {
		resetAt = time.Unix(*window.ResetsAt, 0)
	}
	return model.UsageWindow{
		Utilization: *window.UsedPercent / 100,
		Duration:    duration,
		ResetAt:     resetAt,
		Valid:       true,
	}, nil
}

func closeError(action string, closer io.Closer) error {
	if err := closer.Close(); err != nil {
		if errors.Is(err, os.ErrClosed) {
			return nil
		}
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

// withStderr adds a bounded, redacted summary of the CLI's stderr: enough for an
// operator to see "not logged in", never a token the CLI may have printed.
func withStderr(action string, err error, stderr string) error {
	stderr = hardening.Summarize(stderr, maxDiagnosticRunes)
	if stderr == "" {
		return fmt.Errorf("%s: %w", action, err)
	}
	return fmt.Errorf("%s: %w; stderr: %s", action, err, stderr)
}

type cappedBuffer struct {
	buf bytes.Buffer
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	remaining := maxStderrBytes - b.buf.Len()
	if remaining > 0 {
		if _, err := b.buf.Write(p[:min(len(p), remaining)]); err != nil {
			return 0, fmt.Errorf("buffer codex stderr: %w", err)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	return b.buf.String()
}
