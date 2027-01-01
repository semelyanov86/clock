// Package firefly reads personal finances from a Firefly III server: the
// month-to-date balance and spending with last month's figures for the same
// days, and the balances of the asset accounts. It only ever sends GET
// requests.
package firefly

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

const (
	// maxResponseBytes caps one Firefly III response.
	maxResponseBytes = 4 << 20
	// accountsPageSize is how many accounts one request asks for, far more than
	// the page can show.
	accountsPageSize = 100
	// dateLayout is the date format of the API's query parameters.
	dateLayout = time.DateOnly
)

// Client reads one Firefly III server with a personal access token.
type Client struct {
	server  string
	token   string
	loc     *time.Location
	exclude map[string]bool // folded account names
	httpc   *http.Client
	now     func() time.Time
}

// Option customises a Client.
type Option func(*Client)

// WithLocation sets the timezone that decides which day and month it is (the
// default is UTC). It should match the timezone of the Firefly III server.
func WithLocation(loc *time.Location) Option { return func(c *Client) { c.loc = loc } }

// WithExcludedAccounts hides the accounts with these names (case-insensitive).
func WithExcludedAccounts(names []string) Option {
	return func(c *Client) {
		for _, n := range names {
			c.exclude[foldName(n)] = true
		}
	}
}

