// Package hardening holds the small security and I/O guardrails shared by the
// service's adapters: a no-redirect HTTP policy, external URL validation,
// bounded response reads, a minimal environment for child CLI processes,
// redaction of third-party diagnostics, and atomic private file writes.
package hardening

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"
)

// ErrBodyTooLarge reports a response body longer than the caller's limit. The
// body is rejected instead of being parsed truncated.
var ErrBodyTooLarge = errors.New("response body exceeds size limit")

// NoRedirect is an http.Client CheckRedirect policy that never follows a
// redirect. The 3xx response is returned to the caller as-is, so the usual
// "unexpected status" handling rejects it. Every request this service sends
// either carries credentials (login, SID, bearer or refresh token) or a frame of
// account data, and none of the endpoints redirects legitimately.
func NoRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// CheckExternalURL validates the URL of an external provider that receives
// credentials. It requires https; plain http is accepted only for a loopback
// host (local test servers and proxies), never for a remote one.
func CheckExternalURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		// url.Parse quotes the whole input, credentials included; say only why.
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("malformed url: %w", ue.Err)
		}
		return errors.New("malformed url")
	}
	if u.Host == "" {
		return errors.New("url has no host")
	}
	if u.User != nil {
		return errors.New("url must not embed credentials")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if isLoopback(u.Hostname()) {
			return nil
		}
		return errors.New("plain http is allowed only for a loopback host; use https")
	default:
		return fmt.Errorf("unsupported scheme %q; use https", u.Scheme)
	}
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ReadBody reads the whole body, failing with ErrBodyTooLarge when it is longer
// than limit bytes, and closes it. A close failure is reported only when the
// read itself succeeded, so the primary cause is never masked.
func ReadBody(body io.ReadCloser, limit int64) (data []byte, err error) {
	defer func() {
		if cerr := body.Close(); cerr != nil && err == nil {
			data, err = nil, fmt.Errorf("close response body: %w", cerr)
		}
	}()
	data, err = io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read response body: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w (%d bytes)", ErrBodyTooLarge, limit)
	}
	return data, nil
}

// StripURL drops the request URL from a transport error. net/http wraps every
// client failure in *url.Error whose text embeds the full URL, which may carry
// location or other query parameters that do not belong in a journal. The
// underlying cause stays wrapped, so errors.Is still matches deadlines.
func StripURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s request: %w", ue.Op, ue.Err)
	}
	return err
}

// childEnvNames are the variables a child CLI may need regardless of provider:
// identity, locale, temp dir, CA bundles and proxies.
var childEnvNames = map[string]bool{
	"HOME": true, "PATH": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"LANG": true, "LANGUAGE": true, "TZ": true, "TMPDIR": true, "TERM": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true, "NODE_EXTRA_CA_CERTS": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "NO_PROXY": true, "ALL_PROXY": true,
	"http_proxy": true, "https_proxy": true, "no_proxy": true, "all_proxy": true,
	"DBUS_SESSION_BUS_ADDRESS": true,
}

// ChildEnv filters environ (as returned by os.Environ) down to what a child CLI
// needs: the common variables above, locale/XDG prefixes, and the provider's own
// prefixes (for example "CODEX_"). Everything else — notably this service's own
// configuration and secrets — is withheld from the child process.
func ChildEnv(environ []string, prefixes ...string) []string {
	prefixes = append([]string{"LC_", "XDG_"}, prefixes...)
	out := make([]string, 0, len(environ))
	for _, kv := range environ {
		name, _, ok := strings.Cut(kv, "=")
		if !ok || name == "" {
			continue
		}
		if childEnvNames[name] || hasAnyPrefix(name, prefixes) {
			out = append(out, kv)
		}
	}
	return out
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

var (
	bearerPattern = regexp.MustCompile(`(?i)\b(bearer|token|basic)\s+[A-Za-z0-9._~+/=-]{6,}`)
	keyValPattern = regexp.MustCompile(`(?i)\b(access_token|refresh_token|id_token|token|secret|password|passwd|api[_-]?key|apikey|authorization|sid|session(?:_id)?|cookie)("?\s*[:=]\s*"?)[^\s"',;&]+`)
	opaquePattern = regexp.MustCompile(`[A-Za-z0-9_\-+/=.]{32,}`)
)

// Summarize turns third-party diagnostic text (CLI stderr, RPC or API error
// messages) into one bounded line with likely secrets masked: bearer/basic
// credentials, key=value pairs with sensitive names and long opaque tokens. It
// keeps short human-readable causes such as "not logged in" visible for
// operators while bounding what reaches the journal.
func Summarize(s string, maxRunes int) string {
	s = strings.Join(strings.Fields(s), " ")
	s = bearerPattern.ReplaceAllString(s, "$1 <redacted>")
	s = keyValPattern.ReplaceAllString(s, "$1$2<redacted>")
	s = opaquePattern.ReplaceAllString(s, "<redacted>")
	if maxRunes > 0 && utf8.RuneCountInString(s) > maxRunes {
		runes := []rune(s)
		s = string(runes[:maxRunes]) + "…"
	}
	return s
}

// WriteFileAtomic writes data to a fresh temporary file in the target directory
// with mode perm, syncs it and renames it over path. A reader never sees a
// partial file, and an existing file's broader permissions are not inherited:
// the rename replaces its inode with the private one.
func WriteFileAtomic(path string, data []byte, perm os.FileMode) (err error) {
	dir, base := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, "."+base+".*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpName := tmp.Name()
	defer func() {
		if err != nil {
			// The temp file is ours and incomplete; a failed removal leaves only a
			// hidden *.tmp file behind, so it is reported alongside the cause.
			if rerr := os.Remove(tmpName); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("remove temp file: %w", rerr))
			}
		}
	}()

	if err := tmp.Chmod(perm); err != nil {
		return errors.Join(fmt.Errorf("chmod temp file: %w", err), closeErr(tmp))
	}
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(fmt.Errorf("write temp file: %w", err), closeErr(tmp))
	}
	if err := tmp.Sync(); err != nil {
		return errors.Join(fmt.Errorf("sync temp file: %w", err), closeErr(tmp))
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}

func closeErr(f *os.File) error {
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	return nil
}
