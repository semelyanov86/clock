package freedom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
)

// quoteGateway serves a Tradernet-shaped gateway: authByLogin returns a session,
// getSecurityInfo answers from bodies keyed by ticker. A ticker with an empty
// body is answered with HTTP 500 to stand in for a failing symbol.
func quoteGateway(t *testing.T, bodies map[string]string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		form, err := url.ParseQuery(string(raw))
		if err != nil {
			t.Errorf("parse request: %v", err)
			return
		}

		var req struct {
			Cmd    string `json:"cmd"`
			Params struct {
				Ticker string `json:"ticker"`
			} `json:"params"`
		}
		if err := json.Unmarshal([]byte(form.Get("q")), &req); err != nil {
			t.Errorf("decode q: %v", err)
			return
		}

		if req.Cmd == "authByLogin" {
			_, _ = io.WriteString(w, `{"success":true,"logged":true,"SID":"sid-1","userId":42}`)
			return
		}
		body, ok := bodies[req.Params.Ticker]
		if !ok || body == "" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"error":"boom"}`)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newTestClient(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New("user@example.com", "pw", "", url, 5*time.Second,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// TestIPv4TransportRefusesIPv6 pins the IPv4-only dialer: Cloudflare rejects
// the deploy server's IPv6 address, so an IPv6 connection must never be made.
func TestIPv4TransportRefusesIPv6(t *testing.T) {
	t.Parallel()

	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	dial := ipv4Transport().DialContext
	conn, err := dial(t.Context(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial IPv4: %v", err)
	}
	_ = conn.Close()

	if conn, err := dial(t.Context(), "tcp", "[::1]:443"); err == nil {
		_ = conn.Close()
		t.Fatal("IPv6 address must not be dialled")
	}
}

func TestQuotesReturnsPartialBatch(t *testing.T) {
	t.Parallel()

	srv := quoteGateway(t, map[string]string{
		"XEON.EU": `{"c":"XEON.EU","short_name":"Xtrackers","ltp":149.92,"pcp":0.05,"x_curr":"EUR"}`,
		"BRNT.EU": "", // this one fails
		"EUR/RUR": `{"c":"EUR/RUR","name":"Euro","ltp":97.69,"pcp":0.59,"ClosePrice":80.1,"x_curr":"RUR"}`,
	})
	c := newTestClient(t, srv.URL)

	got, err := c.Quotes(t.Context(), []string{"XEON.EU", "BRNT.EU", "EUR/RUR"})
	if err != nil {
		t.Fatalf("Quotes: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("resolved %d quotes, want 2: %+v", len(got), got)
	}
	if _, ok := got["BRNT.EU"]; ok {
		t.Error("failing symbol should be absent, not fabricated")
	}
	if pct := got["EUR/RUR"].Delta.Pct; pct != 0.59 {
		t.Errorf("EUR/RUR pct = %v, want 0.59 (feed percent, not stale close)", pct)
	}
}

func TestQuotesAllFailingReportsCause(t *testing.T) {
	t.Parallel()

	srv := quoteGateway(t, map[string]string{})
	c := newTestClient(t, srv.URL)

	_, err := c.Quotes(t.Context(), []string{"XEON.EU", "BRNT.EU"})
	if err == nil {
		t.Fatal("want an error when nothing resolves")
	}
	if !strings.Contains(err.Error(), "http 500") {
		t.Errorf("error should carry the underlying cause, got: %v", err)
	}
}

// TestQuotesOneStallDoesNotStarveTheBatch pins the per-symbol deadline: a ticker
// that never answers must not consume the whole batch budget.
func TestQuotesOneStallDoesNotStarveTheBatch(t *testing.T) {
	t.Parallel()

	stall := make(chan struct{})
	t.Cleanup(func() { close(stall) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		body := string(raw)
		switch {
		case strings.Contains(body, "authByLogin"):
			_, _ = io.WriteString(w, `{"success":true,"logged":true,"SID":"sid-1","userId":42}`)
		case strings.Contains(body, "SLOW"):
			select {
			case <-stall:
			case <-r.Context().Done():
			}
		default:
			_, _ = io.WriteString(w, `{"c":"XEON.EU","short_name":"Xtrackers","ltp":149.92,"pcp":0.05,"x_curr":"EUR"}`)
		}
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL)
	c.httpc.Timeout = time.Second // stand in for perQuoteTimeout, keeping the test quick

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	got, err := c.Quotes(ctx, []string{"SLOW.EU", "XEON.EU"})
	if err != nil {
		t.Fatalf("Quotes: %v", err)
	}
	if _, ok := got["XEON.EU"]; !ok {
		t.Errorf("symbol after the stalled one should still resolve, got %+v", got)
	}
}

// gatewayReq is one decoded gateway request.
type gatewayReq struct {
	Cmd    string          `json:"cmd"`
	SID    string          `json:"SID"`
	Params json.RawMessage `json:"params"`
}

// scriptedGateway answers each request with handle(req) and records them.
type scriptedGateway struct {
	t      *testing.T
	mu     sync.Mutex
	reqs   []gatewayReq
	logins atomic.Int32
	handle func(w http.ResponseWriter, req gatewayReq, login int32)
}

func (g *scriptedGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		g.t.Errorf("read request: %v", err)
		return
	}
	form, err := url.ParseQuery(string(raw))
	if err != nil {
		g.t.Errorf("parse form: %v", err)
		return
	}
	var req gatewayReq
	if err := json.Unmarshal([]byte(form.Get("q")), &req); err != nil {
		g.t.Errorf("decode q: %v", err)
		return
	}
	g.mu.Lock()
	g.reqs = append(g.reqs, req)
	g.mu.Unlock()
	var n int32
	if req.Cmd == "authByLogin" {
		n = g.logins.Add(1)
	} else {
		n = g.logins.Load()
	}
	g.handle(w, req, n)
}

func (g *scriptedGateway) requests() []gatewayReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reqs)
}

func newScripted(t *testing.T, handle func(w http.ResponseWriter, req gatewayReq, login int32)) (*scriptedGateway, *httptest.Server) {
	t.Helper()
	g := &scriptedGateway{t: t, handle: handle}
	srv := httptest.NewServer(g)
	t.Cleanup(srv.Close)
	return g, srv
}

func loginOK(w http.ResponseWriter, login int32) {
	_, _ = fmt.Fprintf(w, `{"success":true,"logged":true,"SID":"sid-%d","userId":42}`, login)
}

const positionsBody = `{"net_assets":{"currency":"EUR","net_assets":1000},"money_detailed":{"EUR":{"rate":90}},
	"pos":[{"i":"XEON.EU","q":3,"market_value":450,"open_bal":440,"profit_close":10,"curr":"EUR"}]}`

func TestPortfolioReauthOnHTTP401(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		switch {
		case req.Cmd == "authByLogin":
			loginOK(w, login)
		case req.SID == "sid-1":
			w.WriteHeader(http.StatusUnauthorized) // the first session has expired
		default:
			_, _ = io.WriteString(w, positionsBody)
		}
	})
	c := newTestClient(t, srv.URL)
	p, err := c.Portfolio(t.Context())
	if err != nil {
		t.Fatalf("Portfolio: %v", err)
	}
	if p.TotalValue != 1000 || len(p.Positions) != 1 {
		t.Errorf("portfolio = %+v", p)
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2 (initial + one re-login after 401)", n)
	}
	var sawUserID bool
	for _, r := range g.requests() {
		if r.Cmd == "getUserPositions" && strings.Contains(string(r.Params), `"requestedUserId":42`) {
			sawUserID = true
		}
	}
	if !sawUserID {
		t.Error("getUserPositions was not scoped to the user id from the login")
	}
}

func TestRepeatedRejectionIsAnError(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			loginOK(w, login)
			return
		}
		_, _ = io.WriteString(w, `{"success":false,"logged":false}`)
	})
	c := newTestClient(t, srv.URL)
	_, err := c.Portfolio(t.Context())
	if !errors.Is(err, errSessionRejected) {
		t.Fatalf("err = %v, want errSessionRejected (the rejection body must not be parsed as data)", err)
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2 (no login loop)", n)
	}
}

func TestNonAuthHTTPErrorIsNotRetried(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			loginOK(w, login)
			return
		}
		w.WriteHeader(http.StatusForbidden) // Cloudflare, not the session
	})
	c := newTestClient(t, srv.URL)
	_, err := c.News(t.Context(), 3)
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusForbidden {
		t.Fatalf("err = %v, want HTTPError 403", err)
	}
	if n := g.logins.Load(); n != 1 {
		t.Errorf("logins = %d, want 1", n)
	}
}

func TestLoginFailureIsReportedAndRetriedAfterTheDelay(t *testing.T) {
	t.Parallel()
	var fail atomic.Bool
	fail.Store(true)
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			if fail.Load() {
				_, _ = io.WriteString(w, `{"error":"User is not found","code":7}`)
				return
			}
			loginOK(w, login)
			return
		}
		_, _ = io.WriteString(w, `{"reviews":[{"title":"Hello"}]}`)
	})
	c := newTestClient(t, srv.URL)
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }

	_, err := c.News(t.Context(), 3)
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 7 || apiErr.Message != "User is not found" {
		t.Fatalf("err = %v, want APIError 7 with the plain message", err)
	}
	fail.Store(false)

	// Within the delay the failure is reused: the same credentials are not sent again.
	if _, err := c.News(t.Context(), 3); !errors.As(err, &apiErr) {
		t.Fatalf("second call err = %v, want the remembered login error", err)
	}
	if n := g.logins.Load(); n != 1 {
		t.Fatalf("logins within the delay = %d, want 1", n)
	}

	now = now.Add(loginRetryDelay + time.Second)
	news, err := c.News(t.Context(), 3)
	if err != nil || len(news) != 1 {
		t.Fatalf("News after the delay = %v, %v", news, err)
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2", n)
	}
}

// TestFailedLoginIsSharedByWaitersAndTheQuoteBatch pins D14: a wrong password
// costs one authByLogin, not one per waiting request or per symbol.
func TestFailedLoginIsSharedByWaitersAndTheQuoteBatch(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, _ int32) {
		switch req.Cmd {
		case "authByLogin":
			time.Sleep(20 * time.Millisecond) // let the other callers queue up
			_, _ = io.WriteString(w, `{"error":"Wrong login or password","code":3}`)
		case "getSecurityInfo":
			_, _ = io.WriteString(w, `{"ltp":1}`)
		default:
			_, _ = io.WriteString(w, `{"reviews":[]}`)
		}
	})
	c := newTestClient(t, srv.URL)

	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			if _, err := c.News(t.Context(), 1); err == nil {
				t.Error("News succeeded with a failing login")
			}
		})
	}
	wg.Wait()
	if _, err := c.Quotes(t.Context(), []string{"A.EU", "B.EU", "C.EU", "D.EU"}); err == nil {
		t.Fatal("Quotes succeeded with a failing login")
	}
	if n := g.logins.Load(); n != 1 {
		t.Errorf("logins = %d, want 1 shared failure", n)
	}
}

// TestCancelledLoginIsNotShared: a caller whose own deadline ended the login
// does not lock the others out for loginRetryDelay.
func TestCancelledLoginIsNotShared(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" && login == 1 {
			time.Sleep(200 * time.Millisecond)
		}
		if req.Cmd == "authByLogin" {
			loginOK(w, login)
			return
		}
		_, _ = io.WriteString(w, `{"reviews":[{"title":"x"}]}`)
	})
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if _, err := c.News(ctx, 1); err == nil {
		t.Fatal("News succeeded past its deadline")
	}
	if _, err := c.News(t.Context(), 1); err != nil {
		t.Fatalf("News after a cancelled login = %v", err)
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2", n)
	}
}

// TestConcurrentRejectionsShareOneLogin pins D14: callers whose session expired
// together trigger one re-login, not one each.
func TestConcurrentRejectionsShareOneLogin(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		switch {
		case req.Cmd == "authByLogin":
			time.Sleep(20 * time.Millisecond) // widen the race window
			loginOK(w, login)
		case req.SID == "sid-1":
			_, _ = io.WriteString(w, `{"logged":false}`)
		default:
			_, _ = io.WriteString(w, `{"reviews":[{"title":"ok"}]}`)
		}
	})
	c := newTestClient(t, srv.URL)
	if err := c.authorize(t.Context(), 0); err != nil {
		t.Fatalf("initial login: %v", err)
	}

	const callers = 8
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Go(func() {
			_, err := c.News(t.Context(), 1)
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("News: %v", err)
		}
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2 (one shared re-login)", n)
	}
}

// TestLoginWaitHonoursContext pins D15: a caller queued behind a stuck login
// gives up when its own context ends.
func TestLoginWaitHonoursContext(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	_, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		<-release
		loginOK(w, login)
	})
	// Registered after newScripted so it runs first: srv.Close waits for the
	// blocked handler.
	t.Cleanup(func() { close(release) })
	c := newTestClient(t, srv.URL)

	go func() { _ = c.authorize(context.Background(), 0) }() // holds the login slot
	deadline := time.Now().Add(2 * time.Second)
	for len(c.authSem) == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := c.News(ctx, 1)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Errorf("waited %v for a stuck login, want ~50ms", waited)
	}
}

func TestViewOnlyModeFollowsOption(t *testing.T) {
	t.Parallel()
	for _, viewOnly := range []bool{true, false} {
		t.Run(strconv.FormatBool(viewOnly), func(t *testing.T) {
			t.Parallel()
			g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
				loginOK(w, login)
			})
			c, err := New("u", "p", "", srv.URL, 5*time.Second, slog.New(slog.DiscardHandler), WithViewOnly(viewOnly))
			if err != nil {
				t.Fatal(err)
			}
			if err := c.authorize(t.Context(), 0); err != nil {
				t.Fatal(err)
			}
			var p authParams
			if err := json.Unmarshal(g.requests()[0].Params, &p); err != nil {
				t.Fatal(err)
			}
			if p.ViewOnlyMode != viewOnly || p.RememberMe != 1 {
				t.Errorf("authByLogin params = %+v, want viewOnlyMode=%v", p, viewOnly)
			}
		})
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	t.Parallel()
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked.Add(1) }))
	t.Cleanup(other.Close)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	c := newTestClient(t, srv.URL)
	err := c.authorize(t.Context(), 0)
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want HTTPError 307", err)
	}
	if leaked.Load() != 0 {
		t.Error("credentials followed the redirect")
	}
}

func TestOversizedResponseIsRejected(t *testing.T) {
	t.Parallel()
	_, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		_, _ = io.WriteString(w, strings.Repeat(" ", maxResponseBytes+1))
	})
	c := newTestClient(t, srv.URL)
	if err := c.authorize(t.Context(), 0); !errors.Is(err, hardening.ErrBodyTooLarge) {
		t.Fatalf("err = %v, want ErrBodyTooLarge", err)
	}
}

// TestBodyLoggingRedactsSecrets pins D33: even with body logging on, the login
// answer is never written and credentials, ids and personal data are masked.
func TestBodyLoggingRedactsSecrets(t *testing.T) {
	t.Parallel()
	_, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			_, _ = io.WriteString(w, `{"success":true,"logged":true,"SID":"LOGIN-SID-MARKER","userId":424242,"login":"LOGIN-MARKER"}`)
			return
		}
		_, _ = io.WriteString(w, `{"reviews":[{"title":"t"}],"Sid":"CASE-SID-MARKER","nested":{"email":"MAIL-MARKER","PHONE":"PHONE-MARKER"},"list":[{"token":"TOKEN-MARKER"}]}`)
	})
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New("LOGIN-MARKER", "PASSWORD-MARKER", "", srv.URL, 5*time.Second, log, WithBodyLogging(true))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.News(t.Context(), 1); err != nil {
		t.Fatalf("News: %v", err)
	}
	out := buf.String()
	for _, secret := range []string{"LOGIN-SID-MARKER", "424242", "LOGIN-MARKER", "PASSWORD-MARKER", "CASE-SID-MARKER", "MAIL-MARKER", "PHONE-MARKER", "TOKEN-MARKER"} {
		if strings.Contains(out, secret) {
			t.Errorf("log contains %q:\n%s", secret, out)
		}
	}
	if !strings.Contains(out, "getMarketReviews") || !strings.Contains(out, "[redacted]") {
		t.Errorf("expected a redacted body trace, got:\n%s", out)
	}
}

func TestRedactBodyNonJSON(t *testing.T) {
	t.Parallel()
	if got := redactBody([]byte("SID=abc; secret")); strings.Contains(got, "abc") {
		t.Errorf("non-JSON body leaked: %q", got)
	}
	long := `{"title":"` + strings.Repeat("x", 2000) + `"}`
	if got := redactBody([]byte(long)); len(got) > maxLoggedBody+len("…") {
		t.Errorf("redacted body not truncated: %d bytes", len(got))
	}
}

// TestQuotesRotateAndShareTheBudget pins R03: the first symbol rotates between
// batches and each symbol's deadline is a fair share of the time left.
func TestQuotesRotateAndShareTheBudget(t *testing.T) {
	t.Parallel()
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			loginOK(w, login)
			return
		}
		_, _ = io.WriteString(w, `{"ltp":10,"pcp":1,"x_curr":"EUR"}`)
	})
	c := newTestClient(t, srv.URL)
	syms := []string{"A", "B", "C"}
	firsts := map[string]bool{}
	for range 3 {
		before := len(g.requests())
		got, err := c.Quotes(t.Context(), syms)
		if err != nil || len(got) != 3 {
			t.Fatalf("Quotes = %v, %v", got, err)
		}
		for _, r := range g.requests()[before:] {
			if r.Cmd == "getSecurityInfo" {
				var p quoteParams
				if err := json.Unmarshal(r.Params, &p); err != nil {
					t.Fatal(err)
				}
				firsts[p.Ticker] = true
				break
			}
		}
	}
	if len(firsts) != 3 {
		t.Errorf("batches started with %v, want every symbol once", firsts)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if b := quoteBudget(ctx, 3); b > time.Second+50*time.Millisecond || b < 900*time.Millisecond {
		t.Errorf("budget = %v, want ~1s (3s left / 3 symbols)", b)
	}
	if b := quoteBudget(t.Context(), 3); b != perQuoteTimeout {
		t.Errorf("budget without deadline = %v, want %v", b, perQuoteTimeout)
	}
	if _, err := c.Quotes(t.Context(), []string{" ", ""}); err == nil {
		t.Error("empty symbol list must be an error")
	}
}

func TestQuotesCancelledContext(t *testing.T) {
	t.Parallel()
	_, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) { loginOK(w, login) })
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Quotes(ctx, []string{"A", "B"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestUserIDParamMarshal(t *testing.T) {
	t.Parallel()
	for in, want := range map[userIDParam]string{"42": `42`, "abc": `"abc"`} {
		b, err := json.Marshal(in)
		if err != nil || string(b) != want {
			t.Errorf("Marshal(%q) = %s, %v; want %s", in, b, err, want)
		}
	}
	b, err := json.Marshal(positionsParams{})
	if err != nil || string(b) != `{}` {
		t.Errorf("empty positions params = %s, %v; want {}", b, err)
	}
}
