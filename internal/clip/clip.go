// Package clip turns a few seconds of a video into a small silent animated WebP
// with the ffmpeg command-line tool. The Times Frame plays no video files, but
// it animates a WebP image element of at most 500 KiB.
package clip

import (
	"context"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
)

const (
	// Length is how much of a video one clip shows; the device loops it.
	Length = 5 * time.Second
	// MaxBytes keeps a clip below the device's 500 KiB limit for one element.
	MaxBytes = 490 * 1024

	frameRate = 8
	// maxStderrBytes caps the diagnostics kept from one ffmpeg run.
	maxStderrBytes = 16 << 10
	// waitDelay bounds the wait for ffmpeg's pipes after it was killed.
	waitDelay = 2 * time.Second
)

// ErrTooLarge reports a clip that stays over MaxBytes at the lowest quality.
var ErrTooLarge = errors.New("clip exceeds the device limit at every quality")

// step is one rung of the quality ladder: the pixels per frame and the WebP
// quality. The device scales the element up to its box, so a smaller frame only
// looks softer.
type step struct {
	pixels  float64
	quality int
}

// ladder goes from the best look to the smallest file; most clips fit within
// the first two steps.
var ladder = []step{{370_000, 40}, {370_000, 20}, {256_000, 20}, {256_000, 5}, {130_000, 5}}

// Encoder runs ffmpeg.
type Encoder struct {
	binary string
}

// New returns an encoder that runs the given ffmpeg binary.
func New(binary string) *Encoder { return &Encoder{binary: binary} }

// Encode reads Length of the video at url from start on and returns it as an
// animated WebP that fills a box of the given size (cropping what sticks out).
// A video with decoding errors in that stretch is an error.
func (e *Encoder) Encode(ctx context.Context, url string, start time.Duration, box image.Point) (_ []byte, err error) {
	if box.X <= 0 || box.Y <= 0 {
		return nil, fmt.Errorf("invalid clip box %v", box)
	}
	dir, err := os.MkdirTemp("", "clock-clip-")
	if err != nil {
		return nil, fmt.Errorf("create clip directory: %w", err)
	}
	defer func() {
		if rerr := os.RemoveAll(dir); rerr != nil && err == nil {
			err = fmt.Errorf("remove clip directory: %w", rerr)
		}
	}()

	// The source is read and decoded once; the ladder then works on a short
	// lossless copy. Light denoising saves far more bytes than it costs detail.
	segment := filepath.Join(dir, "segment.mkv")
	size := frameSize(box, ladder[0].pixels)
	err = e.run(ctx,
		"-xerror", "-protocol_whitelist", "http,tcp",
		"-ss", seconds(start), "-t", seconds(Length), "-i", url,
		"-map", "0:v:0", "-an", "-sn", "-dn",
		"-vf", fmt.Sprintf("fps=%d,scale=%d:%d:force_original_aspect_ratio=increase,crop=%d:%d,setsar=1,hqdn3d=8:6:12:9",
			frameRate, size.X, size.Y, size.X, size.Y),
		"-c:v", "ffv1", segment)
	if err != nil {
		return nil, fmt.Errorf("read video: %w", err)
	}

	out := filepath.Join(dir, "clip.webp")
	for _, s := range ladder {
		size := frameSize(box, s.pixels)
		err := e.run(ctx, "-i", segment,
			"-vf", fmt.Sprintf("scale=%d:%d", size.X, size.Y),
			"-c:v", "libwebp_anim", "-quality", strconv.Itoa(s.quality), "-compression_level", "4",
			"-loop", "0", out)
		if err != nil {
			return nil, fmt.Errorf("encode webp: %w", err)
		}
		info, err := os.Stat(out)
		if err != nil {
			return nil, fmt.Errorf("check clip: %w", err)
		}
		if info.Size() == 0 {
			return nil, errors.New("ffmpeg wrote an empty clip")
		}
		if info.Size() <= MaxBytes {
			data, err := os.ReadFile(out)
			if err != nil {
				return nil, fmt.Errorf("read clip: %w", err)
			}
			return data, nil
		}
	}
	return nil, ErrTooLarge
}

// run executes ffmpeg once. Its error carries a short redacted diagnostic.
func (e *Encoder) run(ctx context.Context, args ...string) error {
	args = append([]string{"-nostdin", "-hide_banner", "-v", "error", "-y", "-threads", "2"}, args...)
	cmd := exec.CommandContext(ctx, e.binary, args...)
	cmd.Env = hardening.ChildEnv(os.Environ())
	stderr := &head{limit: maxStderrBytes}
	cmd.Stderr = stderr
	cmd.WaitDelay = waitDelay
	reap := hardening.IsolateProcessGroup(cmd)

	err := cmd.Run()
	reapErr := reap()
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("ffmpeg: %w", ctxErr)
	}
	if err != nil {
		if msg := hardening.Summarize(stderr.String(), 200); msg != "" {
			return fmt.Errorf("ffmpeg: %w: %s", err, msg)
		}
		return fmt.Errorf("ffmpeg: %w", err)
	}
	return reapErr
}

// frameSize scales box down to at most the given number of pixels, keeping its
// shape. Both sides are even, as video filters expect.
func frameSize(box image.Point, pixels float64) image.Point {
	scale := min(1, math.Sqrt(pixels/float64(box.X*box.Y)))
	even := func(v int) int { return max(2, int(math.Round(float64(v)*scale/2))*2) }
	return image.Pt(even(box.X), even(box.Y))
}

func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', 3, 64) }

// head keeps the first limit bytes written to it and drops the rest, so a
// damaged video cannot fill the memory with diagnostics.
type head struct {
	strings.Builder
	limit int
}

func (h *head) Write(p []byte) (int, error) {
	if room := h.limit - h.Len(); room > 0 {
		h.Builder.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}
