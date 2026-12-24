// Package favqs fetches English quotes from favqs.com, the backup for the
// Russian ones of package wikiquote. With an API token it reads a page of quotes
// (rotated by the caller); without a token it falls back to the public
// quote-of-the-day endpoint.
package favqs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

// maxResponseBytes caps one favqs response.
const maxResponseBytes = 4 << 20

const defaultBaseURL = "https://favqs.com/api"

// listPages is how many pages of the public list to pick from. The list had 21
// on 2026-12-24 and is not said to stay that long; see list for a page past
// its end.
const listPages = 20

// Client fetches quotes from favqs.com.
type Client struct {
	token   string
	baseURL string
	httpc   *http.Client
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client (used in tests).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpc = h } }

// WithBaseURL overrides the API base URL (used in tests).
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = u } }

// New returns a favqs client. An empty token restricts the client to the
// quote-of-the-day endpoint.
func New(token string, timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		token:   token,
		baseURL: defaultBaseURL,
		httpc:   &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Fetch returns a batch of quotes. With a token it reads a (randomised) page of
// the public list; otherwise it returns the single quote of the day.
func (c *Client) Fetch(ctx context.Context) ([]model.Quote, error) {
	if c.token == "" {
		q, err := c.qotd(ctx)
		if err != nil {
			return nil, err
		}
		return []model.Quote{q}, nil
	}
	return c.list(ctx)
}

// list returns a random page of the public list, so refreshes vary. Past the
// end of the list there is nothing to show; the first page always has quotes.
func (c *Client) list(ctx context.Context) ([]model.Quote, error) {
	page := rand.IntN(listPages) + 1
	quotes, err := c.page(ctx, page)
	if err == nil && len(quotes) == 0 && page > 1 {
		quotes, err = c.page(ctx, 1)
	}
	if err != nil {
		return nil, err
	}
	if len(quotes) == 0 {
		return nil, errors.New("favqs returned no quotes")
	}
	return quotes, nil
}

// page returns the quotes of one page of the public list, none if the page is
// past its end.
func (c *Client) page(ctx context.Context, page int) ([]model.Quote, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/quotes?page="+strconv.Itoa(page), nil)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Authorization", `Token token="`+c.token+`"`)

	body, err := c.do(req, "favqs quotes")
	if err != nil {
		return nil, err
	}
	var r struct {
		Quotes []struct {
			ID     int    `json:"id"`
			Body   string `json:"body"`
			Author string `json:"author"`
		} `json:"quotes"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decode quotes: %w", err)
	}
	out := make([]model.Quote, 0, len(r.Quotes))
	for _, q := range r.Quotes {
		text := strings.TrimSpace(q.Body)
		// favqs answers a page past the end with HTTP 200 and one made-up
		// entry: id 0, body "No quotes found".
		if q.ID == 0 || text == "" {
			continue
		}
		out = append(out, model.Quote{Text: text, Author: strings.TrimSpace(q.Author)})
	}
	return out, nil
}

func (c *Client) qotd(ctx context.Context) (model.Quote, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"/qotd", nil)
	if err != nil {
		return model.Quote{}, fmt.Errorf("new request: %w", err)
	}
	body, err := c.do(req, "favqs qotd")
	if err != nil {
		return model.Quote{}, err
	}
	var r struct {
		Quote struct {
			Body   string `json:"body"`
			Author string `json:"author"`
		} `json:"quote"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return model.Quote{}, fmt.Errorf("decode qotd: %w", err)
	}
	text := strings.TrimSpace(r.Quote.Body)
	if text == "" {
		// An empty quote of the day would blank the quote block; keep the
		// previous one instead.
		return model.Quote{}, errors.New("favqs qotd returned an empty quote")
	}
	return model.Quote{Text: text, Author: strings.TrimSpace(r.Quote.Author)}, nil
}

func (c *Client) do(req *http.Request, what string) ([]byte, error) {
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, hardening.StripURL(err))
	}
	body, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: http %d", what, resp.StatusCode)
	}
	return body, nil
}
