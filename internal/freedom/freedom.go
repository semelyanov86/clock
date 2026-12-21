// Package freedom is a read-only client for the Freedom24 / Tradernet API v3.
// It reads the portfolio (getUserPositions), market reviews (getMarketReviews)
// and instrument quotes (getStockQuotesJson). It never sends a trading command.
//
// Authentication is the official API key pair, with no login, password or
// session: every request is signed on its own. Per the official docs
// (freedom24.com/tradernet-api/auth-api) and the official tradernet-sdk, a
// request is an HTTPS POST to <gateway>/<command> whose body is the command's
// parameters as JSON, carrying three headers:
//
//	X-NtApi-PublicKey  the public key
//	X-NtApi-Timestamp  the current Unix time in seconds
//	X-NtApi-Sig        hex(HMAC-SHA256(private key, body + timestamp))
//
// The private key never leaves the process. Verified live on 2026-12-21: the
// gateway answers HTTP 403 "Invalid signature provided" to a bad signature and
// HTTP 406 "Request is outdated" to a timestamp two minutes old (so every
// request is signed afresh), and it accepts a repeated timestamp, so concurrent
// requests need no coordination.
//
// The gateway sits behind Cloudflare, which rejected the default Go User-Agent
// and the deploy server's IPv6 address, so requests carry a browser User-Agent
// and are dialled over IPv4 only. Redirects are never followed.
package freedom

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

// DefaultAPIURL is the Tradernet API v3 gateway from the official docs; the
// command name is appended as the last path segment.
const DefaultAPIURL = "https://tradernet.com/api"

// The read commands the client sends. getUserPositions is not in the public
// docs but is served to a signed request; it is used instead of the documented
// getPositionJson because only it carries the broker's own account total
// (net_assets), the figure the Freedom24 app shows.
const (
	cmdPositions = "getUserPositions"
	cmdReviews   = "getMarketReviews"
	cmdQuotes    = "getStockQuotesJson"
)

// ErrMissingKeys reports that the API key pair is incomplete.
var ErrMissingKeys = errors.New("tradernet api public and private keys are both required")

// Client is a Freedom24 API v3 client signed with an API key pair. It holds no
// session and is safe for concurrent use.
type Client struct {
	publicKey  string
	privateKey []byte
	baseURL    string
	gateway    *url.URL // parsed baseURL; commands are joined onto its path
	timeout    time.Duration
	httpc      *http.Client
	log        *slog.Logger
	logBodies  bool
	now        func() time.Time
}

// HTTPError is a non-200 answer from the gateway. Message is the gateway's
// error text when it is plain words (see safeMessage), such as "Invalid
// signature provided"; the rest of the body is not kept.
type HTTPError struct {
	Cmd     string
	Status  int
	Message string
}

func (e *HTTPError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("%s: http %d: %s", e.Cmd, e.Status, e.Message)
	}
	return fmt.Sprintf("%s: http %d", e.Cmd, e.Status)
}

// maxResponseBytes caps a single API response to guard against runaway reads.
const maxResponseBytes = 4 << 20

// defaultTimeout bounds one request when the caller's context has no tighter
// deadline.
const defaultTimeout = 30 * time.Second

// userAgent is a browser-like User-Agent. The Tradernet gateway sits behind a
// WAF (Cloudflare) that returned HTTP 403 to the default Go User-Agent.
const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

// Option customises a Client.
type Option func(*Client)

// WithAPIURL overrides the gateway (DefaultAPIURL); empty keeps the default.
func WithAPIURL(u string) Option {
	u = strings.TrimSpace(u)
	return func(c *Client) {
		if u != "" {
			c.baseURL = u
		}
	}
}

// WithTimeout overrides the per-request timeout (30 s by default).
func WithTimeout(d time.Duration) Option { return func(c *Client) { c.timeout = d } }

// WithLogger sets the logger (slog.Default when unset).
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// WithBodyLogging enables debug logging of response bodies for E2E debugging.
// Even then every field whose name suggests a credential or identity (login,
// token, user id, e-mail, phone, …) is masked, free text is replaced, and a
// non-JSON body is logged by length only. The remaining account figures are
// what the option is for, so it must stay off in normal operation.
func WithBodyLogging(on bool) Option { return func(c *Client) { c.logBodies = on } }

