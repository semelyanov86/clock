package freedom

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
)

const (
	testPublicKey  = "PUBLIC-KEY-MARKER"
	testPrivateKey = "PRIVATE-KEY-MARKER"
)

// gatewayReq is one request as the fake gateway saw it.
type gatewayReq struct {
	Method, Path, ContentType string
	PublicKey, Timestamp, Sig string
	Cookie, UserAgent         string
	Body                      string
	RequestURI                string      // path and query as sent
	Header                    http.Header // every header as received
}

// gateway is a fake Tradernet API v3: it records every request and answers
// through handle, which gets the command name (the last path segment).
type gateway struct {
	mu   sync.Mutex
	reqs []gatewayReq
}

func newGateway(t *testing.T, handle func(w http.ResponseWriter, cmd string, req gatewayReq)) (*gateway, *httptest.Server) {
	t.Helper()
	g := &gateway{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			t.Errorf("read request: %v", err)
			return
		}
		req := gatewayReq{
			Method: r.Method, Path: r.URL.Path, ContentType: r.Header.Get("Content-Type"),
			PublicKey: r.Header.Get("X-NtApi-PublicKey"), Timestamp: r.Header.Get("X-NtApi-Timestamp"),
			Sig: r.Header.Get("X-NtApi-Sig"), Cookie: r.Header.Get("Cookie"),
			UserAgent: r.Header.Get("User-Agent"), Body: string(body),
			RequestURI: r.RequestURI, Header: r.Header.Clone(),
		}
		g.mu.Lock()
		g.reqs = append(g.reqs, req)
		g.mu.Unlock()
		handle(w, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:], req)
	}))
	t.Cleanup(srv.Close)
	return g, srv
}

func (g *gateway) requests() []gatewayReq {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.reqs)
}

// answer writes a fixed body for every command.
func answer(body string) func(http.ResponseWriter, string, gatewayReq) {
	return func(w http.ResponseWriter, _ string, _ gatewayReq) { _, _ = io.WriteString(w, body) }
}

func newTestClient(t *testing.T, url string, opts ...Option) *Client {
	t.Helper()
	opts = append([]Option{WithAPIURL(url + "/api"), WithTimeout(5 * time.Second),
		WithLogger(slog.New(slog.DiscardHandler))}, opts...)
	c, err := New(testPublicKey, testPrivateKey, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// expectedSig recomputes the signature independently of Client.sign.
func expectedSig(body, ts string) string {
	mac := hmac.New(sha256.New, []byte(testPrivateKey))
	mac.Write([]byte(body + ts))
	return hex.EncodeToString(mac.Sum(nil))
}

func TestNewRequiresBothKeys(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, pub, priv string }{
		{"both empty", "", ""},
		{"no private", "pub", ""},
		{"no public", "", "priv"},
		{"blank private", "pub", "   "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := New(tt.pub, tt.priv); !errors.Is(err, ErrMissingKeys) {
				t.Errorf("err = %v, want ErrMissingKeys", err)
			}
		})
	}
}

// TestSignMatchesReferenceVector pins the signature to values computed with
// the official SDK's algorithm (Python hmac, sha256, hexdigest) over the JSON
// body followed by the timestamp.
func TestSignMatchesReferenceVector(t *testing.T) {
	t.Parallel()
	c, err := New("pub", "test-private-key")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ body, ts, want string }{
		{`{"tickers":["XEON.EU","EUR/RUR"]}`, "1766340000", "b72196d2ea06ba1a09269ecc59e2517c590476310e96eccff108e01f7dc6c61c"},
		{`{}`, "1766340000", "a61d2a1d78b6070292d4c3af5ef3995df0fa37e45f9b34f8bea70fa21774441d"},
	} {
		if got := c.sign([]byte(tt.body), tt.ts); got != tt.want {
			t.Errorf("sign(%s, %s) = %s, want %s", tt.body, tt.ts, got, tt.want)
		}
	}
}

