package claudeusage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
)

const (
	// defaultOAuthTokenURL is Claude Code's OAuth token endpoint. It migrated from
	// console.anthropic.com to platform.claude.com; it is overridable via ENV in
	// case it moves again.
	defaultOAuthTokenURL = "https://platform.claude.com/v1/oauth/token"
	// defaultOAuthClientID is the public Claude Code OAuth client id.
	defaultOAuthClientID = "9d1c250a-e61b-44d9-88ed-5944d1962f5e"

	// refreshMargin is how long before expiry a token is refreshed proactively.
	// With an ~8h token lifetime and a 5-minute poll, the refresh fires only in
	// the final window and stops on the first success — it does not hammer the
	// endpoint.
	refreshMargin = 30 * time.Minute

	// Refresh backoff. The token endpoint rate-limits per-IP, and once tripped it
	// will not reset while we keep hitting it. So after a failed refresh we wait —
	// 15m, then 30m, 60m, capped at 2h — giving the endpoint quiet time to
	// recover instead of retrying every poll (which would keep the limit hot
	// indefinitely). A success clears the backoff.
	refreshBackoffBase = 15 * time.Minute
	refreshBackoffMax  = 2 * time.Hour

	// refreshUserAgent presents the refresh request as a browser. The token
	// endpoint sits behind Cloudflare, which has been seen to flag headless CLI
	// refreshes as bot traffic; this mirrors the Tradernet client's WAF fix.
	refreshUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

	// maxTokenResponse caps the token endpoint answer.
	maxTokenResponse = 1 << 20
)

// oauthErrorCode matches a standard OAuth error code ("invalid_grant"). Only
// such a code is quoted in errors: the rest of a token endpoint answer may
// carry token material and is never logged.
var oauthErrorCode = regexp.MustCompile(`^[a-z_]{1,64}$`)

// oauthCreds is the subset of the Claude Code credentials file we read.
type oauthCreds struct {
	AccessToken  string
	RefreshToken string
	ExpiresAt    int64 // unix milliseconds, 0 when unknown
}

// credStore reads (and, when refresh is enabled, refreshes) the Claude Code
// OAuth token in the credentials JSON file. All access is serialised by mu so a
// proactive refresh and an on-401 refresh cannot race each other.
type credStore struct {
	path     string
	tokenURL string
	clientID string
	httpc    *http.Client
	refresh  bool
	log      *slog.Logger
	nowFn    func() time.Time

	mu          sync.Mutex
	failures    int       // consecutive refresh failures, for backoff
	nextAttempt time.Time // earliest time the next automatic refresh may run
}

func (s *credStore) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// accessToken returns a usable access token, refreshing it first when it is
// enabled and the current token is within refreshMargin of expiry. A failed
// proactive refresh is non-fatal as long as the current token has not expired:
// the caller falls back to it and the next poll retries.
func (s *credStore) accessToken(ctx context.Context) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	creds, err := s.readCreds()
	if err != nil {
		return "", err
	}

	if s.refresh && creds.RefreshToken != "" && s.expiringSoon(creds.ExpiresAt) && s.attemptAllowedLocked() {
		rerr := s.exchangeLocked(ctx, creds)
		s.recordAttemptLocked(rerr)
		if rerr != nil {
			if s.log != nil {
				s.log.Warn("claude oauth proactive refresh failed", "err", rerr, "retryAfter", s.nextAttempt.Format(time.RFC3339))
			}
			if s.expired(creds.ExpiresAt) {
				return "", fmt.Errorf("oauth token expired and refresh failed: %w", rerr)
			}
		} else if re, err := s.readCreds(); err == nil {
			creds = re
		}
	}

	if creds.AccessToken == "" {
		return "", errors.New("no claudeAiOauth.accessToken in credentials file")
	}
	if !s.refresh && s.expired(creds.ExpiresAt) {
		// Renewal belongs to the official CLI (claude-token-refresh); probing with
		// a token known to be expired would only collect a 401.
		return "", fmt.Errorf("oauth token expired at %s; waiting for the claude CLI to renew it",
			msToTime(creds.ExpiresAt).Format(time.RFC3339))
	}
	return creds.AccessToken, nil
}

