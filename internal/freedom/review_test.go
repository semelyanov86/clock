package freedom

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestRatesDoNotDependOnPositionOrder pins the review's D10 finding: a
// currency missing from money_detailed must not borrow a per-row currval, whose
// value differs between rows, so permuting the positions cannot move the total.
func TestRatesDoNotDependOnPositionOrder(t *testing.T) {
	t.Parallel()
	posA := `{"i":"A.US","q":1,"market_value":100,"open_bal":90,"profit_close":10,"curr":"USD","currval":70}`
	posB := `{"i":"B.US","q":1,"market_value":100,"open_bal":90,"profit_close":10,"curr":"USD","currval":90}`
	build := func(first, second string) string {
		return `{"net_assets":{"currency":"USD","net_assets":200},"money_detailed":{"EUR":{"rate":100}},` +
			`"pos":[` + first + `,` + second + `],"acc":[{"curr":"USD","s":0,"currval":80}]}`
	}
	for _, raw := range []string{build(posA, posB), build(posB, posA)} {
		p, err := parseUserPositions(json.RawMessage(raw))
		if err != nil {
			t.Fatalf("parseUserPositions: %v", err)
		}
		// No canonical USD rate: the broker's USD figure stays in dollars.
		if p.TotalCurrency != "$" || p.TotalValue != 200 {
			t.Errorf("total = %v %q, want 200 $ in either order", p.TotalValue, p.TotalCurrency)
		}
	}
}

// TestTotalKeepsItsOwnCurrency pins the review's D11 finding: an amount is never
// paired with the currency of another block.
func TestTotalKeepsItsOwnCurrency(t *testing.T) {
	t.Parallel()
	rates := `"money_detailed":{"EUR":{"rate":100},"USD":{"rate":80}}`
	tests := []struct {
		name      string
		raw       string
		wantErr   bool
		wantTotal float64
		wantCur   string
	}{
		{
			name: "net_assets without currency falls back to the complete totals block",
			raw: `{"net_assets":{"net_assets":1000},"totals":{"currency":"EUR","total_trade_positions":500},` +
				rates + `,"pos":[]}`,
			wantTotal: 500, wantCur: "€",
		},
		{
			name: "net_assets without currency and totals without amount is an error",
			raw: `{"net_assets":{"net_assets":1000},"totals":{"currency":"USD"},` +
				rates + `,"pos":[]}`,
			wantErr: true,
		},
		{
			name: "malformed net_assets falls back to totals",
			raw: `{"net_assets":{"currency":"USD","net_assets":"n/a"},"totals":{"currency":"USD","total_trade_positions":800},` +
				rates + `,"pos":[]}`,
			wantTotal: 640, wantCur: "€",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := parseUserPositions(json.RawMessage(tt.raw))
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %+v", p)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseUserPositions: %v", err)
			}
			if p.TotalCurrency != tt.wantCur || math.Abs(p.TotalValue-tt.wantTotal) > 0.01 {
				t.Errorf("total = %v %q, want %v %q", p.TotalValue, p.TotalCurrency, tt.wantTotal, tt.wantCur)
			}
		})
	}
}

// TestHandSumCountsBonusSharesAndNeedsBothBlocks pins the review's D11
// follow-up: a hidden bonus share still counts towards the hand-summed total,
// and an answer that lost its cash or positions block is not summed at all.
func TestHandSumCountsBonusSharesAndNeedsBothBlocks(t *testing.T) {
	t.Parallel()
	raw := `{"money_detailed":{"EUR":{"rate":100}},
		"pos":[{"i":"A.EU","q":1,"market_value":100,"open_bal":90,"profit_close":10,"curr":"EUR"},
		       {"i":"GIFT.EU","q":1,"market_value":50,"open_bal":0,"profit_close":50,"curr":"EUR"}],
		"acc":[{"curr":"EUR","s":5}]}`
	p, err := parseUserPositions(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("parseUserPositions: %v", err)
	}
	if p.TotalValue != 155 || len(p.Positions) != 1 {
		t.Errorf("total = %v with %d cards, want 155 with the bonus card hidden", p.TotalValue, len(p.Positions))
	}

	for name, raw := range map[string]string{
		"only bonus shares, no cash block": `{"money_detailed":{"EUR":{"rate":100}},"pos":[{"i":"GIFT.EU","q":1,"market_value":50,"open_bal":0,"profit_close":50,"curr":"EUR"}]}`,
		"cash only, no positions block":    `{"money_detailed":{"EUR":{"rate":100}},"acc":[{"curr":"EUR","s":5}]}`,
	} {
		if p, err := parseUserPositions(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: want an error, got total %v", name, p.TotalValue)
		}
	}
}

