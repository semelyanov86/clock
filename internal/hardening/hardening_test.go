package hardening

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCheckExternalURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		url     string
		wantErr bool
	}{
		{name: "https", url: "https://tradernet.com/api"},
		{name: "http loopback ip", url: "http://127.0.0.1:8080/api"},
		{name: "http ipv6 loopback", url: "http://[::1]:8080/api"},
		{name: "http localhost", url: "http://localhost:9/x"},
		{name: "http remote", url: "http://tradernet.com/api", wantErr: true},
		{name: "http lan", url: "http://192.168.1.10/api", wantErr: true},
		{name: "ftp", url: "ftp://example.com/x", wantErr: true},
		{name: "no host", url: "https:///path", wantErr: true},
		{name: "embedded credentials", url: "https://user:pw@example.com/", wantErr: true},
		{name: "garbage", url: "://", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := CheckExternalURL(tt.url); (err != nil) != tt.wantErr {
				t.Errorf("CheckExternalURL(%q) error = %v, wantErr %v", tt.url, err, tt.wantErr)
			}
		})
	}
}

func TestNoRedirectKeepsPostAndBodyAtOrigin(t *testing.T) {
	t.Parallel()
	var leaked int
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leaked++ }))
	defer target.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	c := &http.Client{CheckRedirect: NoRedirect, Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, origin.URL, strings.NewReader("password=secret"))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if _, err := ReadBody(resp.Body, 1<<10); err != nil {
		t.Fatalf("ReadBody: %v", err)
	}
	if resp.StatusCode != http.StatusTemporaryRedirect {
		t.Errorf("status = %d, want 307 returned as-is", resp.StatusCode)
	}
	if leaked != 0 {
		t.Errorf("redirect target received %d requests, want 0", leaked)
	}
}

type errCloser struct {
	io.Reader
	closeErr error
}

func (e errCloser) Close() error { return e.closeErr }

type failingReader struct{ data string }

func (f *failingReader) Read(p []byte) (int, error) {
	if f.data == "" {
		return 0, errors.New("connection reset")
	}
	n := copy(p, f.data)
	f.data = f.data[n:]
	return n, nil
}

func TestReadBody(t *testing.T) {
	t.Parallel()
	closeFail := errors.New("close failed")
	tests := []struct {
		name    string
		body    io.ReadCloser
		limit   int64
		want    string
		wantErr error
		anyErr  bool
	}{
		{name: "within limit", body: errCloser{Reader: strings.NewReader("hello")}, limit: 5, want: "hello"},
		{name: "over limit", body: errCloser{Reader: strings.NewReader("hello!")}, limit: 5, wantErr: ErrBodyTooLarge},
		{name: "read error after complete json", body: errCloser{Reader: &failingReader{data: `{"ok":true}`}}, limit: 100, anyErr: true},
		{name: "close error reported", body: errCloser{Reader: strings.NewReader("x"), closeErr: closeFail}, limit: 5, wantErr: closeFail},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadBody(tt.body, tt.limit)
			switch {
			case tt.wantErr != nil:
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				if got != nil {
					t.Errorf("data = %q, want nil on error", got)
				}
			case tt.anyErr:
				if err == nil {
					t.Fatalf("err = nil, want a read error")
				}
			default:
				if err != nil || string(got) != tt.want {
					t.Fatalf("ReadBody = %q, %v; want %q", got, err, tt.want)
				}
			}
		})
	}
}

func TestStripURLRemovesQuery(t *testing.T) {
	t.Parallel()
	c := &http.Client{Timeout: time.Second}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://127.0.0.1:1/forecast?latitude=53.5511&longitude=9.9937", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Skip("port 1 unexpectedly accepted a connection")
	}
	stripped := StripURL(err)
	if strings.Contains(stripped.Error(), "53.5511") || strings.Contains(stripped.Error(), "latitude") {
		t.Errorf("StripURL kept the query: %v", stripped)
	}
	if !strings.Contains(err.Error(), "53.5511") {
		t.Fatalf("precondition: original error should contain the URL, got %v", err)
	}
	if StripURL(nil) != nil {
		t.Error("StripURL(nil) != nil")
	}
	plain := errors.New("plain")
	if !errors.Is(StripURL(plain), plain) {
		t.Error("StripURL changed a non-url error")
	}
}

