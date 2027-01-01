// Package immich picks random pictures and videos from an Immich photo library.
// It only reads: the API key needs the permissions asset.read and asset.view.
package immich

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg" // previews are JPEG by default
	_ "image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	_ "golang.org/x/image/webp" // or WebP, when the server is set up so

	"github.com/semelyanov86/clock/internal/clip"
	"github.com/semelyanov86/clock/internal/hardening"
	"github.com/semelyanov86/clock/internal/model"
)

const (
	maxResponseBytes = 1 << 20
	maxPreviewBytes  = 16 << 20
	// maxPreviewPixels rejects a picture that would take too much memory to
	// decode; Immich previews have about 3 megapixels.
	maxPreviewPixels = 40_000_000

	typeImage = "IMAGE"
	typeVideo = "VIDEO"
)

var errNoAssets = errors.New("the library has no matching asset")

// ClipEncoder turns part of the video at url into an animated WebP of the given
// size.
type ClipEncoder interface {
	Encode(ctx context.Context, url string, start time.Duration, box image.Point) ([]byte, error)
}

// Client reads one Immich server with an API key.
type Client struct {
	api   string
	key   string
	httpc *http.Client
	log   *slog.Logger

	// Videos are picked with videoChance percent; encoder nil means never. box
	// maps the size of a video to the size it has on the screen.
	encoder     ClipEncoder
	videoChance int
	box         func(image.Point) image.Point
}

// Option customises a Client.
type Option func(*Client)

// WithLogger sets the logger for videos that could not be converted.
func WithLogger(l *slog.Logger) Option { return func(c *Client) { c.log = l } }

// WithVideos lets chance percent of the picks be videos, converted by enc to
// the size box gives for them.
func WithVideos(enc ClipEncoder, chance int, box func(image.Point) image.Point) Option {
	return func(c *Client) { c.encoder, c.videoChance, c.box = enc, chance, box }
}

// New returns a client for the Immich server at the given base URL, with or
// without its /api suffix. timeout bounds each API request.
func New(server, key string, timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		api:   strings.TrimSuffix(strings.TrimRight(server, "/"), "/api") + "/api",
		key:   key,
		httpc: &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
		log:   slog.New(slog.DiscardHandler),
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// asset is the part of an Immich asset the client uses. Duration is in
// milliseconds; older servers send a string, which counts as unknown.
type asset struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Duration any    `json:"duration"`
}

func (a asset) duration() time.Duration {
	ms, ok := a.Duration.(float64)
	if !ok || ms <= 0 {
		return 0
	}
	return time.Duration(ms) * time.Millisecond
}

// Random returns a random picture or video from the timeline. A video that
// cannot be converted is returned as its still preview.
func (c *Client) Random(ctx context.Context) (model.Photo, error) {
	a, err := c.pick(ctx)
	if err != nil {
		return model.Photo{}, fmt.Errorf("pick immich asset: %w", err)
	}
	still, err := c.preview(ctx, a.ID)
	if err != nil {
		return model.Photo{}, fmt.Errorf("immich preview: %w", err)
	}
	photo := model.Photo{Image: still}
	if a.Type == typeVideo && c.encoder != nil {
		data, err := c.clip(ctx, a, still.Bounds().Size())
		switch {
		case err == nil:
			photo.Clip = data
		case ctx.Err() != nil:
			return model.Photo{}, fmt.Errorf("immich video: %w", err)
		default:
			c.log.Warn("convert immich video; showing its still instead", "asset", a.ID, "err", err)
		}
	}
	return photo, nil
}

// pick chooses a random asset; a library without videos yields a picture.
func (c *Client) pick(ctx context.Context) (asset, error) {
	if c.encoder != nil && rand.IntN(100) < c.videoChance {
		a, err := c.random(ctx, typeVideo)
		if !errors.Is(err, errNoAssets) {
			return a, err
		}
	}
	return c.random(ctx, typeImage)
}

func (c *Client) random(ctx context.Context, kind string) (asset, error) {
	query, err := json.Marshal(map[string]any{"size": 1, "type": kind, "visibility": "timeline"})
	if err != nil {
		return asset{}, fmt.Errorf("encode search: %w", err)
	}
	raw, err := c.do(ctx, http.MethodPost, "/search/random", query, maxResponseBytes)
	if err != nil {
		return asset{}, err
	}
	var found []asset
	if err := json.Unmarshal(raw, &found); err != nil {
		return asset{}, fmt.Errorf("decode search result: %w", err)
	}
	if len(found) == 0 || found[0].ID == "" {
		return asset{}, fmt.Errorf("%w of type %s", errNoAssets, kind)
	}
	return found[0], nil
}

// preview downloads the asset's large preview, which Immich stores upright.
func (c *Client) preview(ctx context.Context, id string) (image.Image, error) {
	raw, err := c.do(ctx, http.MethodGet, "/assets/"+url.PathEscape(id)+"/thumbnail?size=preview", nil, maxPreviewBytes)
	if err != nil {
		return nil, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode preview: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPreviewPixels/cfg.Height {
		return nil, fmt.Errorf("unusable preview size %d×%d", cfg.Width, cfg.Height)
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("decode preview: %w", err)
	}
	return img, nil
}

// clip converts a random stretch of the video.
func (c *Client) clip(ctx context.Context, a asset, size image.Point) ([]byte, error) {
	src, stop, err := c.serveVideo(a.ID)
	if err != nil {
		return nil, err
	}
	defer stop()
	var start time.Duration
	if spare := a.duration() - clip.Length; spare > 0 {
		start = rand.N(spare)
	}
	return c.encoder.Encode(ctx, src, start, c.box(size))
}

// do sends one API request and returns the body of a 2xx answer.
func (c *Client) do(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("build immich request")
	}
	req.Header.Set("x-api-key", c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, hardening.StripURL(err)
	}
	if resp.StatusCode/100 != 2 {
		return nil, statusError(resp)
	}
	return hardening.ReadBody(resp.Body, limit)
}

// statusError describes a rejected request. Immich names a permission the key
// lacks in the message, so a short form of it is kept.
func statusError(resp *http.Response) error {
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
	err = errors.Join(err, resp.Body.Close())
	var body struct {
		Message string `json:"message"`
	}
	if jerr := json.Unmarshal(raw, &body); err != nil || jerr != nil || body.Message == "" {
		return fmt.Errorf("http %d", resp.StatusCode)
	}
	return fmt.Errorf("http %d: %s", resp.StatusCode, hardening.Summarize(body.Message, 120))
}
