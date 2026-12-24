package wikiquote

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

// pageJSON wraps wikitext the way the API returns a page.
func pageJSON(t *testing.T, wikitext string) []byte {
	t.Helper()
	text, err := json.Marshal(wikitext)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(`{"query":{"pages":[{"title":"T","revisions":[{"slots":{"main":{"content":` + string(text) + `}}}]}]}}`)
}

func TestParseQuotes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, wikitext string
		want           []model.Quote
	}{
		{"plain", `{{cquote|Язык правды прост.|автор=[[Сенека]]}}`,
			[]model.Quote{{Text: "Язык правды прост.", Author: "Сенека"}}},
		{"links in the text", `{{Cquote|[[Женщины и мужчины|Мужчина]] разрушает [[человек]]а.|автор=[[А]]}}`,
			[]model.Quote{{Text: "Мужчина разрушает человека.", Author: "А"}}},
		{"inside the random module", "{{#invoke:random|item\n|{{cquote|Раз.|автор=А}}\n|{{cquote|Два.|автор=Б}}\n}}",
			[]model.Quote{{Text: "Раз.", Author: "А"}, {Text: "Два.", Author: "Б"}}},
		{"original after a translation", `{{cquote|Не приписывайте.{{Кс|5}}{{lang-en|Never {{a|b}} attribute.}}|автор=Хэнлон}}`,
			[]model.Quote{{Text: "Не приписывайте.", Author: "Хэнлон"}}},
		{"verse", "{{cquote|Умом Россию не понять, <br> \nАршином общим<br/>не измерить|автор=[[Ф. И. Тютчев]].}}",
			[]model.Quote{{Text: "Умом Россию не понять,\nАршином общим\nне измерить", Author: "Ф. И. Тютчев"}}},
		{"italics and a source note", `{{cquote|''Молиться.'' <small>''— Из книги''</small>|автор=[[Бирс]]}}`,
			[]model.Quote{{Text: "Молиться.", Author: "Бирс"}}},
		{"work on the author's second line", `{{cquote|Т.|автор=&nbsp;&nbsp;[[Николай Заболоцкий]], <br>Из стихотворения «Н», 1955.}}`,
			[]model.Quote{{Text: "Т.", Author: "Николай Заболоцкий"}}},
		{"parameter after the author", `{{cquote|Т.|автор=Баббер, «[[Герой (фильм)|Герой]]» | Оригинал = I think}}`,
			[]model.Quote{{Text: "Т.", Author: "Баббер, «Герой»"}}},
		{"direction mark", "{{cquote|Т.|автор=[[Эмерсон\u200e]]}}", []model.Quote{{Text: "Т.", Author: "Эмерсон"}}},
		{"no author", `{{cquote|Т.}}`, []model.Quote{{Text: "Т."}}},
		{"empty text", `{{cquote| |автор=А}}`, nil},
		{"commented out", `<!-- {{cquote|Т.|автор=А}} -->`, nil},
		{"never closed", `{{cquote|Т.|автор=А}`, nil},
		{"no quotes", `== Заголовок ==`, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := parseQuotes(tt.wikitext); !slices.Equal(got, tt.want) {
				t.Errorf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func FuzzParseQuotes(f *testing.F) {
	f.Add(`{{cquote|[[а|б]]{{Кс|5}}|автор=[[А]]}}`)
	f.Add(`{{cquote|}}]]|автор=`)
	f.Fuzz(func(t *testing.T, s string) {
		for _, q := range parseQuotes(s) {
			if strings.TrimSpace(q.Text) == "" {
				t.Errorf("empty quote from %q", s)
			}
		}
	})
}

func TestFetch(t *testing.T) {
	t.Parallel()
	var wikitext strings.Builder
	for _, text := range []string{"А", "Б", "В", "Г", "Д", "Е", "Ж", "З", strings.Repeat("д", maxRows*rowRunes+1), "1<br>2<br>3<br>4<br>5"} {
		wikitext.WriteString("{{cquote|" + text + "|автор=[[X]]}}\n")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("titles"); got != poolPage {
			t.Errorf("titles = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != userAgent {
			t.Errorf("User-Agent = %q", got)
		}
		_, _ = w.Write(pageJSON(t, wikitext.String()))
	}))
	defer srv.Close()

	c := New(5*time.Second, WithBaseURL(srv.URL))
	first, err := c.Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	texts := make([]string, 0, len(first))
	for _, q := range first {
		texts = append(texts, q.Text)
	}
	slices.Sort(texts)
	if got := strings.Join(texts, ""); got != "АБВГДЕЖЗ" {
		t.Errorf("quotes = %q, want the eight that fit the card", got)
	}
	again, err := c.Fetch(t.Context())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !slices.Equal(first, again) {
		t.Error("a refresh changed the order, so the rotation would repeat quotes early")
	}
}

func TestFetchRejectsUnusableAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
	}{
		{"rate limited", http.StatusTooManyRequests, `You are making too many requests`},
		{"not json", http.StatusOK, `<html>`},
		{"api error", http.StatusOK, `{"error":{"code":"readonly"}}`},
		{"missing page", http.StatusOK, `{"query":{"pages":[{"title":"T","missing":true}]}}`},
		{"page without quotes", http.StatusOK, string(pageJSON(t, "== Заголовок =="))},
		{"redirect not followed", http.StatusFound, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Location", "http://127.0.0.1:1/elsewhere")
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			if qs, err := New(5*time.Second, WithBaseURL(srv.URL)).Fetch(t.Context()); err == nil {
				t.Fatalf("want an error, got %+v", qs)
			}
		})
	}
}

func TestWithHTTPClient(t *testing.T) {
	t.Parallel()
	h := &http.Client{}
	if c := New(time.Second, WithHTTPClient(h)); c.httpc != h {
		t.Error("WithHTTPClient not applied")
	}
}

// TestFetchLive reads the real pool: WIKIQUOTE_LIVE=1 go test -run TestFetchLive -v ./internal/wikiquote/
func TestFetchLive(t *testing.T) {
	if os.Getenv("WIKIQUOTE_LIVE") == "" {
		t.Skip("set WIKIQUOTE_LIVE=1 to call ru.wikiquote.org")
	}
	qs, err := New(15 * time.Second).Fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(qs) < 50 {
		t.Errorf("only %d quotes", len(qs))
	}
	for _, q := range qs {
		for _, markup := range []string{"[[", "]]", "{{", "}}", "''", "<", "|"} {
			if strings.Contains(q.Text+q.Author, markup) {
				t.Errorf("markup %q left in %+v", markup, q)
			}
		}
		t.Logf("%q — %s", q.Text, q.Author)
	}
}