// TestRequestsAreSignedAPIv3 checks the wire format of every command: a POST to
// <gateway>/<command> with the parameters as a JSON body and the three
// X-NtApi headers — no form field, cookie, login or session id, and the private
// key never on the wire.
func TestRequestsAreSignedAPIv3(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, cmd, body, reply string
		call                   func(*Client) error
	}{
		{
			name: "portfolio", cmd: "getUserPositions", body: `{}`,
			reply: `{"net_assets":{"currency":"EUR","net_assets":10},"pos":[],"acc":[]}`,
			call:  func(c *Client) error { _, err := c.Portfolio(t.Context()); return err },
		},
		{
			name: "news", cmd: "getMarketReviews",
			body:  `{"category":["any"],"author":["any"],"page":{"skip":0,"take":2}}`,
			reply: `{"list":[{"title":"a"}]}`,
			call:  func(c *Client) error { _, err := c.News(t.Context(), 2); return err },
		},
		{
			name: "news default count", cmd: "getMarketReviews",
			body:  `{"category":["any"],"author":["any"],"page":{"skip":0,"take":9}}`,
			reply: `{"list":[]}`,
			call:  func(c *Client) error { _, err := c.News(t.Context(), 0); return err },
		},
		{
			name: "quotes", cmd: "getStockQuotesJson", body: `{"tickers":["XEON.EU","EUR/RUR"]}`,
			reply: `{"result":{"q":[{"c":"XEON.EU","ltp":1}]}}`,
			call: func(c *Client) error {
				_, err := c.Quotes(t.Context(), []string{" XEON.EU", "EUR/RUR", "xeon.eu", ""})
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g, srv := newGateway(t, answer(tt.reply))
			now := time.Unix(1766340000, 0)
			c := newTestClient(t, srv.URL)
			c.now = func() time.Time { return now }
			if err := tt.call(c); err != nil {
				t.Fatalf("call: %v", err)
			}
			reqs := g.requests()
			if len(reqs) != 1 {
				t.Fatalf("requests = %d, want 1", len(reqs))
			}
			r := reqs[0]
			if r.Method != http.MethodPost || r.Path != "/api/"+tt.cmd || r.ContentType != "application/json" {
				t.Errorf("request = %s %s (%s)", r.Method, r.Path, r.ContentType)
			}
			if r.Body != tt.body {
				t.Errorf("body = %s, want %s", r.Body, tt.body)
			}
			if r.PublicKey != testPublicKey || r.Timestamp != "1766340000" || r.Sig != expectedSig(r.Body, r.Timestamp) {
				t.Errorf("auth headers = %q %q %q", r.PublicKey, r.Timestamp, r.Sig)
			}
			if r.Cookie != "" || r.UserAgent != userAgent {
				t.Errorf("cookie = %q, user agent = %q", r.Cookie, r.UserAgent)
			}
			wire := []string{r.RequestURI, r.Body}
			for name, values := range r.Header {
				wire = append(wire, name)
				wire = append(wire, values...)
			}
			if strings.Contains(strings.Join(wire, "\n"), testPrivateKey) {
				t.Error("private key sent on the wire")
			}
		})
	}
}

