// Package claudeusage reads Claude's unified rate-limit usage — the same
// 5-hour and weekly windows shown by Claude Code's /usage — by probing the
// Anthropic API with the Claude Code OAuth token and reading the
// anthropic-ratelimit-unified-* response headers.
//
// This relies on the subscription OAuth token (from the Claude Code
// credentials file) and on rate-limit response headers; both are outside the
// documented API surface and may change without notice. The probe sends a
// 1-token message, so each poll consumes a negligible amount of the same
// quota it reports.
package claudeusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

const (
	defaultAPIURL = "https://api.anthropic.com"
	defaultModel  = "claude-haiku-4-5-20251001"

	// systemPrompt is required: the OAuth token is only accepted on requests
	// that identify as Claude Code.
	systemPrompt = "You are Claude Code, Anthropic's official CLI for Claude."

	anthropicVersion = "2023-06-01"
	oauthBeta        = "oauth-2025-04-20"

	// maxUtilization bounds an accepted utilization header. The API reports a
	// fraction of the window (0.34 = 34 %); a value a little above 1 means the
	// limit is exceeded and is shown as 100 %. Anything larger suggests the
	// header changed scale or meaning and is rejected rather than misdrawn.
	maxUtilization = 1.5

	// maxProbeBody caps how much of the (unused) probe response is drained.
	maxProbeBody = 1 << 20
)

// ErrUnauthorized reports that the API rejected the OAuth token (HTTP 401). The
// token is renewed out of process by the official Claude CLI (see deploy/), so
// the widget keeps its last data, marked stale, until a valid token appears.
var ErrUnauthorized = errors.New("claude oauth token rejected (http 401)")

// TokenFunc returns the current OAuth access token. It is called on every fetch
// so a token refreshed (by this service or by Claude Code) is picked up
// automatically.
type TokenFunc func(ctx context.Context) (string, error)

// Client probes the Anthropic API for unified rate-limit usage.
type Client struct {
	apiURL string
	model  string
	token  TokenFunc
	httpc  *http.Client
	store  *credStore
	log    *slog.Logger
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client (used in tests).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpc = h } }

// WithBaseURL overrides the API base URL (used in tests).
func WithBaseURL(u string) Option {
	return func(c *Client) { c.apiURL = strings.TrimRight(u, "/") }
}

// WithModel overrides the probe model (empty keeps the default).
func WithModel(m string) Option {
	return func(c *Client) {
		if m != "" {
			c.model = m
		}
	}
}

// WithTokenFunc overrides how the OAuth token is obtained (used in tests).
func WithTokenFunc(f TokenFunc) Option { return func(c *Client) { c.token = f } }

// WithLogger attaches a logger so token-refresh attempts and outcomes are
// visible in the service journal.
func WithLogger(l *slog.Logger) Option {
	return func(c *Client) {
		c.log = l
		c.store.log = l
	}
}

// WithOAuthRefresh enables in-process refresh of the OAuth token: when the token
// is near expiry (or rejected with 401) the client exchanges the stored refresh
// token for a fresh one and rewrites the credentials file. Empty url/clientID
// fall back to the Claude Code defaults.
func WithOAuthRefresh(tokenURL, clientID string) Option {
	return func(c *Client) {
		c.store.refresh = true
		c.store.tokenURL = orDefault(tokenURL, defaultOAuthTokenURL)
		c.store.clientID = orDefault(clientID, defaultOAuthClientID)
	}
}

// New returns a client that reads the OAuth token from the Claude Code
// credentials file at credentialsPath. The path is read on every fetch so a
// freshly refreshed token is used automatically.
func New(credentialsPath string, timeout time.Duration, opts ...Option) *Client {
	// Neither client follows redirects: both requests carry an OAuth token.
	store := &credStore{
		path:  credentialsPath,
		httpc: &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
	}
	c := &Client{
		apiURL: defaultAPIURL,
		model:  defaultModel,
		httpc:  &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
		store:  store,
	}
	c.token = store.accessToken
	for _, o := range opts {
		o(c)
	}
	return c
}

// Fetch probes the API and returns the 5-hour and weekly usage windows. When
// the probe is rejected with 401 and in-process refresh is enabled, it
// refreshes the token once and retries; otherwise a 401 is ErrUnauthorized.
func (c *Client) Fetch(ctx context.Context) (model.ProviderUsage, error) {
	usage, err := c.probe(ctx)
	if !errors.Is(err, ErrUnauthorized) || c.store == nil || !c.store.refresh {
		return usage, err
	}
	if rerr := c.store.refreshOn401(ctx); rerr != nil {
		return model.ProviderUsage{}, errors.Join(err, fmt.Errorf("refresh after 401: %w", rerr))
	}
	return c.probe(ctx)
}