// TestAPIErrorsWithholdIdentifiers pins the review's D33 finding: a broker
// message that could carry a login, a session id or an account number never
// reaches the error text.
func TestAPIErrorsWithholdIdentifiers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, msg, want string
	}{
		{"plain words are kept", "User is not found", "User is not found"},
		{"login withheld", "login=user@example.test is blocked", "[message withheld]"},
		{"session id withheld", "Session TEST_MARKER_SID expired", "[message withheld]"},
		{"account number withheld", "Account 4242 locked", "[message withheld]"},
		{"overlong withheld", strings.Repeat("a", maxMessageRunes+1), "[message withheld]"},
		{"empty", "  ", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := safeMessage(tt.msg); got != tt.want {
				t.Errorf("safeMessage(%q) = %q, want %q", tt.msg, got, tt.want)
			}
		})
	}

	_, err := parseAuth(json.RawMessage(`{"error":"login=user@example.test SID=TEST_MARKER","code":7}`))
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != 7 {
		t.Fatalf("err = %v, want APIError 7", err)
	}
	for _, marker := range []string{"user@example.test", "TEST_MARKER"} {
		if strings.Contains(err.Error(), marker) {
			t.Errorf("error %q leaks %q", err, marker)
		}
	}
	if got := (&APIError{}).Error(); got != "api error" {
		t.Errorf("empty APIError = %q", got)
	}
	if got := (&APIError{Message: "Bad json"}).Error(); got != "api error: Bad json" {
		t.Errorf("message-only APIError = %q", got)
	}
}

// TestBodyLogMasksFreeTextAndIdentifierVariants pins the review's D33 finding
// for FREEDOM_LOG_BODIES: identifier keys in any spelling and free text are
// masked, while figures and tickers stay readable.
func TestBodyLogMasksFreeTextAndIdentifierVariants(t *testing.T) {
	t.Parallel()
	body := `{"accountId":"ACC-MARKER","account_id":"ACC2-MARKER","accessToken":"AT-MARKER",` +
		`"refresh_token":"RT-MARKER","session_id":"SESS-MARKER","x_session_hash":"HASH-MARKER",` +
		`"comment":"Dear FREE-TEXT-MARKER","pos":[{"i":"XEON.EU","q":3,"curr":"EUR","holder":"NAME-MARKER"}]}`
	got := redactBody([]byte(body))
	for _, marker := range []string{"ACC-MARKER", "ACC2-MARKER", "AT-MARKER", "RT-MARKER", "SESS-MARKER", "HASH-MARKER", "FREE-TEXT-MARKER", "NAME-MARKER"} {
		if strings.Contains(got, marker) {
			t.Errorf("redacted body leaks %q: %s", marker, got)
		}
	}
	for _, kept := range []string{"XEON.EU", `"q":3`, "EUR"} {
		if !strings.Contains(got, kept) {
			t.Errorf("redacted body lost %q: %s", kept, got)
		}
	}
}

