package claudeusage

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func usageServer(t *testing.T, status int, headers map[string]string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		for k, v := range headers {
			w.Header().Set(k, v)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"type":"error"}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

// TestFetchStatusHandling pins D22: usage is taken only from 200/429; a 401 is
// an auth error even when it carries rate-limit headers, and other statuses
// are errors.
func TestFetchStatusHandling(t *testing.T) {
	t.Parallel()
	headers := map[string]string{
		"anthropic-ratelimit-unified-5h-utilization": "0.4",
		"anthropic-ratelimit-unified-7d-utilization": "0.1",
	}
	tests := []struct {
		name     string
		status   int
		wantErr  error
		wantFail bool
	}{
		{name: "ok", status: http.StatusOK},
		{name: "rate limited still reports usage", status: http.StatusTooManyRequests},
		{name: "unauthorized with headers", status: http.StatusUnauthorized, wantErr: ErrUnauthorized},
		{name: "server error with headers", status: http.StatusInternalServerError, wantFail: true},
		{name: "forbidden", status: http.StatusForbidden, wantFail: true},
		{name: "redirect not followed", status: http.StatusTemporaryRedirect, wantFail: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := usageServer(t, tt.status, headers)
			u, err := New("", 5*time.Second, WithBaseURL(srv.URL), staticToken("tok")).Fetch(t.Context())
			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
			case tt.wantFail:
				if err == nil {
					t.Fatalf("want an error, got %+v", u)
				}
			default:
				if err != nil || u.Primary.Utilization != 0.4 {
					t.Fatalf("Fetch = %+v, %v", u, err)
				}
			}
		})
	}
}

// TestParseUsageValidation pins D23: malformed or out-of-range values are
// errors; slightly over 1 is clamped to a full window.
func TestParseUsageValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		u5, u7     string
		r5         string
		want5      float64
		wantWeekly bool
		wantErr    bool
	}{
		{name: "valid", u5: "0.25", u7: "0.5", r5: "1767225600", want5: 0.25, wantWeekly: true},
		{name: "weekly absent", u5: "0.25", want5: 0.25},
		{name: "over limit clamps", u5: "1.02", u7: "1", want5: 1, wantWeekly: true},
		{name: "rfc3339 reset", u5: "0.3", r5: "2026-12-21T18:00:00Z", want5: 0.3},
		{name: "missing primary", u7: "0.5", wantErr: true},
		{name: "NaN", u5: "NaN", wantErr: true},
		{name: "Inf", u5: "+Inf", wantErr: true},
		{name: "negative", u5: "-0.1", wantErr: true},
		{name: "percent scale", u5: "34", wantErr: true},
		{name: "garbage", u5: "lots", wantErr: true},
		{name: "bad weekly", u5: "0.1", u7: "x", wantErr: true},
		{name: "bad reset", u5: "0.1", r5: "tomorrow", wantErr: true},
		{name: "zero reset", u5: "0.1", r5: "0", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := http.Header{}
			for k, v := range map[string]string{
				"anthropic-ratelimit-unified-5h-utilization": tt.u5,
				"anthropic-ratelimit-unified-7d-utilization": tt.u7,
				"anthropic-ratelimit-unified-5h-reset":       tt.r5,
			} {
				if v != "" {
					h.Set(k, v)
				}
			}
			u, err := parseUsage(h)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("want an error, got %+v", u)
				}
				return
			}
			if err != nil {
				t.Fatalf("parseUsage: %v", err)
			}
			if u.Primary.Utilization != tt.want5 || u.Secondary.Valid != tt.wantWeekly {
				t.Errorf("usage = %+v", u)
			}
			if tt.r5 != "" && u.Primary.ResetAt.IsZero() {
				t.Error("reset not parsed")
			}
		})
	}
}

func TestFetchWithoutRefreshReportsUnauthorized(t *testing.T) {
	t.Parallel()
	srv, calls := usageServer(t, http.StatusUnauthorized, nil)
	path := writeCreds(t, t.TempDir(), "a", "r", time.Now().Add(time.Hour).UnixMilli())
	_, err := New(path, 5*time.Second, WithBaseURL(srv.URL)).Fetch(t.Context())
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("err = %v, want ErrUnauthorized", err)
	}
	if calls.Load() != 1 {
		t.Errorf("probe calls = %d, want 1 (no refresh without opt-in)", calls.Load())
	}
}

// TestExpiredTokenSkipsProbe: with refresh owned by the CLI, a token known to be
// expired is not sent (no request, no wasted quota).
func TestExpiredTokenSkipsProbe(t *testing.T) {
	t.Parallel()
	srv, calls := usageServer(t, http.StatusOK, nil)
	path := writeCreds(t, t.TempDir(), "a", "r", time.Now().Add(-time.Minute).UnixMilli())
	_, err := New(path, 5*time.Second, WithBaseURL(srv.URL)).Fetch(t.Context())
	if err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("err = %v, want an expiry error", err)
	}
	if calls.Load() != 0 {
		t.Errorf("probe calls = %d, want 0", calls.Load())
	}
}