func TestChildEnvDropsServiceSecrets(t *testing.T) {
	t.Parallel()
	environ := []string{
		"HOME=/home/u", "PATH=/usr/bin", "LANG=C.UTF-8", "LC_ALL=C",
		"XDG_CONFIG_HOME=/home/u/.config", "CODEX_HOME=/home/u/.codex",
		"TRADENET_PRIVATE_KEY=marker-secret", "TRADENET_PUBLIC_KEY=marker-public", "FAVQS_API_TOKEN=marker-token",
		"CLAUDE_CREDENTIALS_PATH=/x", "DIVOOM_DEVICE_HOST=10.0.0.2", "INVOCATION_ID=abc",
		"https_proxy=http://proxy:3128", "malformed",
	}
	got := strings.Join(ChildEnv(environ, "CODEX_"), "\n")
	for _, want := range []string{"HOME=/home/u", "PATH=/usr/bin", "LANG=C.UTF-8", "LC_ALL=C", "XDG_CONFIG_HOME=", "CODEX_HOME=", "https_proxy="} {
		if !strings.Contains(got, want) {
			t.Errorf("ChildEnv dropped %q", want)
		}
	}
	for _, leak := range []string{"marker-secret", "marker-public", "marker-token", "CLAUDE_CREDENTIALS_PATH", "DIVOOM_", "INVOCATION_ID", "malformed"} {
		if strings.Contains(got, leak) {
			t.Errorf("ChildEnv leaked %q", leak)
		}
	}
}

func TestSummarizeMasksSecrets(t *testing.T) {
	t.Parallel()
	in := "error: 401 Unauthorized\n  Authorization: Bearer abcDEF123456789 token=tok-marker-1 " +
		`{"refresh_token":"rt-marker-2"} sid=sid-marker-3 key ` + strings.Repeat("Z", 40) + " not logged in"
	got := Summarize(in, 0)
	for _, leak := range []string{"abcDEF123456789", "tok-marker-1", "rt-marker-2", "sid-marker-3", strings.Repeat("Z", 40)} {
		if strings.Contains(got, leak) {
			t.Errorf("Summarize leaked %q: %s", leak, got)
		}
	}
	for _, keep := range []string{"401 Unauthorized", "not logged in"} {
		if !strings.Contains(got, keep) {
			t.Errorf("Summarize dropped %q: %s", keep, got)
		}
	}
	if strings.Contains(got, "\n") {
		t.Error("Summarize kept a newline")
	}
	if short := Summarize(strings.Repeat("я", 300), 10); short != strings.Repeat("я", 10)+"…" {
		t.Errorf("Summarize truncation = %q", short)
	}
}

func TestWriteFileAtomicCreatesPrivateFileAndReplacesWideOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "preview.jpg")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil { // explicit: defeat the umask
		t.Fatal(err)
	}
	if err := WriteFileAtomic(path, []byte("new"), 0o600); err != nil {
		t.Fatalf("WriteFileAtomic: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perm = %o, want 600", perm)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "new" {
		t.Fatalf("content = %q, %v", data, err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("leftover files: %v", entries)
	}

	fresh := filepath.Join(dir, "fresh.bin")
	if err := WriteFileAtomic(fresh, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(fresh); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("fresh file perm = %v, %v", info.Mode().Perm(), err)
	}
}

func TestWriteFileAtomicMissingDir(t *testing.T) {
	t.Parallel()
	err := WriteFileAtomic(filepath.Join(t.TempDir(), "missing", "f"), []byte("x"), 0o600)
	if err == nil {
		t.Fatal("expected an error for a missing directory")
	}
}
