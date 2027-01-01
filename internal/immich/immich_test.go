package immich

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testKey = "secret-immich-key"

// library is a fake Immich server. pictures and videos are the search results.
type library struct {
	pictures, videos string
	previewStatus    int
	playbackStatus   int
}

const videoBytes = "0123456789abcdef"

func (l library) start(t *testing.T) *httptest.Server {
	t.Helper()
	var preview bytes.Buffer
	if err := jpeg.Encode(&preview, image.NewRGBA(image.Rect(0, 0, 60, 40)), nil); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/search/random", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Size             int
			Type, Visibility string
		}
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.Size != 1 || q.Visibility != "timeline" {
			t.Errorf("search query = %+v, %v", q, err)
		}
		answer := l.pictures
		if q.Type == typeVideo {
			answer = l.videos
		}
		_, _ = io.WriteString(w, answer)
	})
	mux.HandleFunc("GET /api/assets/{id}/thumbnail", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("size") != "preview" {
			t.Errorf("thumbnail query = %q", r.URL.RawQuery)
		}
		if l.previewStatus != 0 {
			w.WriteHeader(l.previewStatus)
			_, _ = io.WriteString(w, `{"message":"Missing required permission: asset.view"}`)
			return
		}
		_, _ = w.Write(preview.Bytes())
	})
	mux.HandleFunc("GET /api/assets/{id}/video/playback", func(w http.ResponseWriter, r *http.Request) {
		if l.playbackStatus != 0 {
			w.Header().Set("Location", "https://elsewhere.example.test/")
			w.WriteHeader(l.playbackStatus)
			return
		}
		http.ServeContent(w, r, "v.mp4", time.Time{}, strings.NewReader(videoBytes))
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != testKey {
			t.Errorf("%s without the api key", r.URL.Path)
		}
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// fakeEncoder reads part of the offered video, as ffmpeg does.
type fakeEncoder struct {
	err    error
	url    string
	status int
	read   string
	start  time.Duration
	box    image.Point
}

func (f *fakeEncoder) Encode(ctx context.Context, url string, start time.Duration, box image.Point) ([]byte, error) {
	f.url, f.start, f.box = url, start, box
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Range", "bytes=4-7")
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	f.status, f.read = resp.StatusCode, string(body)
	if f.err != nil {
		err = f.err
	}
	return []byte("clip"), err
}

func double(p image.Point) image.Point { return p.Mul(2) }

const (
	onePicture = `[{"id":"pic-1","type":"IMAGE","duration":null}]`
	oneVideo   = `[{"id":"vid-1","type":"VIDEO","duration":65000}]`
)

func TestRandomPicture(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"", "/", "/api", "/api/"} {
		srv := library{pictures: onePicture}.start(t)
		p, err := New(srv.URL+suffix, testKey, time.Second).Random(t.Context())
		if err != nil {
			t.Fatalf("%q: %v", suffix, err)
		}
		if !p.Available() || p.Image.Bounds().Size() != image.Pt(60, 40) || p.Clip != nil {
			t.Errorf("%q: photo = %v, clip %q", suffix, p.Image.Bounds(), p.Clip)
		}
	}
}

func TestRandomVideo(t *testing.T) {
	t.Parallel()
	srv := library{videos: oneVideo}.start(t)
	enc := &fakeEncoder{}
	p, err := New(srv.URL, testKey, time.Second, WithVideos(enc, 100, double)).Random(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if string(p.Clip) != "clip" || !p.Available() {
		t.Errorf("clip = %q, still available = %v", p.Clip, p.Available())
	}
	// ffmpeg gets a loopback URL that serves ranges and does not name the key.
	if !strings.HasPrefix(enc.url, "http://127.0.0.1:") || strings.Contains(enc.url, testKey) || strings.Contains(enc.url, "vid-1") {
		t.Errorf("encoder url = %q", enc.url)
	}
	if enc.status != http.StatusPartialContent || enc.read != videoBytes[4:8] {
		t.Errorf("range read = %d %q", enc.status, enc.read)
	}
	if enc.start < 0 || enc.start > time.Minute || enc.box != image.Pt(120, 80) {
		t.Errorf("start %v box %v", enc.start, enc.box)
	}
	// The proxy is gone once the clip is made.
	if resp, err := http.Get(enc.url); err == nil {
		_ = resp.Body.Close()
		t.Error("the video is still served after the conversion")
	}
}

func TestVideoFallsBackToAStill(t *testing.T) {
	t.Parallel()
	srv := library{videos: oneVideo}.start(t)
	enc := &fakeEncoder{err: errors.New("damaged")}
	p, err := New(srv.URL, testKey, time.Second, WithVideos(enc, 100, double)).Random(t.Context())
	if err != nil || !p.Available() || len(p.Clip) != 0 {
		t.Errorf("available %v clip %q err %v, want the still alone", p.Available(), p.Clip, err)
	}

	// Without any video in the library a picture is picked.
	srv = library{videos: `[]`, pictures: onePicture}.start(t)
	p, err = New(srv.URL, testKey, time.Second, WithVideos(&fakeEncoder{}, 100, double)).Random(t.Context())
	if err != nil || !p.Available() || len(p.Clip) != 0 {
		t.Errorf("library without videos: available %v clip %q err %v", p.Available(), p.Clip, err)
	}
}

// TestProxyRefusesRedirects: ffmpeg would follow one away from the library.
func TestProxyRefusesRedirects(t *testing.T) {
	t.Parallel()
	srv := library{videos: oneVideo, playbackStatus: http.StatusFound}.start(t)
	enc := &fakeEncoder{}
	if _, err := New(srv.URL, testKey, time.Second, WithVideos(enc, 100, double)).Random(t.Context()); err != nil {
		t.Fatal(err)
	}
	if enc.status != http.StatusBadGateway {
		t.Errorf("proxied redirect = %d, want 502", enc.status)
	}
}

func TestRandomErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		lib  library
		want string
	}{
		{"empty library", library{pictures: `[]`}, "no matching asset"},
		{"not json", library{pictures: `<html>`}, "decode search result"},
		{"missing permission", library{pictures: onePicture, previewStatus: http.StatusForbidden},
			"http 403: Missing required permission: asset.view"},
		{"no message", library{pictures: onePicture, previewStatus: http.StatusFound}, "http 302"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := tt.lib.start(t)
			_, err := New(srv.URL, testKey, time.Second).Random(t.Context())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
			if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), srv.URL) {
				t.Errorf("error leaks the key or the server: %v", err)
			}
		})
	}
}

func TestAssetDuration(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]time.Duration{
		`{"duration":1500}`: 1500 * time.Millisecond, `{"duration":null}`: 0, `{"duration":"0:00:12.5"}`: 0, `{"duration":-1}`: 0, `{}`: 0,
	} {
		var a asset
		if err := json.Unmarshal([]byte(raw), &a); err != nil || a.duration() != want {
			t.Errorf("%s = %v, %v; want %v", raw, a.duration(), err, want)
		}
	}
}