// TestEveryRequestIsSignedAfresh: the gateway rejects a timestamp a couple of
// minutes old, so each request carries the current time and its own signature.
func TestEveryRequestIsSignedAfresh(t *testing.T) {
	t.Parallel()
	g, srv := newGateway(t, answer(`{"list":[]}`))
	var tick atomic.Int64
	tick.Store(1766340000)
	c := newTestClient(t, srv.URL)
	c.now = func() time.Time { return time.Unix(tick.Add(90), 0) }
	for range 2 {
		if _, err := c.News(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
	}
	reqs := g.requests()
	if len(reqs) != 2 || reqs[0].Timestamp == reqs[1].Timestamp || reqs[0].Sig == reqs[1].Sig {
		t.Fatalf("requests = %+v, want two distinct timestamps and signatures", reqs)
	}
	for _, r := range reqs {
		if r.Sig != expectedSig(r.Body, r.Timestamp) {
			t.Errorf("signature %s does not match timestamp %s", r.Sig, r.Timestamp)
		}
	}
}

// TestGatewayRejectionsAreReported: auth failures (verified live: 403 for a
// bad signature, 406 for an outdated timestamp) are HTTP errors carrying the
// gateway's reason when it is plain words, and they are not retried.
func TestGatewayRejectionsAreReported(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, body, want string
		status           int
	}{
		{"bad signature", `{"error":"Invalid signature provided","code":null}`, "Invalid signature provided", http.StatusForbidden},
		{"outdated", `{"error":"Request is outdated","code":null}`, "Request is outdated", http.StatusNotAcceptable},
		{"unauthorized", `{"error":"Authorization error","code":null}`, "Authorization error", http.StatusUnauthorized},
		{"identifier withheld", `{"error":"key PUB-123 blocked"}`, "[message withheld]", http.StatusForbidden},
		{"not json", `<html>blocked</html>`, "", http.StatusForbidden},
		{"oversized", strings.Repeat(" ", maxResponseBytes+1), "", http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g, srv := newGateway(t, func(w http.ResponseWriter, _ string, _ gatewayReq) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.body)
			})
			c := newTestClient(t, srv.URL)
			_, err := c.Portfolio(t.Context())
			var he *HTTPError
			if !errors.As(err, &he) || he.Status != tt.status || he.Message != tt.want || he.Cmd != cmdPositions {
				t.Fatalf("err = %#v, want HTTPError %d %q", err, tt.status, tt.want)
			}
			wantText := fmt.Sprintf("getUserPositions: http %d", tt.status)
			if tt.want != "" {
				wantText += ": " + tt.want
			}
			if err.Error() != wantText {
				t.Errorf("err text = %q, want %q", err.Error(), wantText)
			}
			if n := len(g.requests()); n != 1 {
				t.Errorf("requests = %d, want 1 (no retry)", n)
			}
		})
	}
}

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
	_, err := c.Portfolio(t.Context())
	var he *HTTPError
	if !errors.As(err, &he) || he.Status != http.StatusTemporaryRedirect {
		t.Fatalf("err = %v, want HTTPError 307", err)
	}
	if leaked.Load() != 0 {
		t.Error("signed request followed the redirect")
	}
}

func TestOversizedResponseIsRejected(t *testing.T) {
	t.Parallel()
	_, srv := newGateway(t, answer(strings.Repeat(" ", maxResponseBytes+1)))
	c := newTestClient(t, srv.URL)
	if _, err := c.Portfolio(t.Context()); !errors.Is(err, hardening.ErrBodyTooLarge) {
		t.Fatalf("err = %v, want ErrBodyTooLarge", err)
	}
}