func TestCorruptedCredentials(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := dir + "/.credentials.json"
	for _, body := range []string{`{`, `{"claudeAiOauth":{"accessToken":""}}`, `{"claudeAiOauth":{"accessToken":"a","expiresAt":"soon"}}`} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := New(path, time.Second).store.accessToken(t.Context()); err == nil {
			t.Errorf("credentials %q accepted", body)
		}
	}
	if _, err := New("", time.Second).store.accessToken(t.Context()); err == nil {
		t.Error("empty path accepted")
	}
}

// TestRefreshErrorDoesNotLeakBody pins R11/D24: only a standard OAuth error code
// is quoted, never the rest of the token endpoint answer, and nothing is written.
func TestRefreshErrorDoesNotLeakBody(t *testing.T) {
	t.Parallel()
	now := fixedNow()
	tests := []struct {
		name     string
		status   int
		body     string
		wantCode string
	}{
		{name: "oauth code quoted", status: 400, body: `{"error":"invalid_grant","error_description":"token SECRET-MARKER revoked"}`, wantCode: "invalid_grant"},
		{name: "free text not quoted", status: 429, body: `rate limited SECRET-MARKER`},
		{name: "odd code not quoted", status: 400, body: `{"error":"SECRET-MARKER"}`},
		{name: "oversized body", status: 200, body: `{"access_token":"` + strings.Repeat("A", maxTokenResponse) + `"}`},
		{name: "bad json on 200", status: 200, body: `{"access_token":`},
		{name: "negative expiry", status: 200, body: `{"access_token":"x","expires_in":-5}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			}))
			t.Cleanup(srv.Close)
			path := writeCreds(t, t.TempDir(), "old", "refresh-1", now.Add(time.Hour).UnixMilli())
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			c := New(path, 5*time.Second, WithOAuthRefresh(srv.URL, "client"))
			c.store.nowFn = func() time.Time { return now }
			_, _, err = c.ForceRefresh(t.Context())
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), "SECRET-MARKER") {
				t.Errorf("error leaks the response body: %v", err)
			}
			if tt.wantCode != "" && !strings.Contains(err.Error(), tt.wantCode) {
				t.Errorf("error %v should name %q", err, tt.wantCode)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Error("credentials file changed after a failed refresh")
			}
		})
	}
}

// TestRefreshKeepsConcurrentlyRenewedFile pins R12: when the CLI renewed the
// token while the exchange was in flight, its file is not overwritten.
func TestRefreshKeepsConcurrentlyRenewedFile(t *testing.T) {
	t.Parallel()
	now := fixedNow()
	dir := t.TempDir()
	path := writeCreds(t, dir, "old", "refresh-1", now.Add(10*time.Minute).UnixMilli())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The CLI rewrites the file while our exchange is on the wire.
		writeCreds(t, dir, "cli-access", "cli-refresh", now.Add(8*time.Hour).UnixMilli())
		_, _ = w.Write([]byte(`{"access_token":"ours","refresh_token":"ours-r","expires_in":28800}`))
	}))
	t.Cleanup(srv.Close)

	c := New(path, 5*time.Second, WithOAuthRefresh(srv.URL, "client"))
	c.store.nowFn = func() time.Time { return now }
	tok, err := c.store.accessToken(t.Context())
	if err != nil {
		t.Fatalf("accessToken: %v", err)
	}
	if tok != "cli-access" {
		t.Errorf("token = %q, want the CLI's newer token", tok)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "cli-refresh") || strings.Contains(string(data), "ours") {
		t.Errorf("credentials file was overwritten: %s", data)
	}
}

func TestRefreshPreservesOtherKeysAndPermissions(t *testing.T) {
	t.Parallel()
	now := fixedNow()
	path := writeCreds(t, t.TempDir(), "old", "refresh-1", now.Add(10*time.Minute).UnixMilli())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"new","expires_in":3600}`))
	}))
	t.Cleanup(srv.Close)
	c := New(path, 5*time.Second, WithOAuthRefresh(srv.URL, ""))
	c.store.nowFn = func() time.Time { return now }
	if _, _, err := c.ForceRefresh(t.Context()); err != nil {
		t.Fatalf("ForceRefresh: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"subscriptionType": "team"`, `"refreshToken": "refresh-1"`, `"accessToken": "new"`, `"user:inference"`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("file lacks %s:\n%s", want, data)
		}
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("perm = %v, %v; want 0600", info.Mode().Perm(), err)
	}
	if _, _, err := New(path, time.Second).ForceRefresh(t.Context()); err == nil {
		t.Error("ForceRefresh without opt-in must fail")
	}
}
