package firefly

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// accountsJSON has the shapes the API really sends: sums as strings with
// padded zeros, a ruble account, an account that was empty before.
const accountsJSON = `{"data":[
 {"attributes":{"name":"Giro","active":true,"account_role":"defaultAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"1200.50","balance_difference":"200.500000000000"}},
 {"attributes":{"name":"Sparkonto","active":true,"account_role":"savingAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"4500.00","balance_difference":"-500.000000000000"}},
 {"attributes":{"name":"Кошелёк","active":true,"account_role":"cashWalletAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":310.25,"balance_difference":0}},
 {"attributes":{"name":"Рублёвый","active":true,"account_role":"defaultAsset","currency_code":"RUB","primary_currency_code":"EUR","current_balance":"15000.00","balance_difference":"-5000"}},
 {"attributes":{"name":"Paypal","active":true,"account_role":"defaultAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"20.00","balance_difference":"-5"}},
 {"attributes":{"name":"Инвестиционный счёт","active":true,"account_role":"savingAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"9000.00","balance_difference":"5"}},
 {"attributes":{"name":"Closed","active":false,"account_role":"defaultAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"0","balance_difference":"0"}},
 {"attributes":{"name":"Tagesgeld","active":true,"account_role":"savingAsset","currency_code":"EUR","primary_currency_code":"EUR","current_balance":"1500.00","balance_difference":"1500.000000000000"}},
 {"attributes":{"name":"No change field","active":true,"account_role":null,"currency_code":"EUR","primary_currency_code":"EUR","current_balance":"1","balance_difference":null}}
]}`

const (
	summaryNow  = `{"balance-in-EUR":{"monetary_value":"900.500000000000"},"spent-in-EUR":{"monetary_value":"-2100.000000000000"},"earned-in-EUR":{"monetary_value":"3000.500000000000"},"net-worth-in-EUR":{"monetary_value":"20000.00"}}`
	summaryPrev = `{"balance-in-EUR":{"monetary_value":1100},"spent-in-EUR":{"monetary_value":-2000},"earned-in-EUR":{"monetary_value":3100}}`
)