// New returns a client for the Firefly III server at the given base URL.
func New(server, token string, timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		server:  server,
		token:   token,
		loc:     time.UTC,
		exclude: map[string]bool{},
		httpc:   &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
		now:     time.Now,
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

func foldName(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// Fetch reads the month so far, the same days of the previous month, and the
// account balances. Any failed part fails the whole fetch, so the page never
// mixes figures of different ages.
func (c *Client) Fetch(ctx context.Context) (model.Finances, error) {
	month, prev := periods(c.now().In(c.loc))
	accounts, currency, err := c.accounts(ctx, month)
	if err != nil {
		return model.Finances{}, fmt.Errorf("firefly accounts: %w", err)
	}
	cur, err := c.summary(ctx, month, currency)
	if err != nil {
		return model.Finances{}, fmt.Errorf("firefly summary: %w", err)
	}
	before, err := c.summary(ctx, prev, currency)
	if err != nil {
		return model.Finances{}, fmt.Errorf("firefly previous summary: %w", err)
	}
	return model.Finances{
		Month:      month,
		Prev:       prev,
		Currency:   model.CurrencySymbol(currency),
		Balance:    cur.balance,
		Earned:     cur.earned,
		Spent:      cur.spent,
		PrevSpent:  before.spent,
		SpentDelta: change(cur.spent, cur.spent-before.spent),
		Accounts:   accounts,
	}, nil
}

// periods returns the month up to today and the same days of the month before.
// A day the previous month does not have (31 March) falls back to its last one.
func periods(today time.Time) (month, prev model.Period) {
	y, m, d := today.Date()
	date := func(m time.Month, d int) time.Time { return time.Date(y, m, d, 0, 0, 0, 0, today.Location()) }
	prevLast := date(m, 0).Day() // day 0 is the last day of the month before
	return model.Period{From: date(m, 1), To: date(m, d)},
		model.Period{From: date(m-1, 1), To: date(m-1, min(d, prevLast))}
}

// totals are one period's sums; spent is positive.
type totals struct {
	balance, earned, spent float64
}

// summary reads the period's balance, income and spending in the given
// currency — the figures of the "Balance" box on the Firefly III dashboard.
func (c *Client) summary(ctx context.Context, p model.Period, currency string) (totals, error) {
	var boxes map[string]struct {
		Value json.Number `json:"monetary_value"`
	}
	err := c.get(ctx, "summary/basic", url.Values{
		"start": {p.From.Format(dateLayout)},
		"end":   {p.To.Format(dateLayout)},
	}, &boxes)
	if err != nil {
		return totals{}, err
	}

	// A currency without transactions in the period has no boxes, which is a
	// real zero; an answer without any balance box is not a summary at all.
	const balanceKey = "balance-in-"
	known := false
	for key := range boxes {
		known = known || strings.HasPrefix(key, balanceKey)
	}
	if !known {
		return totals{}, errors.New("no balance in the answer")
	}
	var t totals
	for prefix, dst := range map[string]*float64{balanceKey: &t.balance, "earned-in-": &t.earned, "spent-in-": &t.spent} {
		box, ok := boxes[prefix+currency]
		if !ok {
			continue
		}
		if *dst, err = amount(box.Value); err != nil {
			return totals{}, fmt.Errorf("%s%s: %w", prefix, currency, err)
		}
	}
	t.spent = 0 - t.spent // reported as a negative sum; 0-x keeps zero unsigned
	return t, nil
}

// accounts reads the active asset accounts in the server's order, without the
// excluded ones, with their change over the month of p — the "balance
// difference" column of the Firefly III accounts page. It also returns the
// code of the server's primary currency.
func (c *Client) accounts(ctx context.Context, p model.Period) ([]model.Account, string, error) {
	var answer struct {
		Data []struct {
			Attributes accountAttributes `json:"attributes"`
		} `json:"data"`
	}
	// The range always runs to the end of the month: the endpoint rejects one
	// that starts and ends on the same day (422), as "up to today" does on the 1st.
	end := p.From.AddDate(0, 1, -1)
	err := c.get(ctx, "accounts", url.Values{
		"type":  {"asset"},
		"limit": {strconv.Itoa(accountsPageSize)},
		// balance_difference counts from the end of the day before start, so the
		// first day's transactions are part of the change.
		"start": {p.From.Format(dateLayout)},
		"end":   {end.Format(dateLayout)},
	}, &answer)
	if err != nil {
		return nil, "", err
	}

	var (
		out     []model.Account
		primary string
	)
	for _, row := range answer.Data {
		a := row.Attributes
		primary = cmp.Or(primary, a.PrimaryCurrency)
		if !a.Active || c.exclude[foldName(a.Name)] {
			continue
		}
		acc, err := a.account()
		if err != nil {
			return nil, "", fmt.Errorf("account %q: %w", a.Name, err)
		}
		out = append(out, acc)
	}
	if primary == "" {
		return nil, "", errors.New("no accounts with a primary currency in the answer")
	}
	return out, primary, nil
}

// accountAttributes are the fields of one account the page needs.
type accountAttributes struct {
	Name            string       `json:"name"`
	Active          bool         `json:"active"`
	Role            string       `json:"account_role"`
	Currency        string       `json:"currency_code"`
	PrimaryCurrency string       `json:"primary_currency_code"`
	Balance         json.Number  `json:"current_balance"`
	Difference      *json.Number `json:"balance_difference"`
}

func (a accountAttributes) account() (model.Account, error) {
	balance, err := amount(a.Balance)
	if err != nil {
		return model.Account{}, fmt.Errorf("balance: %w", err)
	}
	delta := model.Delta{AbsMissing: true, PctMissing: true}
	if a.Difference != nil {
		diff, err := amount(*a.Difference)
		if err != nil {
			return model.Account{}, fmt.Errorf("balance difference: %w", err)
		}
		delta = change(balance, diff)
	}
	return model.Account{
		Name:     strings.TrimSpace(a.Name),
		Kind:     accountKind(a.Role),
		Balance:  balance,
		Currency: model.CurrencySymbol(a.Currency),
		Delta:    delta,
	}, nil
}

func accountKind(role string) model.AccountKind {
	switch role {
	case "savingAsset":
		return model.AccountSavings
	case "cashWalletAsset":
		return model.AccountCash
	default:
		return model.AccountBank
	}
}

// change describes a value that moved by diff to now. There is no percentage
// of an empty or overdrawn start, so only the absolute change is reported then.
func change(now, diff float64) model.Delta {
	d := model.Delta{Abs: diff}
	before := now - diff
	switch {
	case diff == 0:
	case before <= 0:
		d.PctMissing = true
	default:
		d.Pct = diff / before * 100
	}
	return d
}

// errNoAmount reports a sum the server left out; it must not read as 0.
var errNoAmount = errors.New("amount missing")

// amount parses a sum, which the API sends as a string or as a number.
func amount(n json.Number) (float64, error) {
	if n == "" {
		return 0, errNoAmount
	}
	v, err := n.Float64()
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return 0, fmt.Errorf("bad amount %q", n.String())
	}
	return v, nil
}

// get reads one API v1 endpoint into dst.
func (c *Client) get(ctx context.Context, endpoint string, query url.Values, dst any) error {
	u, err := url.JoinPath(c.server, "api/v1", endpoint)
	if err != nil {
		return errors.New("build request URL: invalid server address")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u+"?"+query.Encode(), nil)
	if err != nil {
		return fmt.Errorf("new request: %w", hardening.StripURL(err))
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpc.Do(req)
	if err != nil {
		return fmt.Errorf("request: %w", hardening.StripURL(err))
	}
	body, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return fmt.Errorf("decode answer: %w", err)
	}
	return nil
}
