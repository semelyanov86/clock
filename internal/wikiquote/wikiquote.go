// Package wikiquote reads Russian quotes from ru.wikiquote.org: the pool behind
// the "Избранная цитата" (featured quote) block of its main page, picked by the
// community. The whole pool is one small wiki page, so a refresh is a single
// request; no key is needed. The texts are CC BY-SA.
package wikiquote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

const (
	defaultBaseURL = "https://ru.wikiquote.org/w/api.php"

	// poolPage is the template the main page draws its featured quote from.
	poolPage = "Шаблон:Избранная цитата"

	// userAgent names the client: Wikimedia refuses anonymous library agents.
	userAgent = "clock-dashboard/1.0"

	// maxResponseBytes caps one response (the pool is about 45 KB).
	maxResponseBytes = 4 << 20

	// maxRows and rowRunes leave out quotes the info page could only show cut:
	// its card holds four rows of about 50 characters.
	maxRows  = 4
	rowRunes = 50
)

// Client fetches the featured quotes.
type Client struct {
	baseURL string
	httpc   *http.Client
	// seed fixes the shuffle for the life of the client: a refresh keeps the
	// order, so the rotation shows every quote before it repeats one, while a
	// restart starts from another place.
	seed uint64
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the HTTP client (used in tests).
func WithHTTPClient(h *http.Client) Option { return func(c *Client) { c.httpc = h } }

// WithBaseURL overrides the API URL (used in tests).
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = u } }

// New returns a Wikiquote client.
func New(timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		baseURL: defaultBaseURL,
		httpc:   &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
		seed:    rand.Uint64(),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Fetch returns the featured quotes that fit the screen, shuffled.
func (c *Client) Fetch(ctx context.Context) ([]model.Quote, error) {
	text, err := c.pageText(ctx, poolPage)
	if err != nil {
		return nil, err
	}
	var out []model.Quote
	for _, q := range parseQuotes(text) {
		if rows(q.Text) <= maxRows {
			out = append(out, q)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("wikiquote returned no quotes")
	}
	rnd := rand.New(rand.NewPCG(c.seed, 0))
	rnd.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })
	return out, nil
}

// rows estimates how many rows of the card a text takes, its own line breaks
// included.
func rows(text string) int {
	n := 0
	for line := range strings.SplitSeq(text, "\n") {
		n += (utf8.RuneCountInString(line) + rowRunes - 1) / rowRunes
	}
	return n
}

// pageText returns the wikitext of the current revision of a page.
func (c *Client) pageText(ctx context.Context, title string) (string, error) {
	query := url.Values{
		"action":        {"query"},
		"prop":          {"revisions"},
		"rvprop":        {"content"},
		"rvslots":       {"main"},
		"format":        {"json"},
		"formatversion": {"2"},
		"titles":        {title},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+"?"+query.Encode(), nil)
	if err != nil {
		return "", fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("User-Agent", userAgent)

	resp, err := c.httpc.Do(req)
	if err != nil {
		return "", fmt.Errorf("wikiquote: %w", hardening.StripURL(err))
	}
	body, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if err != nil {
		return "", fmt.Errorf("wikiquote: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("wikiquote: http %d", resp.StatusCode)
	}

	var r struct {
		Query struct {
			Pages []struct {
				Revisions []struct {
					Slots struct {
						Main struct {
							Content string `json:"content"`
						} `json:"main"`
					} `json:"slots"`
				} `json:"revisions"`
			} `json:"pages"`
		} `json:"query"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return "", fmt.Errorf("decode wikiquote page: %w", err)
	}
	// A renamed page and an API error both come with HTTP 200 and no revision.
	if len(r.Query.Pages) == 0 || len(r.Query.Pages[0].Revisions) == 0 {
		return "", errors.New("wikiquote returned no page text")
	}
	return r.Query.Pages[0].Revisions[0].Slots.Main.Content, nil
}