// forceRefresh refreshes the token regardless of expiry or backoff. It powers
// the `--refresh-claude-token` command (an explicit operator action), and
// returns the old and new expiry instants for reporting.
func (s *credStore) forceRefresh(ctx context.Context) (oldExpiry, newExpiry time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	creds, err := s.readCreds()
	if err != nil {
		return time.Time{}, time.Time{}, err
	}
	if creds.RefreshToken == "" {
		return time.Time{}, time.Time{}, errors.New("no claudeAiOauth.refreshToken in credentials file")
	}
	oldExpiry = msToTime(creds.ExpiresAt)
	rerr := s.exchangeLocked(ctx, creds)
	s.recordAttemptLocked(rerr)
	if rerr != nil {
		return oldExpiry, time.Time{}, rerr
	}
	re, err := s.readCreds()
	if err != nil {
		return oldExpiry, time.Time{}, err
	}
	return oldExpiry, msToTime(re.ExpiresAt), nil
}

// refreshOn401 is the automatic retry after a probe is rejected with 401. It
// respects the backoff so a persistently failing endpoint is not hammered.
func (s *credStore) refreshOn401(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.attemptAllowedLocked() {
		return fmt.Errorf("refresh in backoff until %s", s.nextAttempt.Format(time.RFC3339))
	}
	creds, err := s.readCreds()
	if err != nil {
		return err
	}
	if creds.RefreshToken == "" {
		return errors.New("no claudeAiOauth.refreshToken in credentials file")
	}
	rerr := s.exchangeLocked(ctx, creds)
	s.recordAttemptLocked(rerr)
	return rerr
}

// attemptAllowedLocked reports whether an automatic refresh may run now (i.e. it
// is not within a post-failure backoff window). The caller must hold s.mu.
func (s *credStore) attemptAllowedLocked() bool {
	return s.nextAttempt.IsZero() || !s.now().Before(s.nextAttempt)
}

// recordAttemptLocked updates the backoff state after an attempt: a failure
// schedules the next attempt with exponential backoff; a success clears it. The
// caller must hold s.mu.
func (s *credStore) recordAttemptLocked(err error) {
	if err == nil {
		s.failures = 0
		s.nextAttempt = time.Time{}
		return
	}
	s.failures++
	shift := s.failures - 1
	if shift > 3 {
		shift = 3
	}
	delay := refreshBackoffBase << uint(shift)
	if delay > refreshBackoffMax {
		delay = refreshBackoffMax
	}
	s.nextAttempt = s.now().Add(delay)
}

type refreshRequest struct {
	GrantType    string `json:"grant_type"`
	RefreshToken string `json:"refresh_token"`
	ClientID     string `json:"client_id"`
}

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Error        string `json:"error"`
}