// New returns a client that signs every request with the given key pair.
func New(publicKey, privateKey string, opts ...Option) (*Client, error) {
	publicKey, privateKey = strings.TrimSpace(publicKey), strings.TrimSpace(privateKey)
	if publicKey == "" || privateKey == "" {
		return nil, ErrMissingKeys
	}
	c := &Client{
		publicKey:  publicKey,
		privateKey: []byte(privateKey),
		baseURL:    DefaultAPIURL,
		timeout:    defaultTimeout,
		now:        time.Now,
	}
	for _, o := range opts {
		o(c)
	}
	gw, err := url.Parse(c.baseURL)
	if err != nil || gw.Scheme == "" || gw.Host == "" {
		// The URL itself is not repeated: it may carry a query the error must not leak.
		return nil, errors.New("invalid tradernet api url")
	}
	c.gateway = gw
	if c.log == nil {
		c.log = slog.Default()
	}
	c.httpc = &http.Client{
		Timeout:       c.timeout,
		Transport:     ipv4Transport(),
		CheckRedirect: hardening.NoRedirect, // a signed request must not follow a redirect
	}
	return c, nil
}

// ipv4Transport returns a transport that reaches the gateway over IPv4 only.
// Cloudflare in front of Tradernet answers HTTP 403 to the deploy server's IPv6
// address while its IPv4 address passes, and Go prefers IPv6 whenever both
// resolve, so nearly every request was rejected.
func ipv4Transport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	d := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	t.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		return d.DialContext(ctx, "tcp4", addr)
	}
	return t
}

// sign returns the request signature: hex HMAC-SHA256 of the body followed by
// the timestamp, keyed with the private key.
func (c *Client) sign(body []byte, timestamp string) string {
	mac := hmac.New(sha256.New, c.privateKey)
	mac.Write(body)
	mac.Write([]byte(timestamp))
	return hex.EncodeToString(mac.Sum(nil))
}

// call sends one signed command and returns the response body. params is
// marshalled as the JSON body; nil sends an empty object. A non-200 status is
// an *HTTPError.
func (c *Client) call(ctx context.Context, cmd string, params any) (json.RawMessage, error) {
	if params == nil {
		params = struct{}{}
	}
	body, err := json.Marshal(params)
	if err != nil {
		return nil, fmt.Errorf("marshal %s params: %w", cmd, err)
	}
	// JoinPath keeps a query on the gateway URL and copes with a trailing slash.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.gateway.JoinPath(cmd).String(), bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("new %s request: %w", cmd, err)
	}
	ts := strconv.FormatInt(c.now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-NtApi-PublicKey", c.publicKey)
	req.Header.Set("X-NtApi-Timestamp", ts)
	req.Header.Set("X-NtApi-Sig", c.sign(body, ts))

	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, hardening.StripURL(err))
	}
	raw, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if resp.StatusCode != http.StatusOK {
		// The status alone classifies the answer, even when the body is cut off
		// or oversized; a readable body only adds the gateway's reason.
		he := &HTTPError{Cmd: cmd, Status: resp.StatusCode}
		if err == nil {
			c.logResponse(cmd, resp.StatusCode, raw)
			he.Message = c.scrubText(gatewayMessage(raw))
		}
		return nil, he
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	c.logResponse(cmd, resp.StatusCode, raw)
	if err := c.bodyError(raw); err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	return raw, nil
}

// gatewayStatus is the failure envelope the gateway may put on any answer:
// business errors arrive with HTTP 200 and an error text in the body.
type gatewayStatus struct {
	Error   lenientString `json:"error"`
	ErrMsg  lenientString `json:"errMsg"`
	Code    flexFloat     `json:"code"`
	Success *bool         `json:"success"`
}

func (g gatewayStatus) message() string { return firstNonEmpty(string(g.Error), string(g.ErrMsg)) }

func (g gatewayStatus) code() int {
	if g.Code.ok() {
		return int(g.Code.V)
	}
	return 0
}

