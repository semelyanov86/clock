//go:build unix

package clip

import (
	"bytes"
	"context"
	"errors"
	"image"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestFrameSize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		box    image.Point
		pixels float64
		want   image.Point
	}{
		{image.Pt(800, 1280), 370_000, image.Pt(480, 770)},
		{image.Pt(800, 1280), 256_000, image.Pt(400, 640)},
		{image.Pt(800, 450), 1_000_000, image.Pt(800, 450)}, // never enlarged
		{image.Pt(800, 3), 130_000, image.Pt(800, 4)},
	}
	for _, tt := range tests {
		if got := frameSize(tt.box, tt.pixels); got != tt.want {
			t.Errorf("frameSize(%v, %v) = %v, want %v", tt.box, tt.pixels, got, tt.want)
		}
	}
}

// fakeFFmpeg writes sizes[n] bytes on its n-th WebP run and logs its arguments.
func fakeFFmpeg(t *testing.T, script string) (bin, log string) {
	t.Helper()
	dir := t.TempDir()
	bin, log = filepath.Join(dir, "ffmpeg"), filepath.Join(dir, "log")
	body := "#!/bin/sh\nlog='" + log + "'\necho \"$*\" >>\"$log\"\nfor out; do :; done\nn=$(grep -c libwebp \"$log\")\n" + script
	if err := os.WriteFile(bin, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

func TestEncodeLowersTheQualityUntilItFits(t *testing.T) {
	t.Parallel()
	bin, log := fakeFFmpeg(t, `case $n in 0) echo x >"$out";; 1|2) head -c `+strconv.Itoa(MaxBytes+1)+` /dev/zero >"$out";; *) printf small >"$out";; esac`)
	got, err := New(bin).Encode(t.Context(), "http://127.0.0.1:1/v", 1500*time.Millisecond, image.Pt(800, 1280))
	if err != nil || string(got) != "small" {
		t.Fatalf("Encode = %q, %v", got, err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	runs := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(runs) != 4 { // one read, three encodings
		t.Fatalf("ffmpeg ran %d times:\n%s", len(runs), raw)
	}
	for _, want := range []string{"-xerror", "-protocol_whitelist http,tcp", "-ss 1.500 -t 5.000 -i http://127.0.0.1:1/v", "-an"} {
		if !strings.Contains(runs[0], want) {
			t.Errorf("read run lacks %q: %s", want, runs[0])
		}
	}
	if !strings.Contains(runs[3], "scale=400:640") || !strings.Contains(runs[3], "-quality 20") || !strings.Contains(runs[3], "-loop 0") {
		t.Errorf("third encoding = %s", runs[3])
	}
}

func TestEncodeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, script, want string
		is                 error
	}{
		{"always too large", `head -c ` + strconv.Itoa(MaxBytes+1) + ` /dev/zero >"$out"`, "", ErrTooLarge},
		{"damaged video", `echo "Invalid data found" >&2; exit 1`, "read video: ffmpeg: exit status 1: Invalid data found", nil},
		{"empty clip", `: >"$out"`, "empty clip", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bin, _ := fakeFFmpeg(t, tt.script)
			_, err := New(bin).Encode(t.Context(), "http://127.0.0.1:1/v", 0, image.Pt(800, 450))
			if err == nil || (tt.is != nil && !errors.Is(err, tt.is)) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v", err)
			}
		})
	}
	if _, err := New("ffmpeg").Encode(t.Context(), "x", 0, image.Point{}); err == nil {
		t.Error("an empty box was accepted")
	}
	bin, _ := fakeFFmpeg(t, "sleep 20")
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := New(bin).Encode(ctx, "http://127.0.0.1:1/v", 0, image.Pt(800, 450)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("cancelled run: %v", err)
	}
}

func TestHeadKeepsALimitedStart(t *testing.T) {
	t.Parallel()
	h := &head{limit: 5}
	for range 3 {
		if n, err := h.Write([]byte("abcd")); n != 4 || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if h.String() != "abcda" {
		t.Errorf("kept %q", h.String())
	}
}

// TestEncodeWithFFmpeg converts a generated video with the real tool.
func TestEncodeWithFFmpeg(t *testing.T) {
	t.Parallel()
	bin, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	src := filepath.Join(t.TempDir(), "src.mkv")
	if out, err := exec.Command(bin, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x240:rate=10:duration=2", "-c:v", "ffv1", src).CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot make the test video: %v: %s", err, out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, src) }))
	defer srv.Close()
	got, err := New(bin).Encode(t.Context(), srv.URL, 0, image.Pt(800, 600))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) > MaxBytes || !bytes.HasPrefix(got, []byte("RIFF")) || !bytes.Contains(got[:64], []byte("ANIM")) {
		t.Errorf("clip of %d bytes is not an animated WebP within the limit", len(got))
	}
}
