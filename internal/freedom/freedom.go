// Package freedom is a read-only client for the Freedom24 / Tradernet session
// API. It authenticates with login+password (authByLogin), keeps the returned
// SID, and reads the portfolio (getUserPositions), market reviews
// (getMarketReviews) and instrument quotes (getSecurityInfo). It never sends a
// trading command.
//
// Session mode: authByLogin's viewOnlyMode follows WithViewOnly. The package
// default is view-only, but the service configures a full session
// (FREEDOM_VIEW_ONLY=false) because Tradernet withholds the per-position
// breakdown and the real account total from a view-only session (verified E2E
// on 2026-06-07). Safety comes from the client only issuing read commands.
//
// Transport (confirmed against the official docs): every request is an HTTPS
// POST to the API gateway with a single form field "q" holding a JSON string
// {"cmd":..,"SID":..,"params":..}. authByLogin returns {"success":true,
// "logged":true,"SID":".."}; the SID is echoed back on every subsequent call.
// The gateway sits behind Cloudflare, which rejects the default Go User-Agent
// and the deploy server's IPv6 address, so requests carry a browser User-Agent
// and are dialled over IPv4 only. Redirects are never followed.
package freedom

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

// DefaultAPIURL is the Tradernet API gateway used by the official docs.
const DefaultAPIURL = "https://tradernet.com/api"

// Client is a session-authenticated Freedom24 client. It is safe for
// concurrent use: concurrent callers share one session and one login.
type Client struct {
	login     string
	password  string
	userID    string
	baseURL   string
	httpc     *http.Client
	log       *slog.Logger
	logBodies bool
	viewOnly  bool

	// authSem (capacity 1) serialises authByLogin so concurrent fetchers issue
	// one login. A channel rather than a mutex so waiting honours ctx.
	authSem chan struct{}
	mu      sync.Mutex
	sid     string
	gen     uint64 // incremented on every successful login

	// loginErr is the last failed login and loginRetryAt when the next attempt
	// may run. Until then every caller — the requests that queued behind the
	// failed login and the rest of a quote batch — gets that same error instead
	// of sending another authByLogin with the same (wrong) credentials.
	// Guarded by authSem.
	loginErr     error
	loginRetryAt time.Time
	now          func() time.Time

	quoteRound atomic.Uint64 // rotates the first symbol of each Quotes batch
}

// HTTPError is a non-200 answer from the gateway. The body is not kept: it may
// hold account data and is never needed to handle the failure.
type HTTPError struct {
	Cmd    string
	Status int
}

func (e *HTTPError) Error() string { return fmt.Sprintf("%s: http %d", e.Cmd, e.Status) }

// errSessionRejected reports that the gateway still refused the session after a
// fresh login, so the request is not retried again.
var errSessionRejected = errors.New("session rejected after re-login")

// maxResponseBytes caps a single API response to guard against runaway reads.
const maxResponseBytes = 4 << 20

// loginRetryDelay is how long a failed login is reused before the next attempt.
const loginRetryDelay = time.Minute

// perQuoteTimeout bounds one getSecurityInfo call inside a Quotes batch. A quote
// normally answers in well under a second; the cap keeps a stalled ticker from
// spending the caller's whole budget on itself.
const perQuoteTimeout = 6 * time.Second

// userAgent is a browser-like User-Agent. The Tradernet gateway sits behind a
// WAF (Cloudflare) that returns HTTP 403 to the default Go User-Agent, so every
// request must present a realistic browser identity.
const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 " +
	"(KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client (used in tests).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpc = h } }

// WithBodyLogging enables debug logging of response bodies for E2E debugging.
// Even then the authByLogin answer is never logged, and in other bodies every
// field whose name suggests a credential or identity (SID, login, password,
// token, user id, e-mail, phone, …) is masked; non-JSON bodies are logged by
// length only. The remaining account figures are what the option is for, so it
// must stay off in normal operation.
func WithBodyLogging(on bool) Option { return func(c *Client) { c.logBodies = on } }