// TestErrorsDoNotCarryTheGatewayURL pins the review's R09 finding: a transport
// failure is reported without the endpoint URL and its query.
func TestErrorsDoNotCarryTheGatewayURL(t *testing.T) {
	t.Parallel()
	c, err := New("u", "p", "", "http://127.0.0.1:1/api?key=URL-MARKER", time.Second, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	err = c.authorize(t.Context(), 0)
	if err == nil {
		t.Fatal("authorize against a closed port succeeded")
	}
	// The dialled host:port may appear (it helps diagnose the tunnel); the
	// URL's path and query must not.
	if strings.Contains(err.Error(), "URL-MARKER") || strings.Contains(err.Error(), "/api") {
		t.Errorf("error carries the URL: %v", err)
	}
}

// TestUnauthorizedWithBrokenBodyStillRelogs pins the review's D13 finding: a
// 401 is classified by its status even when its body cannot be read.
func TestUnauthorizedWithBrokenBodyStillRelogs(t *testing.T) {
	t.Parallel()
	var rejected bool
	g, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		switch {
		case req.Cmd == "authByLogin":
			loginOK(w, login)
		case !rejected:
			rejected = true
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, strings.Repeat(" ", maxResponseBytes+1))
		default:
			_, _ = io.WriteString(w, `{"reviews":[{"title":"ok"}]}`)
		}
	})
	c := newTestClient(t, srv.URL)
	news, err := c.News(t.Context(), 1)
	if err != nil || len(news) != 1 {
		t.Fatalf("News = %v, %v; want a re-login and the headline", news, err)
	}
	if n := g.logins.Load(); n != 2 {
		t.Errorf("logins = %d, want 2", n)
	}
}

// TestQuoteErrorInNestedBlockRejectsTheQuote pins the review's D17 finding.
func TestQuoteErrorInNestedBlockRejectsTheQuote(t *testing.T) {
	t.Parallel()
	for name, raw := range map[string]string{
		"top level": `{"error":"Unknown ticker","ltp":5}`,
		"in result": `{"result":{"error":"Unknown ticker","ltp":5}}`,
		"in info":   `{"info":{"errMsg":"Unknown ticker","ltp":5}}`,
	} {
		if inst, err := parseQuote("X", json.RawMessage(raw)); err == nil {
			t.Errorf("%s: want an error, got %+v", name, inst)
		}
	}
}

// TestMissingPercentIsNotAFlatDay pins the review's D16/D18 finding: when only
// the absolute change is reported the percentage is flagged missing, and when
// nothing is reported both are.
func TestMissingPercentIsNotAFlatDay(t *testing.T) {
	t.Parallel()
	inst, err := parseQuote("X", json.RawMessage(`{"ltp":10,"chg":0.4}`))
	if err != nil {
		t.Fatal(err)
	}
	if !inst.Delta.PctMissing || inst.Delta.AbsMissing || inst.Delta.Abs != 0.4 {
		t.Errorf("chg only: delta = %+v, want Abs 0.4 with the percentage missing", inst.Delta)
	}
	inst, err = parseQuote("X", json.RawMessage(`{"ltp":10}`))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Delta.Known() {
		t.Errorf("no change fields: delta = %+v, want unknown", inst.Delta)
	}
	inst, err = parseQuote("X", json.RawMessage(`{"ltp":10,"pcp":0}`))
	if err != nil {
		t.Fatal(err)
	}
	if inst.Delta.PctMissing || inst.Delta.Pct != 0 {
		t.Errorf("reported zero: delta = %+v, want a known 0 %%", inst.Delta)
	}
}

// TestBodyLoggingOffWritesNoBody: with FREEDOM_LOG_BODIES off nothing of the
// answer reaches the log, including on failures.
func TestBodyLoggingOffWritesNoBody(t *testing.T) {
	t.Parallel()
	_, srv := newScripted(t, func(w http.ResponseWriter, req gatewayReq, login int32) {
		if req.Cmd == "authByLogin" {
			loginOK(w, login)
			return
		}
		_, _ = io.WriteString(w, `{"error":"login=user@example.test SID=TEST_MARKER"}`)
	})
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, err := New("user@example.test", "pw", "", srv.URL, 5*time.Second, log)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.News(t.Context(), 1)
	if err == nil {
		t.Fatal("News succeeded on an error answer")
	}
	for _, marker := range []string{"user@example.test", "TEST_MARKER"} {
		if strings.Contains(buf.String(), marker) || strings.Contains(err.Error(), marker) {
			t.Errorf("marker %q leaked: log=%q err=%v", marker, buf.String(), err)
		}
	}
}