// TestErrorsDoNotCarryTheGatewayURL pins the review's R09 finding: a transport
// failure is reported without the endpoint URL and its query.
func TestErrorsDoNotCarryTheGatewayURL(t *testing.T) {
	t.Parallel()
	c, err := New(testPublicKey, testPrivateKey, WithAPIURL("http://127.0.0.1:1/api?key=URL-MARKER"),
		WithTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Portfolio(t.Context())
	if err == nil {
		t.Fatal("request against a closed port succeeded")
	}
	// The dialled host:port may appear (it helps diagnose the tunnel); the
	// URL's path and query must not.
	if strings.Contains(err.Error(), "URL-MARKER") || strings.Contains(err.Error(), "/api") {
		t.Errorf("error carries the URL: %v", err)
	}
}

// TestBodyLoggingRedactsSecrets pins D33: even with body logging on,
// credentials, ids and personal data are masked, and the key pair never
// reaches the log.
func TestBodyLoggingRedactsSecrets(t *testing.T) {
	t.Parallel()
	_, srv := newGateway(t, answer(`{"list":[{"title":"t"}],"key":"LOGIN-MARKER","Sid":"CASE-SID-MARKER",`+
		`"nested":{"email":"MAIL-MARKER","PHONE":"PHONE-MARKER"},"rows":[{"token":"TOKEN-MARKER","acc_pos_id":424242}]}`))
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := newTestClient(t, srv.URL, WithLogger(log), WithBodyLogging(true))
	if _, err := c.News(t.Context(), 1); err != nil {
		t.Fatalf("News: %v", err)
	}
	out := buf.String()
	for _, secret := range []string{testPublicKey, testPrivateKey, "LOGIN-MARKER", "CASE-SID-MARKER", "MAIL-MARKER", "PHONE-MARKER", "TOKEN-MARKER", "424242"} {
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

// TestBodyLoggingOffWritesNoBody: with FREEDOM_LOG_BODIES off nothing of the
// answer reaches the log, including on failures.
func TestBodyLoggingOffWritesNoBody(t *testing.T) {
	t.Parallel()
	_, srv := newGateway(t, answer(`{"error":"login=user@example.test SID=TEST_MARKER"}`))
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := newTestClient(t, srv.URL, WithLogger(log))
	_, err := c.News(t.Context(), 1)
	if err == nil {
		t.Fatal("News succeeded on an error answer")
	}
	for _, marker := range []string{"user@example.test", "TEST_MARKER", testPrivateKey} {
		if strings.Contains(buf.String(), marker) || strings.Contains(err.Error(), marker) {
			t.Errorf("marker %q leaked: log=%q err=%v", marker, buf.String(), err)
		}
	}
}

// TestQuotesBatch covers the single getStockQuotesJson round: symbols are
// matched case-insensitively, unknown or unpriced ones are reported missing
// while the rest are returned, and an answer that resolves nothing is an error
// so the caller keeps its last values.
func TestQuotesBatch(t *testing.T) {
	t.Parallel()
	symbols := []string{"XEON.EU", "EUR/RUR", "BRNT.EU", "4GLD.EU"}
	tests := []struct {
		name, reply string
		want        []string // resolved symbols, sorted
		wantErr     string
	}{
		{
			name: "all resolved, case-insensitive",
			reply: `{"result":{"q":[{"c":"xeon.eu","ltp":160.5,"pcp":0.1,"x_curr":"EUR"},` +
				`{"c":"EUR/RUR","ltp":89.6,"pcp":0.59,"x_curr":"RUR"},{"c":"BRNT.EU","ltp":88.5},{"c":"4GLD.EU","ltp":109.8}]}}`,
			want: []string{"4GLD.EU", "BRNT.EU", "EUR/RUR", "XEON.EU"},
		},
		{
			name: "unknown dropped, unpriced and erroring skipped",
			reply: `{"result":{"q":[{"c":"XEON.EU","ltp":160.5},{"c":"BRNT.EU"},` +
				`{"c":"4GLD.EU","ltp":1,"error":"Unknown"},{"c":"OTHER.US","ltp":5},"junk"]}}`,
			want: []string{"XEON.EU"},
		},
		{name: "empty list after a restart", reply: `{"result":{"q":[]}}`, wantErr: "no quotes resolved"},
		{name: "nothing priced", reply: `{"result":{"q":[{"c":"XEON.EU","ltp":0}]}}`, wantErr: "no valid last price"},
		{name: "api error", reply: `{"error":"Bad request","code":3}`, wantErr: "Bad request"},
		{name: "not json", reply: `<html>`, wantErr: "decode getStockQuotesJson"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, srv := newGateway(t, answer(tt.reply))
			var buf bytes.Buffer
			c := newTestClient(t, srv.URL, WithLogger(slog.New(slog.NewTextHandler(&buf, nil))))
			got, err := c.Quotes(t.Context(), symbols)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Quotes: %v", err)
			}
			var keys []string
			for k, inst := range got {
				keys = append(keys, k)
				if inst.Symbol != k || inst.Last <= 0 {
					t.Errorf("quote %s = %+v", k, inst)
				}
			}
			slices.Sort(keys)
			if !slices.Equal(keys, tt.want) {
				t.Errorf("resolved = %v, want %v", keys, tt.want)
			}
			if partial := strings.Contains(buf.String(), "partial quote batch"); partial != (len(tt.want) < len(symbols)) {
				t.Errorf("partial-batch log = %v:\n%s", partial, buf.String())
			}
		})
	}
}

func TestQuotesWithoutSymbols(t *testing.T) {
	t.Parallel()
	g, srv := newGateway(t, answer(`{}`))
	c := newTestClient(t, srv.URL)
	if _, err := c.Quotes(t.Context(), []string{" ", ""}); err == nil {
		t.Fatal("Quotes without symbols succeeded")
	}
	if n := len(g.requests()); n != 0 {
		t.Errorf("requests = %d, want 0", n)
	}
}

func TestQuotesCancelledContext(t *testing.T) {
	t.Parallel()
	_, srv := newGateway(t, answer(`{"result":{"q":[{"c":"X","ltp":1}]}}`))
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.Quotes(ctx, []string{"X"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// TestInFlightDeadlineEndsTheRequest: a gateway that never answers is cut off
// by the caller's deadline, and the error says so.
func TestInFlightDeadlineEndsTheRequest(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	_, srv := newGateway(t, func(w http.ResponseWriter, _ string, _ gatewayReq) {
		<-release
	})
	t.Cleanup(func() { close(release) }) // runs before srv.Close, which waits for the handler
	c := newTestClient(t, srv.URL)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := c.Portfolio(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

// TestGatewayURLJoining: the command is joined onto the gateway's path whether
// or not it ends in a slash, and a query on the gateway URL is kept.
func TestGatewayURLJoining(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ suffix, wantURI string }{
		{"/api", "/api/getUserPositions"},
		{"/api/", "/api/getUserPositions"},
		{"/api?lang=en", "/api/getUserPositions?lang=en"},
		{"/api#frag", "/api/getUserPositions"},
	} {
		t.Run(tt.suffix, func(t *testing.T) {
			t.Parallel()
			g, srv := newGateway(t, answer(`{"net_assets":{"currency":"EUR","net_assets":1},"pos":[],"acc":[]}`))
			c, err := New(testPublicKey, testPrivateKey, WithAPIURL(srv.URL+tt.suffix))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := c.Portfolio(t.Context()); err != nil {
				t.Fatalf("Portfolio: %v", err)
			}
			if got := g.requests()[0].RequestURI; got != tt.wantURI {
				t.Errorf("request URI = %q, want %q", got, tt.wantURI)
			}
		})
	}
}

func TestNewRejectsAnUnusableURLWithoutEchoingIt(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"relative/api?token=URL-MARKER", "http://%zz/api?token=URL-MARKER"} {
		_, err := New(testPublicKey, testPrivateKey, WithAPIURL(u))
		if err == nil || strings.Contains(err.Error(), "URL-MARKER") {
			t.Errorf("New(%q) err = %v, want an error without the URL", u, err)
		}
	}
}

// TestSharedOptionIsRaceFree: an option value may be applied by concurrent
// constructors (run with -race).
func TestSharedOptionIsRaceFree(t *testing.T) {
	t.Parallel()
	opt := WithAPIURL("  https://example.test/api  ")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			c, err := New(testPublicKey, testPrivateKey, opt)
			if err != nil || c.gateway.Host != "example.test" {
				t.Errorf("New = %v, %v", c, err)
			}
		})
	}
	wg.Wait()
}

// TestCaseVariantSymbolsShareOneQuote: a ticker configured in two spellings is
// requested once and answered under both, so neither card stays empty.
func TestCaseVariantSymbolsShareOneQuote(t *testing.T) {
	t.Parallel()
	g, srv := newGateway(t, answer(`{"result":{"q":[{"c":"XEON.EU","ltp":151.2,"pcp":0.03}]}}`))
	c := newTestClient(t, srv.URL)
	got, err := c.Quotes(t.Context(), []string{"XEON.EU", "xeon.eu", "XEON.EU"})
	if err != nil {
		t.Fatalf("Quotes: %v", err)
	}
	if body := g.requests()[0].Body; body != `{"tickers":["XEON.EU"]}` {
		t.Errorf("request body = %s, want one ticker", body)
	}
	for _, sym := range []string{"XEON.EU", "xeon.eu"} {
		if inst, ok := got[sym]; !ok || inst.Symbol != sym || inst.Last != 151.2 {
			t.Errorf("quote %q = %+v, %v", sym, inst, ok)
		}
	}
}

// TestFailureBodiesNeverPublishData: an HTTP 200 answer that reports a failure
// — an error text at the top level or in result, or success:false — is an
// error even when it also carries data, so the app keeps its last good values.
func TestFailureBodiesNeverPublishData(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, reply string
		call        func(*Client) error
		wantCode    int
	}{
		{"news success false", `{"success":false,"list":[]}`, newsCall, 0},
		{"portfolio success false", `{"success":false,"net_assets":{"net_assets":0,"currency":"EUR"},"pos":[],"acc":[]}`, portfolioCall, 0},
		{"portfolio error with code", `{"error":"Server busy","code":3,"net_assets":{"net_assets":0,"currency":"EUR"}}`, portfolioCall, 3},
		{"quotes error in result", `{"result":{"error":"Unavailable","q":[{"c":"X","ltp":5}]}}`, quotesCall, 0},
		{"quotes errMsg in result", `{"result":{"errMsg":"Unavailable","code":"7","q":[{"c":"X","ltp":5}]}}`, quotesCall, 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, srv := newGateway(t, answer(tt.reply))
			err := tt.call(newTestClient(t, srv.URL))
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Code != tt.wantCode {
				t.Fatalf("err = %v, want APIError code %d", err, tt.wantCode)
			}
		})
	}

	// Non-failures: an explicit success, and a result that is a list.
	for name, tc := range map[string]struct {
		reply string
		call  func(*Client) error
	}{
		"success true":   {`{"success":true,"list":[{"title":"a"}]}`, newsCall},
		"result is list": {`{"result":[{"title":"a"}]}`, newsCall},
	} {
		_, srv := newGateway(t, answer(tc.reply))
		if err := tc.call(newTestClient(t, srv.URL)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func newsCall(c *Client) error { _, err := c.News(context.Background(), 1); return err }

func portfolioCall(c *Client) error { _, err := c.Portfolio(context.Background()); return err }

func quotesCall(c *Client) error { _, err := c.Quotes(context.Background(), []string{"X"}); return err }

// TestErrorsNeverCarryTheKeys: should the gateway echo a key in an error, the
// key is removed from the error text, which still unwraps to its type.
func TestErrorsNeverCarryTheKeys(t *testing.T) {
	t.Parallel()
	echo := "Key " + testPublicKey + " or " + testPrivateKey + " blocked"
	tests := []struct {
		name   string
		status int
		reply  string
		call   func(*Client) error
		as     any
	}{
		{"http error", http.StatusForbidden, `{"error":"` + echo + `"}`, portfolioCall, new(*HTTPError)},
		{"body error", http.StatusOK, `{"error":"` + echo + `"}`, newsCall, new(*APIError)},
		{"quote error", http.StatusOK, `{"result":{"q":[{"c":"X","ltp":5,"error":"` + echo + `"}]}}`, quotesCall, new(*APIError)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, srv := newGateway(t, func(w http.ResponseWriter, _ string, _ gatewayReq) {
				w.WriteHeader(tt.status)
				_, _ = io.WriteString(w, tt.reply)
			})
			err := tt.call(newTestClient(t, srv.URL))
			if err == nil {
				t.Fatal("call succeeded")
			}
			if strings.Contains(err.Error(), testPublicKey) || strings.Contains(err.Error(), testPrivateKey) {
				t.Errorf("error carries a key: %v", err)
			}
			if !strings.Contains(err.Error(), "[redacted]") || !errors.As(err, tt.as) {
				t.Errorf("err = %v (%T), want the redacted text and an unwrappable %T", err, err, tt.as)
			}
		})
	}
}