// gatewayMessage extracts the gateway's error text from a failure body, kept
// only when it is plain words.
func gatewayMessage(raw []byte) string {
	var g gatewayStatus
	if json.Unmarshal(raw, &g) != nil {
		return ""
	}
	return safeMessage(g.message())
}

// bodyError rejects an HTTP 200 answer that reports a failure — an error text
// at the top level or inside "result", or success:false — so data sitting next
// to it (an empty list, a zero total, a price) is never published as fresh and
// the caller keeps its last good values. A body that is not a JSON object is
// left to the command's parser.
func (c *Client) bodyError(raw []byte) error {
	var top struct {
		gatewayStatus
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	var inner gatewayStatus
	if len(top.Result) > 0 && json.Unmarshal(top.Result, &inner) != nil {
		inner = gatewayStatus{} // result is not an object (a list, a scalar): nothing to inspect
	}
	for _, g := range []gatewayStatus{top.gatewayStatus, inner} {
		if msg := g.message(); msg != "" {
			return &APIError{Code: g.code(), Message: c.scrubText(safeMessage(msg))}
		}
	}
	if top.Success != nil && !*top.Success {
		return &APIError{Code: top.code(), Message: "request failed"}
	}
	return nil
}

// scrubText replaces the configured keys in gateway text, should the gateway
// ever echo them back, before the text reaches an error or the journal.
func (c *Client) scrubText(s string) string {
	if s == "" {
		return s
	}
	return strings.NewReplacer(c.publicKey, "[redacted]", string(c.privateKey), "[redacted]").Replace(s)
}

// scrubbedError is an error whose text had a key removed. It still unwraps to
// the original, so errors.Is/As keep working.
type scrubbedError struct {
	err error
	msg string
}

func (e *scrubbedError) Error() string { return e.msg }
func (e *scrubbedError) Unwrap() error { return e.err }

// scrub makes sure no error leaving the client carries a key in its text,
// whichever path (gateway envelope, a quote's own error, …) produced it.
func (c *Client) scrub(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if clean := c.scrubText(msg); clean != msg {
		return &scrubbedError{err: err, msg: clean}
	}
	return err
}

// logResponse writes the debug trace of one response: its size, or — only on
// explicit opt-in — its redacted body.
func (c *Client) logResponse(cmd string, status int, body []byte) {
	if !c.logBodies {
		c.log.Debug("freedom response", "cmd", cmd, "http", status, "bytes", len(body))
		return
	}
	c.log.Debug("freedom response", "cmd", cmd, "http", status, "body", redactBody(body))
}

// Portfolio reads the account positions, cash balances and the broker's total
// via getUserPositions. The key pair identifies the account, so no user id is
// sent.
func (c *Client) Portfolio(ctx context.Context) (model.Portfolio, error) {
	raw, err := c.call(ctx, cmdPositions, nil)
	if err != nil {
		return model.Portfolio{}, c.scrub(err)
	}
	p, err := parseUserPositions(raw)
	return p, c.scrub(err)
}

type reviewsPage struct {
	Skip int `json:"skip"`
	Take int `json:"take"`
}

type reviewsParams struct {
	Category []string    `json:"category"`
	Author   []string    `json:"author"`
	Page     reviewsPage `json:"page"`
}

// News reads up to n market-review headlines via getMarketReviews.
func (c *Client) News(ctx context.Context, n int) ([]model.NewsItem, error) {
	if n <= 0 {
		n = 9
	}
	raw, err := c.call(ctx, cmdReviews, reviewsParams{
		Category: []string{"any"},
		Author:   []string{"any"},
		Page:     reviewsPage{Skip: 0, Take: n},
	})
	if err != nil {
		return nil, c.scrub(err)
	}
	news, err := extractNews(raw, n)
	return news, c.scrub(err)
}

type quotesParams struct {
	Tickers []string `json:"tickers"`
}

// Quotes reads a snapshot of every symbol in one getStockQuotesJson request.
// Each ticker is requested once however it is spelled, and its quote is
// returned under every configured spelling. The gateway drops unknown tickers
// silently, so a symbol it does not answer — or answers without a usable price
// — is omitted (the caller keeps its last known value) and logged; the call
// fails only when nothing resolves.
func (c *Client) Quotes(ctx context.Context, symbols []string) (map[string]model.Instrument, error) {
	syms := cleanSymbols(symbols)
	if len(syms) == 0 {
		return nil, errors.New("no quote symbols configured")
	}
	raw, err := c.call(ctx, cmdQuotes, quotesParams{Tickers: requestTickers(syms)})
	if err != nil {
		return nil, c.scrub(err)
	}
	out, missing, err := parseQuotes(raw, syms)
	if err != nil {
		return nil, c.scrub(err)
	}
	if len(missing) > 0 {
		c.log.Info("partial quote batch", "resolved", len(out), "missing", missing)
	}
	return out, nil
}

// cleanSymbols trims the symbols and drops blanks and exact duplicates; case
// variants are kept, because the caller looks each spelling up.
func cleanSymbols(symbols []string) []string {
	out := make([]string, 0, len(symbols))
	for _, s := range symbols {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// requestTickers lists each ticker once, ignoring case, in its first spelling.
func requestTickers(symbols []string) []string {
	seen := make(map[string]bool, len(symbols))
	out := make([]string, 0, len(symbols))
	for _, s := range symbols {
		if key := strings.ToUpper(s); !seen[key] {
			seen[key] = true
			out = append(out, s)
		}
	}
	return out
}

// sensitiveKeys are response fields masked in debug body logs whatever their
// type: credentials, session ids and personal identifiers. Keys are compared
// after normaliseKey, so accountId, account_id and Account-ID all match.
var sensitiveKeys = map[string]bool{
	"sid": true, "session": true, "sessionid": true, "token": true, "accesstoken": true,
	"refreshtoken": true, "password": true, "passwd": true, "login": true, "email": true,
	"phone": true, "userid": true, "requesteduserid": true, "clientid": true, "account": true,
	"accountid": true, "fio": true, "firstname": true, "lastname": true, "namefull": true,
	"secret": true, "apikey": true, "publickey": true, "privatekey": true, "key": true,
	"accposid": true,
}

// sensitiveParts mask any key that contains them (e.g. x_session_hash,
// bearerToken, userEmail).
var sensitiveParts = []string{"token", "secret", "password", "session", "email", "phone", "login", "account"}

// safeStringKeys are the only keys whose string values are logged verbatim:
// tickers, currencies, dates and headlines. Every other string — free text that
// may carry a name or another personal detail — is masked; numbers and
// booleans, the figures the option exists for, are kept.
var safeStringKeys = map[string]bool{
	"i": true, "c": true, "ticker": true, "curr": true, "currency": true, "basecurrency": true,
	"xcurr": true, "shortname": true, "title": true, "header": true, "date": true,
	"datetime": true, "pubdate": true, "type": true, "kind": true, "status": true, "cmd": true,
}

func normaliseKey(k string) string {
	return strings.NewReplacer("_", "", "-", "", " ", "").Replace(strings.ToLower(k))
}

func sensitiveKey(k string) bool {
	if sensitiveKeys[k] {
		return true
	}
	for _, part := range sensitiveParts {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// maxLoggedBody caps one logged response body.
const maxLoggedBody = 500

// redactBody masks sensitive fields of a JSON body for the debug log and bounds
// its length. A body that is not JSON is reported by length only, because its
// content cannot be redacted reliably.
func redactBody(body []byte) string {
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Sprintf("<%d bytes, not JSON>", len(body))
	}
	masked, err := json.Marshal(redactValue("", v))
	if err != nil {
		return fmt.Sprintf("<%d bytes>", len(body))
	}
	return truncate(masked)
}

// redactValue masks v in place. key is the normalised name v is stored under
// ("" for array elements and the root), which decides whether a string survives.
func redactValue(key string, v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, inner := range t {
			nk := normaliseKey(k)
			if sensitiveKey(nk) {
				t[k] = "[redacted]"
				continue
			}
			t[k] = redactValue(nk, inner)
		}
	case []any:
		for i, inner := range t {
			t[i] = redactValue(key, inner)
		}
	case string:
		if !safeStringKeys[key] {
			return "[text]"
		}
	}
	return v
}

func truncate(b []byte) string {
	if len(b) > maxLoggedBody {
		return string(b[:maxLoggedBody]) + "…"
	}
	return string(b)
}