// WithViewOnly sets the authByLogin viewOnlyMode flag. View-only is the
// package default (the session cannot trade), but Tradernet then returns no
// per-position portfolio breakdown and an aggregate that is not the real
// balance; pass false to receive positions. Either way the client only reads.
func WithViewOnly(on bool) Option { return func(c *Client) { c.viewOnly = on } }

// New returns a Freedom24 client. apiURL defaults to DefaultAPIURL when empty.
func New(login, password, userID, apiURL string, timeout time.Duration, log *slog.Logger, opts ...Option) (*Client, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, fmt.Errorf("cookie jar: %w", err)
	}
	if log == nil {
		log = slog.Default()
	}
	if apiURL == "" {
		apiURL = DefaultAPIURL
	}
	c := &Client{
		login:    login,
		password: password,
		userID:   userID,
		baseURL:  strings.TrimRight(apiURL, "/"),
		httpc: &http.Client{
			Timeout:       timeout,
			Jar:           jar,
			Transport:     ipv4Transport(),
			CheckRedirect: hardening.NoRedirect, // credentials must not follow a redirect
		},
		log:      log,
		viewOnly: true, // package default; WithViewOnly(false) opts into positions
		authSem:  make(chan struct{}, 1),
		now:      time.Now,
	}
	for _, o := range opts {
		o(c)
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

// request is the "q" envelope of every gateway call.
type request struct {
	Cmd    string `json:"cmd"`
	SID    string `json:"SID,omitempty"`
	Params any    `json:"params,omitempty"`
}

// userIDParam is a Tradernet user id: sent as a JSON number when numeric (the
// gateway's own type), otherwise as a string.
type userIDParam string

func (u userIDParam) MarshalJSON() ([]byte, error) {
	if n, err := strconv.ParseInt(string(u), 10, 64); err == nil {
		return []byte(strconv.FormatInt(n, 10)), nil
	}
	b, err := json.Marshal(string(u))
	if err != nil {
		return nil, fmt.Errorf("marshal user id: %w", err)
	}
	return b, nil
}

type authParams struct {
	Login        string      `json:"login"`
	Password     string      `json:"password"`
	ViewOnlyMode bool        `json:"viewOnlyMode"`
	RememberMe   int         `json:"rememberMe"`
	GetAccounts  bool        `json:"getAccounts"`
	UserID       userIDParam `json:"userId,omitempty"`
}

type positionsParams struct {
	RequestedUserID userIDParam `json:"requestedUserId,omitempty"`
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

type quoteParams struct {
	Ticker string `json:"ticker"`
	Sup    bool   `json:"sup"`
}

// call sends cmd with the given SID (empty for the login itself) and returns
// the response body. A non-200 status is an *HTTPError.
func (c *Client) call(ctx context.Context, cmd, sid string, params any) (json.RawMessage, error) {
	jb, err := json.Marshal(request{Cmd: cmd, SID: sid, Params: params})
	if err != nil {
		return nil, fmt.Errorf("marshal %s payload: %w", cmd, err)
	}
	form := url.Values{"q": {string(jb)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("new %s request: %w", cmd, err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, hardening.StripURL(err))
	}
	body, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if resp.StatusCode != http.StatusOK {
		// The status alone classifies the answer: a 401 must trigger a re-login
		// even when its body is cut off or oversized.
		if err == nil {
			c.logResponse(cmd, resp.StatusCode, body)
		}
		return nil, &HTTPError{Cmd: cmd, Status: resp.StatusCode}
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", cmd, err)
	}
	c.logResponse(cmd, resp.StatusCode, body)
	return body, nil
}

// logResponse writes the debug trace of one response. The login answer is
// never written; other bodies only on explicit opt-in and redacted.
func (c *Client) logResponse(cmd string, status int, body []byte) {
	if !c.logBodies || cmd == "authByLogin" {
		c.log.Debug("freedom response", "cmd", cmd, "http", status, "bytes", len(body))
		return
	}
	c.log.Debug("freedom response", "cmd", cmd, "http", status, "body", redactBody(body))
}

// authenticate performs authByLogin and stores the SID under a new generation.
// A failed login clears the session, so the next call logs in again.
func (c *Client) authenticate(ctx context.Context) error {
	c.mu.Lock()
	uid := c.userID
	c.mu.Unlock()
	raw, err := c.call(ctx, "authByLogin", "", authParams{
		Login:        c.login,
		Password:     c.password,
		ViewOnlyMode: c.viewOnly,
		RememberMe:   1,
		GetAccounts:  false,
		UserID:       userIDParam(uid),
	})
	if err == nil {
		var sid string
		sid, err = parseAuth(raw)
		if err != nil {
			err = fmt.Errorf("authByLogin: %w", err)
		} else {
			c.storeSession(sid, raw)
			return nil
		}
	}
	c.mu.Lock()
	c.sid = ""
	c.mu.Unlock()
	return err
}

func (c *Client) storeSession(sid string, raw json.RawMessage) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sid = sid
	c.gen++
	// Capture the resolved user id (for getUserPositions) when not configured.
	if c.userID != "" {
		return
	}
	var r struct {
		UserID json.Number `json:"userId"`
	}
	if json.Unmarshal(raw, &r) == nil && r.UserID.String() != "" {
		c.userID = r.UserID.String()
	}
}

// session returns the current SID and its generation.
func (c *Client) session() (string, uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sid, c.gen
}

// authorize logs in unless a usable session newer than staleGen already exists.
// Only one login runs at a time; waiting for it honours ctx, and a caller whose
// session was already replaced by a concurrent login reuses that one instead of
// logging in again.
func (c *Client) authorize(ctx context.Context, staleGen uint64) error {
	select {
	case c.authSem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("wait for login: %w", ctx.Err())
	}
	defer func() { <-c.authSem }()

	if sid, gen := c.session(); sid != "" && gen != staleGen {
		return nil
	}
	if c.loginErr != nil && c.now().Before(c.loginRetryAt) {
		return fmt.Errorf("login failed recently, next attempt after %s: %w",
			c.loginRetryAt.Format(time.TimeOnly), c.loginErr)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("login: %w", err)
	}
	err := c.authenticate(ctx)
	switch {
	case err == nil:
		c.loginErr = nil
	case ctx.Err() == nil:
		// A failure of the login itself (not of this caller's deadline) is shared:
		// the same credentials would fail again for everyone waiting.
		c.loginErr, c.loginRetryAt = err, c.now().Add(loginRetryDelay)
	}
	return err
}

// rejected reports whether a call failed because of the session: an HTTP 401
// or a body flagging logged:false / success:false.
func rejected(raw json.RawMessage, err error) bool {
	if err != nil {
		var he *HTTPError
		return errors.As(err, &he) && he.Status == http.StatusUnauthorized
	}
	return looksUnauthorized(raw)
}

// withSession runs cmd on an authenticated session. When the session is
// rejected it logs in again (once, shared with concurrent callers) and retries
// once; a second rejection is an error rather than data.
func (c *Client) withSession(ctx context.Context, cmd string, params any) (json.RawMessage, error) {
	sid, gen := c.session()
	if sid == "" {
		if err := c.authorize(ctx, gen); err != nil {
			return nil, err
		}
		sid, gen = c.session()
	}

	raw, err := c.call(ctx, cmd, sid, params)
	if !rejected(raw, err) {
		return raw, err
	}

	if err := c.authorize(ctx, gen); err != nil {
		return nil, fmt.Errorf("%s: session expired and re-login failed: %w", cmd, err)
	}
	sid, _ = c.session()
	raw, err = c.call(ctx, cmd, sid, params)
	if rejected(raw, err) {
		return nil, fmt.Errorf("%s: %w", cmd, errSessionRejected)
	}
	return raw, err
}

// Portfolio reads the account positions and balances via getUserPositions. It
// returns the full per-position breakdown (which view-only getOPQ omits) plus
// cash balances, keyed to the session's user id.
func (c *Client) Portfolio(ctx context.Context) (model.Portfolio, error) {
	if err := c.ensureUserID(ctx); err != nil {
		return model.Portfolio{}, err
	}
	c.mu.Lock()
	uid := c.userID
	c.mu.Unlock()
	raw, err := c.withSession(ctx, "getUserPositions", positionsParams{RequestedUserID: userIDParam(uid)})
	if err != nil {
		return model.Portfolio{}, err
	}
	return parseUserPositions(raw)
}

// ensureUserID logs in first when no session exists yet, so the user id the
// login reports is known before getUserPositions is scoped to it.
func (c *Client) ensureUserID(ctx context.Context) error {
	if sid, gen := c.session(); sid == "" {
		return c.authorize(ctx, gen)
	}
	return nil
}

// News reads up to n market-review headlines via getMarketReviews.
//
// E2E: confirm the response container and item field names; adjust extractNews.
func (c *Client) News(ctx context.Context, n int) ([]model.NewsItem, error) {
	if n <= 0 {
		n = 9
	}
	raw, err := c.withSession(ctx, "getMarketReviews", reviewsParams{
		Category: []string{"any"},
		Author:   []string{"any"},
		Page:     reviewsPage{Skip: 0, Take: n},
	})
	if err != nil {
		return nil, err
	}
	return extractNews(raw, n)
}

// Quotes reads a snapshot for each symbol via getSecurityInfo. Symbols are
// fetched one at a time, each on its own deadline — the smaller of
// perQuoteTimeout and a fair share of the time the caller has left — so a
// stalled ticker can neither eat the whole budget nor starve the symbols queued
// after it. The batch starts from a different symbol on every call, so a symbol
// at the end of the list is not the one that always runs out of time. Symbols
// that fail are omitted (the caller keeps their last known value); the call
// fails only when nothing resolves.
func (c *Client) Quotes(ctx context.Context, symbols []string) (map[string]model.Instrument, error) {
	syms := make([]string, 0, len(symbols))
	for _, s := range symbols {
		if s = strings.TrimSpace(s); s != "" {
			syms = append(syms, s)
		}
	}
	if len(syms) == 0 {
		return nil, errors.New("no quote symbols configured")
	}

	var (
		out     = make(map[string]model.Instrument, len(syms))
		missing []string
		lastErr error
	)
	start := int(c.quoteRound.Add(1)-1) % len(syms)
	for i := range syms {
		sym := syms[(start+i)%len(syms)]
		if err := ctx.Err(); err != nil {
			missing = append(missing, sym)
			lastErr = err
			continue
		}
		inst, err := c.quote(ctx, sym, quoteBudget(ctx, len(syms)-i))
		if err != nil {
			c.log.Debug("quote fetch failed", "symbol", sym, "err", err)
			missing = append(missing, sym)
			lastErr = err
			continue
		}
		out[sym] = inst
	}

	if len(out) == 0 {
		return nil, fmt.Errorf("no quotes resolved for %v: %w", syms, lastErr)
	}
	if len(missing) > 0 {
		c.log.Info("partial quote batch", "resolved", len(out), "missing", missing, "lastErr", lastErr)
	}
	return out, nil
}

// quoteBudget is the deadline for the next of remaining symbols: at most
// perQuoteTimeout, and no more than an equal share of the caller's time left.
func quoteBudget(ctx context.Context, remaining int) time.Duration {
	budget := perQuoteTimeout
	if dl, ok := ctx.Deadline(); ok && remaining > 0 {
		if share := time.Until(dl) / time.Duration(remaining); share < budget {
			budget = share
		}
	}
	return budget
}

func (c *Client) quote(ctx context.Context, sym string, budget time.Duration) (model.Instrument, error) {
	qctx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	raw, err := c.withSession(qctx, "getSecurityInfo", quoteParams{Ticker: sym, Sup: false})
	if err != nil {
		return model.Instrument{}, err
	}
	return parseQuote(sym, raw)
}

// sensitiveKeys are response fields masked in debug body logs whatever their
// type: credentials, session ids and personal identifiers. Keys are compared
// after normaliseKey, so accountId, account_id and Account-ID all match.
var sensitiveKeys = map[string]bool{
	"sid": true, "session": true, "sessionid": true, "token": true, "accesstoken": true,
	"refreshtoken": true, "password": true, "passwd": true, "login": true, "email": true,
	"phone": true, "userid": true, "requesteduserid": true, "clientid": true, "account": true,
	"accountid": true, "fio": true, "firstname": true, "lastname": true, "namefull": true,
	"secret": true, "apikey": true,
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
