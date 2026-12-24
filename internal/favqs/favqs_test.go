package favqs

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestFetchWithToken(t *testing.T) {
	t.Parallel()

	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/quotes") {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"quotes":[{"id":1,"body":"A","author":"X"},{"id":2,"body":"B","author":"Y"}]}`))
	}))
	defer srv.Close()

	c := New("tok123", 5*time.Second, WithBaseURL(srv.URL))
	qs, err := c.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(qs) != 2 || qs[0].Text != "A" || qs[0].Author != "X" {
		t.Fatalf("quotes = %+v", qs)
	}
	if gotAuth != `Token token="tok123"` {
		t.Errorf("Authorization = %q", gotAuth)
	}
}

// TestFetchPastTheEndOfTheList pins the "No quotes found" card: a page past the
// end answers HTTP 200 with a made-up entry, and the first page replaces it.
func TestFetchPastTheEndOfTheList(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("page") == "1" {
			_, _ = w.Write([]byte(`{"page":1,"quotes":[{"id":7,"body":"A","author":"X"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"page":28,"last_page":false,"quotes":[{"id":0,"body":"No quotes found"}]}`))
	}))
	defer srv.Close()

	c := New("tok", 5*time.Second, WithBaseURL(srv.URL))
	for range 20 { // the page is random
		qs, err := c.Fetch(t.Context())
		if err != nil {
			t.Fatalf("Fetch: %v", err)
		}
		if len(qs) != 1 || qs[0].Text != "A" {
			t.Fatalf("quotes = %+v", qs)
		}
	}
}

func TestFetchQotdFallback(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/qotd" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"quote":{"body":"Q","author":"Z"}}`))
	}))
	defer srv.Close()

	c := New("", 5*time.Second, WithBaseURL(srv.URL))
	qs, err := c.Fetch(context.Background())
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(qs) != 1 || qs[0].Text != "Q" || qs[0].Author != "Z" {
		t.Fatalf("quotes = %+v", qs)
	}
}

// TestFetchRejectsUnusableAnswers pins D20: an empty quote or a failed request is
// an error so the caller keeps the previous quote.
func TestFetchRejectsUnusableAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		token  string
		status int
		body   string
	}{
		{"empty qotd object", "", 200, `{}`},
		{"blank qotd body", "", 200, `{"quote":{"body":"   ","author":"Z"}}`},
		{"qotd not json", "", 200, `<html>`},
		{"qotd http 503", "", 503, `{"quote":{"body":"Q"}}`},
		{"list without quotes", "tok", 200, `{"quotes":[{"id":1,"body":""}]}`},
		{"nothing but the placeholder", "tok", 200, `{"quotes":[{"id":0,"body":"No quotes found"}]}`},
		{"list not json", "tok", 200, `oops`},
		{"list unauthorized", "tok", 401, `{}`},
		{"redirect not followed", "tok", 302, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.status == http.StatusFound {
					http.Redirect(w, r, "http://127.0.0.1:1/elsewhere", http.StatusFound)
					return
				}
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			if qs, err := New(tt.token, 5*time.Second, WithBaseURL(srv.URL)).Fetch(t.Context()); err == nil {
				t.Fatalf("want an error, got %+v", qs)
			}
		})
	}
}

func TestWithHTTPClient(t *testing.T) {
	t.Parallel()
	h := &http.Client{}
	if c := New("", time.Second, WithHTTPClient(h)); c.httpc != h {
		t.Error("WithHTTPClient not applied")
	}
}