// fakeServer answers by endpoint and start date, and records the queries.
func fakeServer(t *testing.T, answers map[string]string) (*httptest.Server, func() []string) {
	t.Helper()
	var (
		mu   sync.Mutex
		seen []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer secret-token" {
			t.Errorf("%s %s with Authorization %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		mu.Lock()
		seen = append(seen, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		if q := r.URL.Query(); strings.HasSuffix(r.URL.Path, "/accounts") && q.Get("start") >= q.Get("end") {
			http.Error(w, "start must be before end", http.StatusUnprocessableEntity)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/api/v1/") + " " + r.URL.Query().Get("start")
		body, ok := answers[key]
		if !ok {
			http.Error(w, "unexpected "+key, http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func at(date string) func() time.Time {
	return func() time.Time {
		v, err := time.Parse(time.RFC3339, date)
		if err != nil {
			panic(err)
		}
		return v
	}
}

func TestFetch(t *testing.T) {
	t.Parallel()
	srv, seen := fakeServer(t, map[string]string{
		"accounts 2026-12-01":      accountsJSON,
		"summary/basic 2026-12-01": summaryNow,
		"summary/basic 2026-11-01": summaryPrev,
	})
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	c := New(srv.URL+"/", "secret-token", 5*time.Second, WithLocation(berlin),
		WithExcludedAccounts([]string{" инвестиционный СЧЁТ", "PayPal"}))
	c.now = at("2026-12-21T23:30:00Z") // already the 22nd in Berlin

	f, err := c.Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if f.Currency != "€" || f.Balance != 900.5 || f.Earned != 3000.5 || f.Spent != 2100 || f.PrevSpent != 2000 {
		t.Errorf("sums = %+v", f)
	}
	if math.Abs(f.SpentDelta.Abs-100) > 1e-6 || math.Abs(f.SpentDelta.Pct-5) > 1e-3 || f.SpentDelta.Direction() != model.Up {
		t.Errorf("spent delta = %+v", f.SpentDelta)
	}
	if got := f.Prev.To.Format(dateLayout); got != "2026-11-22" {
		t.Errorf("compared with %s", got)
	}

	type row struct {
		name     string
		kind     model.AccountKind
		balance  float64
		currency string
		pct      float64
		pctKnown bool
		absKnown bool
	}
	want := []row{
		{"Giro", model.AccountBank, 1200.5, "€", 20.05, true, true},
		{"Sparkonto", model.AccountSavings, 4500, "€", -10, true, true},
		{"Кошелёк", model.AccountCash, 310.25, "€", 0, true, true},
		{"Рублёвый", model.AccountBank, 15000, "₽", -25, true, true},
		{"Tagesgeld", model.AccountSavings, 1500, "€", 0, false, true},
		{"No change field", model.AccountBank, 1, "€", 0, false, false},
	}
	if len(f.Accounts) != len(want) {
		t.Fatalf("accounts = %+v", f.Accounts)
	}
	for i, w := range want {
		a := f.Accounts[i]
		if a.Name != w.name || a.Kind != w.kind || a.Balance != w.balance || a.Currency != w.currency ||
			math.Abs(a.Delta.Pct-w.pct) > 1e-3 || a.Delta.PctMissing == w.pctKnown || a.Delta.AbsMissing == w.absKnown {
			t.Errorf("account %d = %+v, want %+v", i, a, w)
		}
	}

	queries := strings.Join(seen(), "\n")
	for _, q := range []string{
		"/api/v1/accounts?end=2026-12-31&limit=100&start=2026-12-01&type=asset",
		"/api/v1/summary/basic?end=2026-12-22&start=2026-12-01",
		"/api/v1/summary/basic?end=2026-11-22&start=2026-11-01",
	} {
		if !strings.Contains(queries, q) {
			t.Errorf("missing request %s in\n%s", q, queries)
		}
	}
}

// The accounts endpoint answers 422 when start and end are the same day, which
// is what the month so far looks like on the 1st; the summary accepts it.
func TestFetchOnFirstOfMonth(t *testing.T) {
	t.Parallel()
	srv, seen := fakeServer(t, map[string]string{
		"accounts 2027-01-01":      accountsJSON,
		"summary/basic 2027-01-01": summaryNow,
		"summary/basic 2026-12-01": summaryPrev,
	})
	c := New(srv.URL, "secret-token", 5*time.Second)
	c.now = at("2027-01-01T12:00:00Z")

	f, err := c.Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if got := f.Month.To.Format(dateLayout); got != "2027-01-01" {
		t.Errorf("month ends on %s, want today", got)
	}
	queries := strings.Join(seen(), "\n")
	for _, q := range []string{
		"/api/v1/accounts?end=2027-01-31&limit=100&start=2027-01-01&type=asset",
		"/api/v1/summary/basic?end=2027-01-01&start=2027-01-01",
		"/api/v1/summary/basic?end=2026-12-01&start=2026-12-01",
	} {
		if !strings.Contains(queries, q) {
			t.Errorf("missing request %s in\n%s", q, queries)
		}
	}
}

func TestPeriods(t *testing.T) {
	t.Parallel()
	tests := []struct{ today, from, to, prevFrom, prevTo string }{
		{"2026-12-22", "2026-12-01", "2026-12-22", "2026-11-01", "2026-11-22"},
		{"2027-01-01", "2027-01-01", "2027-01-01", "2026-12-01", "2026-12-01"},
		{"2027-03-31", "2027-03-01", "2027-03-31", "2027-02-01", "2027-02-28"},
		{"2028-03-30", "2028-03-01", "2028-03-30", "2028-02-01", "2028-02-29"},
		{"2026-11-30", "2026-11-01", "2026-11-30", "2026-10-01", "2026-10-30"},
	}
	for _, tt := range tests {
		today, err := time.Parse(dateLayout, tt.today)
		if err != nil {
			t.Fatal(err)
		}
		month, prev := periods(today)
		got := []string{month.From.Format(dateLayout), month.To.Format(dateLayout), prev.From.Format(dateLayout), prev.To.Format(dateLayout)}
		if want := []string{tt.from, tt.to, tt.prevFrom, tt.prevTo}; strings.Join(got, " ") != strings.Join(want, " ") {
			t.Errorf("%s: %v, want %v", tt.today, got, want)
		}
	}
}

func TestChange(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		now, diff float64
		pct       float64
		missing   bool
	}{
		{"grew", 110, 10, 10, false},
		{"fell", 50, -50, -50, false},
		{"unchanged", 5, 0, 0, false},
		{"still empty", 0, 0, 0, false},
		{"from nothing", 20, 20, 0, true},
		{"from an overdraft", 20, 50, 0, true},
	}
	for _, tt := range tests {
		d := change(tt.now, tt.diff)
		if d.Abs != tt.diff || math.Abs(d.Pct-tt.pct) > 1e-9 || d.PctMissing != tt.missing || d.AbsMissing {
			t.Errorf("%s: %+v", tt.name, d)
		}
	}
}

// TestSummaryWithoutTransactions covers the first hours of a month: a zero
// box, or no box in the primary currency, is a real zero.
func TestSummaryWithoutTransactions(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"zero boxes":          `{"balance-in-EUR":{"monetary_value":"0"},"spent-in-EUR":{"monetary_value":"0"},"earned-in-EUR":{"monetary_value":"0"}}`,
		"other currency only": `{"balance-in-RUB":{"monetary_value":"-100"},"spent-in-RUB":{"monetary_value":"-100"}}`,
	} {
		srv, _ := fakeServer(t, map[string]string{"summary/basic 2027-01-01": body})
		day := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
		got, err := New(srv.URL, "secret-token", 5*time.Second).summary(t.Context(), model.Period{From: day, To: day}, "EUR")
		if err != nil || got != (totals{}) || math.Signbit(got.spent) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

// TestFetchRejectsUnusableAnswers: a bad answer is an error, so the page keeps
// the previous figures (marked stale) instead of showing made-up zeros.
func TestFetchRejectsUnusableAnswers(t *testing.T) {
	t.Parallel()
	good := func() map[string]string {
		return map[string]string{
			"accounts 2026-12-01":      accountsJSON,
			"summary/basic 2026-12-01": summaryNow,
			"summary/basic 2026-11-01": summaryPrev,
		}
	}
	tests := []struct{ name, key, body, want string }{
		{"accounts not json", "accounts 2026-12-01", `<html>`, "firefly accounts: decode answer"},
		{"no accounts", "accounts 2026-12-01", `{"data":[]}`, "no accounts"},
		{"balance missing", "accounts 2026-12-01", `{"data":[{"attributes":{"name":"Giro","active":true,"primary_currency_code":"EUR","current_balance":null}}]}`, "amount missing"},
		{"difference overflow", "accounts 2026-12-01", `{"data":[{"attributes":{"name":"Giro","active":true,"primary_currency_code":"EUR","current_balance":"1","balance_difference":1e999}}]}`, "balance difference"},
		{"summary empty", "summary/basic 2026-12-01", `{}`, "no balance"},
		{"summary amount missing", "summary/basic 2026-12-01", `{"balance-in-EUR":{}}`, "amount missing"},
		{"previous summary missing", "summary/basic 2026-11-01", "", "firefly previous summary: http 404"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			answers := good()
			if answers[tt.key] = tt.body; tt.body == "" {
				delete(answers, tt.key)
			}
			srv, _ := fakeServer(t, answers)
			c := New(srv.URL, "secret-token", 5*time.Second)
			c.now = at("2026-12-22T12:00:00Z")
			_, err := c.Fetch(t.Context())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestErrorsHideServerAndToken: errors end up in the journal.
func TestErrorsHideServerAndToken(t *testing.T) {
	t.Parallel()
	redirect := httptest.NewServer(http.RedirectHandler("http://127.0.0.1:1/login", http.StatusFound))
	defer redirect.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, tc := range map[string]struct {
		ctx    context.Context
		server string
		want   string
	}{
		"redirect to login": {t.Context(), redirect.URL, "http 302"},
		"unreachable":       {ctx, "https://finance.example.test", "context canceled"},
		"bad address":       {t.Context(), "https://finance.example.test:port", "invalid server address"},
	} {
		_, err := New(tc.server, "secret-token", 5*time.Second).Fetch(tc.ctx)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
			continue
		}
		if msg := err.Error(); strings.Contains(msg, "secret-token") || strings.Contains(msg, "example.test") {
			t.Errorf("%s: error leaks the server or token: %v", name, err)
		}
	}
}