// exchangeLocked performs the refresh_token grant for prev and writes the
// rotated token back to the file. The caller must hold s.mu.
func (s *credStore) exchangeLocked(ctx context.Context, prev oauthCreds) error {
	body, err := json.Marshal(refreshRequest{
		GrantType:    "refresh_token",
		RefreshToken: prev.RefreshToken,
		ClientID:     s.clientID,
	})
	if err != nil {
		return fmt.Errorf("encode refresh request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.tokenURL, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("new refresh request: %w", err)
	}
	req.Header.Set("content-type", "application/json")
	req.Header.Set("accept", "application/json")
	req.Header.Set("user-agent", refreshUserAgent)

	resp, err := s.httpc.Do(req)
	if err != nil {
		return fmt.Errorf("post token endpoint: %w", hardening.StripURL(err))
	}
	data, err := hardening.ReadBody(resp.Body, maxTokenResponse)
	if err != nil {
		return fmt.Errorf("token endpoint http %d: %w", resp.StatusCode, err)
	}
	var tr tokenResponse
	decodeErr := json.Unmarshal(data, &tr)
	if resp.StatusCode != http.StatusOK {
		if decodeErr == nil && oauthErrorCode.MatchString(tr.Error) {
			return fmt.Errorf("token endpoint http %d: %s", resp.StatusCode, tr.Error)
		}
		return fmt.Errorf("token endpoint http %d", resp.StatusCode)
	}
	if decodeErr != nil {
		return fmt.Errorf("decode token response: %w", decodeErr)
	}
	if tr.AccessToken == "" {
		return errors.New("token response missing access_token")
	}
	if tr.ExpiresIn < 0 {
		return fmt.Errorf("token response has negative expires_in %d", tr.ExpiresIn)
	}

	newRefresh := tr.RefreshToken
	if newRefresh == "" {
		newRefresh = prev.RefreshToken // server did not rotate the refresh token
	}
	// Anthropic returns expires_in; if it is ever absent, re-check in an hour
	// rather than treating the token as immediately stale (which would loop).
	ttl := time.Duration(tr.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = time.Hour
	}
	newExpMs := s.now().Add(ttl).UnixMilli()

	written, err := s.writeRefreshed(prev, tr.AccessToken, newRefresh, newExpMs)
	if err != nil {
		return err
	}
	if s.log != nil {
		if written {
			s.log.Info("refreshed claude oauth token", "expiresAt", msToTime(newExpMs).Format(time.RFC3339))
		} else {
			s.log.Info("claude credentials changed during refresh; keeping the file's newer token")
		}
	}
	return nil
}

// writeRefreshed rewrites only the three OAuth token fields, preserving every
// other key in the file (scopes, subscriptionType, …) with its value unchanged
// (the JSON is re-indented and top-level keys come out sorted). The file is
// re-read first: if its refresh token or expiry no longer match prev, another
// writer (normally the official claude CLI) renewed the token meanwhile, and its
// newer file is kept instead of being overwritten (written=false). The write is
// atomic at 0600. A residual window remains between this check and the rename;
// closing it would need a lock the CLI does not take.
func (s *credStore) writeRefreshed(prev oauthCreds, access, refresh string, expMs int64) (written bool, err error) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return false, fmt.Errorf("read credentials file: %w", err)
	}
	cur, err := parseCreds(data)
	if err != nil {
		return false, err
	}
	if cur.RefreshToken != prev.RefreshToken || cur.ExpiresAt != prev.ExpiresAt {
		return false, nil
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(data, &root); err != nil {
		return false, fmt.Errorf("parse credentials file: %w", err)
	}
	oauth := map[string]json.RawMessage{}
	if raw, ok := root["claudeAiOauth"]; ok {
		if err := json.Unmarshal(raw, &oauth); err != nil {
			return false, fmt.Errorf("parse claudeAiOauth: %w", err)
		}
	}
	for key, v := range map[string]string{"accessToken": access, "refreshToken": refresh} {
		enc, err := json.Marshal(v)
		if err != nil {
			return false, fmt.Errorf("encode %s: %w", key, err)
		}
		oauth[key] = enc
	}
	oauth["expiresAt"] = json.RawMessage(strconv.FormatInt(expMs, 10))
	enc, err := json.Marshal(oauth)
	if err != nil {
		return false, fmt.Errorf("encode claudeAiOauth: %w", err)
	}
	root["claudeAiOauth"] = enc

	out, err := json.MarshalIndent(root, "", "  ")
	if err != nil {
		return false, fmt.Errorf("encode credentials: %w", err)
	}
	if err := hardening.WriteFileAtomic(s.path, out, 0o600); err != nil {
		return false, fmt.Errorf("write credentials file: %w", err)
	}
	return true, nil
}

func (s *credStore) readCreds() (oauthCreds, error) {
	if s.path == "" {
		return oauthCreds{}, errors.New("empty credentials path")
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return oauthCreds{}, fmt.Errorf("read credentials file: %w", err)
	}
	return parseCreds(data)
}

func parseCreds(data []byte) (oauthCreds, error) {
	var c struct {
		ClaudeAiOauth struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			ExpiresAt    int64  `json:"expiresAt"`
		} `json:"claudeAiOauth"`
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return oauthCreds{}, fmt.Errorf("parse credentials file: %w", err)
	}
	return oauthCreds{
		AccessToken:  c.ClaudeAiOauth.AccessToken,
		RefreshToken: c.ClaudeAiOauth.RefreshToken,
		ExpiresAt:    c.ClaudeAiOauth.ExpiresAt,
	}, nil
}

func (s *credStore) expiringSoon(expMs int64) bool {
	if expMs <= 0 {
		return false // unknown expiry: leave it to the on-401 path
	}
	return msToTime(expMs).Sub(s.now()) < refreshMargin
}

func (s *credStore) expired(expMs int64) bool {
	if expMs <= 0 {
		return false
	}
	return !s.now().Before(msToTime(expMs))
}

func msToTime(ms int64) time.Time {
	if ms <= 0 {
		return time.Time{}
	}
	return time.UnixMilli(ms)
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