// ForceRefresh refreshes the OAuth token immediately and reports the old and new
// expiry. It powers the `--refresh-claude-token` command and requires refresh to
// be enabled (see WithOAuthRefresh).
func (c *Client) ForceRefresh(ctx context.Context) (oldExpiry, newExpiry time.Time, err error) {
	if c.store == nil || !c.store.refresh {
		return time.Time{}, time.Time{}, fmt.Errorf("oauth refresh is not enabled")
	}
	return c.store.forceRefresh(ctx)
}

// probeRequest is the minimal Claude Code message sent by the probe.
type probeRequest struct {
	Model     string         `json:"model"`
	MaxTokens int            `json:"max_tokens"`
	System    string         `json:"system"`
	Messages  []probeMessage `json:"messages"`
}

type probeMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// probe sends one minimal Claude Code message and reads the unified rate-limit
// headers. Usage is accepted only from a 200 answer or a 429 (the window is
// exhausted, which the headers then report); any other status is an error even
// if it happens to carry rate-limit headers.
func (c *Client) probe(ctx context.Context) (model.ProviderUsage, error) {
	token, err := c.token(ctx)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("read oauth token: %w", err)
	}

	body, err := json.Marshal(probeRequest{
		Model:     c.model,
		MaxTokens: 1,
		System:    systemPrompt,
		Messages:  []probeMessage{{Role: "user", Content: "ping"}},
	})
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("encode request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiURL+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", anthropicVersion)
	req.Header.Set("anthropic-beta", oauthBeta)
	req.Header.Set("content-type", "application/json")

	resp, err := c.httpc.Do(req)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("probe anthropic api: %w", hardening.StripURL(err))
	}
	// The body is unused; drain it (bounded) so the connection can be reused. A
	// failed drain costs only that reuse, so it is traced and not returned.
	if _, derr := hardening.ReadBody(resp.Body, maxProbeBody); derr != nil && c.log != nil {
		c.log.Debug("claude probe body not drained", "err", derr)
	}

	switch resp.StatusCode {
	case http.StatusOK, http.StatusTooManyRequests:
	case http.StatusUnauthorized:
		return model.ProviderUsage{}, ErrUnauthorized
	default:
		return model.ProviderUsage{}, fmt.Errorf("anthropic api http %d", resp.StatusCode)
	}
	usage, err := parseUsage(resp.Header)
	if err != nil {
		return model.ProviderUsage{}, fmt.Errorf("http %d: %w", resp.StatusCode, err)
	}
	usage.Updated = time.Now()
	return usage, nil
}

// parseUsage extracts the unified rate-limit windows from the response headers.
// The 5-hour window is required; the weekly one is optional (Valid=false when
// absent). A present but malformed utilization or reset value is an error, so a
// garbled header is never drawn as a real percentage.
func parseUsage(h http.Header) (model.ProviderUsage, error) {
	primary, ok, err := parseWindow(h, "5h", 5*time.Hour)
	if err != nil {
		return model.ProviderUsage{}, err
	}
	if !ok {
		return model.ProviderUsage{}, errors.New("no unified rate-limit headers in response")
	}
	secondary, _, err := parseWindow(h, "7d", 7*24*time.Hour)
	if err != nil {
		return model.ProviderUsage{}, err
	}
	return model.ProviderUsage{Primary: primary, Secondary: secondary}, nil
}

// parseWindow reads one window's utilization and reset headers. ok is false
// when the utilization header is absent.
func parseWindow(h http.Header, name string, d time.Duration) (model.UsageWindow, bool, error) {
	prefix := "anthropic-ratelimit-unified-" + name
	raw := strings.TrimSpace(h.Get(prefix + "-utilization"))
	if raw == "" {
		return model.UsageWindow{}, false, nil
	}
	u, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(u) || math.IsInf(u, 0) || u < 0 || u > maxUtilization {
		return model.UsageWindow{}, false, fmt.Errorf("invalid %s utilization %q", name, raw)
	}
	reset, err := parseReset(h.Get(prefix + "-reset"))
	if err != nil {
		return model.UsageWindow{}, false, fmt.Errorf("invalid %s reset: %w", name, err)
	}
	return model.UsageWindow{
		Utilization: min(u, 1),
		Duration:    d,
		ResetAt:     reset,
		Valid:       true,
	}, true, nil
}

// parseReset accepts the reset instant as unix seconds (the observed format) or
// RFC 3339. An absent header is a zero time (no countdown is drawn).
func parseReset(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}, nil
	}
	if sec, err := strconv.ParseInt(s, 10, 64); err == nil {
		if sec <= 0 {
			return time.Time{}, fmt.Errorf("non-positive timestamp %d", sec)
		}
		return time.Unix(sec, 0), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("unrecognised timestamp %q", s)
	}
	return t, nil
}
