// Package divoom is a LAN HTTP client for a Divoom Times Frame device. It mirrors
// the firmware-strict wire format used by the reference MCP server: JSON commands
// on /divoom_api and a two-part multipart body (JSON part first, single file
// second, per-part Content-Length, CRLF, unquoted boundary) for file uploads.
package divoom

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/semelyanov86/clock/internal/hardening"
)

const (
	endpointAPI       = "/divoom_api"
	endpointCreate    = "/create_local_clock"
	endpointReplaceBg = "/replace_clock_dial_bg"
	endpointPatch     = "/patch_local_clock"

	boundaryCreate    = "----GoDivoomCreateClockBoundary7YA4YWxkTrZu0gW"
	boundaryReplaceBg = "----GoDivoomReplaceBgBoundary7YA4YWxkTrZu0gW"
	boundaryPatch     = "----GoDivoomPatchClockBoundary7YA4YWxkTrZu0gW"

	// maxBackgroundBytes mirrors DIVOOM_REPLACE_DIAL_BG_MAX_FILE_BYTES.
	maxBackgroundBytes = 500 * 1024

	// maxResponseBytes caps one device answer.
	maxResponseBytes = 4 << 20
)

// Client talks to a single device over HTTP.
type Client struct {
	baseURL string
	httpc   *http.Client
}

// Option customises a Client.
type Option func(*Client)

// WithHTTPClient overrides the underlying HTTP client (used in tests).
func WithHTTPClient(h *http.Client) Option {
	return func(c *Client) { c.httpc = h }
}

// WithBaseURL overrides the device base URL (used in tests).
func WithBaseURL(u string) Option {
	return func(c *Client) { c.baseURL = u }
}

// New returns a client for the device at host:port with the given per-request
// timeout.
func New(host string, port int, timeout time.Duration, opts ...Option) *Client {
	c := &Client{
		baseURL: fmt.Sprintf("http://%s:%d", host, port),
		// The device never redirects; following one would send frames elsewhere.
		httpc: &http.Client{Timeout: timeout, CheckRedirect: hardening.NoRedirect},
	}
	for _, o := range opts {
		o(c)
	}
	return c
}

// apiResponse is the common answer envelope. Pointers tell a missing field
// apart from a zero: an answer without ReturnCode is not a confirmation, and a
// missing ClockId or Brightness is not a valid 0.
type apiResponse struct {
	ReturnCode    *int   `json:"ReturnCode"`
	ReturnMessage string `json:"ReturnMessage"`
	ClockID       *int   `json:"ClockId"`
	Brightness    *int   `json:"Brightness"`
}

// ClockItem is one element of a dial's ItemList (for example the native clock
// layer, disp 4). Field order follows the JSON names alphabetically, so the
// encoded item is byte-identical to the map the firmware was verified with.
type ClockItem struct {
	Alig      int    `json:"alig"` // 3 centre, 4 left, 5 right
	Angle     int    `json:"angle"`
	Animation int    `json:"animation"`
	Color1    string `json:"color_1"`
	Color2    string `json:"color_2"`
	Disp      int    `json:"disp"`
	Font      int    `json:"font"`
	H         int    `json:"h"`
	Hier      int    `json:"hier"` // 0, 1 or 2
	ImageAddr string `json:"image_addr"`
	ImageID   int    `json:"image_id"`
	ItemID    string `json:"item_id"`
	Sep       int    `json:"sep"`
	Size      int    `json:"size"`
	Transp    int    `json:"transp"` // 100 = visible
	W         int    `json:"w"`
	X         int    `json:"x"`
	Y         int    `json:"y"`
}

// Command payloads. Fields are declared in alphabetical JSON order so every
// request is byte-identical to the previously verified map encoding.
type (
	plainCmd struct {
		Command    string `json:"Command"`
		ReturnCode int    `json:"ReturnCode"`
	}
	selectCmd struct {
		ClockID    int    `json:"ClockId"`
		Command    string `json:"Command"`
		ReturnCode int    `json:"ReturnCode"`
	}
	brightnessCmd struct {
		Brightness int    `json:"Brightness"`
		Command    string `json:"Command"`
		ReturnCode int    `json:"ReturnCode"`
	}
	screenCmd struct {
		Command    string `json:"Command"`
		OnOff      int    `json:"OnOff"`
		ReturnCode int    `json:"ReturnCode"`
	}
	ambientCmd struct {
		Brightness   int    `json:"Brightness"`
		Color        string `json:"Color"`
		ColorCycle   int    `json:"ColorCycle"`
		Command      string `json:"Command"`
		EqOnOff      int    `json:"EqOnOff"`
		ReturnCode   int    `json:"ReturnCode"`
		SelectEffect int    `json:"SelectEffect"`
	}
	createMeta struct {
		ClockName  string      `json:"ClockName"`
		Command    string      `json:"Command"`
		DialAssets string      `json:"DialAssets"`
		ItemIDList []string    `json:"ItemIdList"`
		ItemList   []ClockItem `json:"ItemList"`
		ReturnCode int         `json:"ReturnCode"`
	}
	// dialMeta targets either a dial id or (UseCurrentDisplayClock) the dial on
	// screen; exactly one of the two is encoded.
	dialMeta struct {
		ClockID                int    `json:"ClockId,omitempty"`
		Command                string `json:"Command"`
		ReturnCode             int    `json:"ReturnCode"`
		UseCurrentDisplayClock int    `json:"UseCurrentDisplayClock,omitempty"`
	}
	bundlePatchMeta struct {
		ClockID       int         `json:"ClockId"`
		Command       string      `json:"Command"`
		DialAssets    string      `json:"DialAssets"`
		ItemPatchList []ItemPatch `json:"ItemPatchList"`
		ReturnCode    int         `json:"ReturnCode"`
	}
)

// ItemPatch changes some fields of the dial item at Index, its place in the
// dial's ItemList.
type ItemPatch struct {
	Index int        `json:"index"`
	Patch ItemFields `json:"patch"`
}

// ItemFields are the item fields a patch sets: always the geometry, and the
// text size or the image (a file name inside the Bundle) when given.
type ItemFields struct {
	BundleImage string `json:"bundle_image,omitempty"`
	H           int    `json:"h"`
	Size        int    `json:"size,omitempty"`
	W           int    `json:"w"`
	X           int    `json:"x"`
	Y           int    `json:"y"`
}

// Bundle is a dial background together with one image element. The element may
// be an animated WebP, which the device plays in a loop (an animated background
// stays still). An item refers to it by Name.
type Bundle struct {
	Background []byte
	Name       string
	Image      []byte
}

// archive packs the bundle as the clock_bg.tar.gz the firmware expects.
func (b Bundle) archive() ([]byte, error) {
	if err := validateBackground(b.Background); err != nil {
		return nil, err
	}
	if err := validateBackground(b.Image); err != nil { // same formats and limit
		return nil, fmt.Errorf("bundle element %q: %w", b.Name, err)
	}
	var out bytes.Buffer
	zw, err := gzip.NewWriterLevel(&out, gzip.BestSpeed) // the images are compressed already
	if err != nil {
		return nil, fmt.Errorf("start bundle: %w", err)
	}
	tw := tar.NewWriter(zw)
	for _, f := range []struct {
		name string
		data []byte
	}{{"clock_bg.jpg", b.Background}, {b.Name, b.Image}} {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: f.name, Mode: 0o644, Size: int64(len(f.data)), Format: tar.FormatUSTAR}
		if err := tw.WriteHeader(h); err != nil {
			return nil, fmt.Errorf("pack %s: %w", f.name, err)
		}
		if _, err := tw.Write(f.data); err != nil {
			return nil, fmt.Errorf("pack %s: %w", f.name, err)
		}
	}
	if err := errors.Join(tw.Close(), zw.Close()); err != nil {
		return nil, fmt.Errorf("finish bundle: %w", err)
	}
	return out.Bytes(), nil
}

// Glow modes for AmbientLight.SelectEffect, verified visually on a Times Frame.
// The firmware silently stores a value outside 0–7 as 0 (bottom-only), so
// callers must keep SelectEffect in range rather than rely on an error.
const (
	AmbientEffectBottomOnly = 0 // only the lower part of the strip, static
	AmbientEffectSolid      = 1 // whole strip, static
	AmbientEffectWaveUp     = 2 // wave travelling bottom to top
	AmbientEffectBreathe    = 3 // slow shimmer
	AmbientEffectFlicker    = 4 // shimmer, noticeably busier than breathe
	AmbientEffectRunnerDown = 5 // small runner moving top to bottom
	AmbientEffectFadeInOut  = 6 // whole strip fading in and out
	AmbientEffectStatic     = 7 // whole strip, no animation (looks like solid)

	// AmbientEffectMax is the highest value the firmware accepts.
	AmbientEffectMax = AmbientEffectStatic
)

// AmbientLight is the state of the vertical RGB strip on the side of the case.
// Channel/GetAmbientLight and Channel/SetAmbientLight are undocumented but
// present in the Times Frame firmware (found by probing) and are the only way to
// control the strip — the Divoom app exposes no setting for it.
//
// A Set always writes every field: sending Channel/SetAmbientLight with fields
// missing zeroes the whole structure on the device, which is why the payload is
// assembled explicitly below.
type AmbientLight struct {
	Brightness   int    `json:"Brightness"`   // 0–100; 0 blanks the strip
	Color        string `json:"Color"`        // "#rrggbb"; the base colour when ColorCycle is on
	ColorCycle   int    `json:"ColorCycle"`   // 1 = drift through the spectrum
	EqOnOff      int    `json:"EqOnOff"`      // 1 = react to sound
	SelectEffect int    `json:"SelectEffect"` // glow mode, see AmbientEffect*
}

// SameAs reports whether two strip states are equivalent. It tolerates the case
// of the colour, which the device echoes back lowercased.
func (l AmbientLight) SameAs(o AmbientLight) bool {
	return l.Brightness == o.Brightness &&
		l.ColorCycle == o.ColorCycle &&
		l.EqOnOff == o.EqOnOff &&
		l.SelectEffect == o.SelectEffect &&
		strings.EqualFold(l.Color, o.Color)
}

// On reports whether the strip is lit in this state.
func (l AmbientLight) On() bool { return l.Brightness > 0 }

func (l AmbientLight) validate() error {
	if l.Brightness < 0 || l.Brightness > 100 {
		return fmt.Errorf("ambient brightness %d out of range (0-100)", l.Brightness)
	}
	if l.SelectEffect < 0 || l.SelectEffect > AmbientEffectMax {
		return fmt.Errorf("ambient effect %d out of range (0-%d)", l.SelectEffect, AmbientEffectMax)
	}
	if l.ColorCycle != 0 && l.ColorCycle != 1 {
		return fmt.Errorf("ambient color cycle %d must be 0 or 1", l.ColorCycle)
	}
	if l.EqOnOff != 0 && l.EqOnOff != 1 {
		return fmt.Errorf("ambient eq %d must be 0 or 1", l.EqOnOff)
	}
	if !validHexColor(l.Color) {
		return fmt.Errorf("ambient color %q must be #rrggbb", l.Color)
	}
	return nil
}

// SetAmbientLight writes the full state of the side RGB strip.
func (c *Client) SetAmbientLight(ctx context.Context, l AmbientLight) error {
	if err := l.validate(); err != nil {
		return err
	}
	const command = "Channel/SetAmbientLight"
	_, err := c.command(ctx, command, ambientCmd{
		Brightness:   l.Brightness,
		Color:        l.Color,
		ColorCycle:   l.ColorCycle,
		Command:      command,
		EqOnOff:      l.EqOnOff,
		SelectEffect: l.SelectEffect,
	})
	return err
}

// GetAmbientLight reads the current state of the side RGB strip. The state is
// persisted by the device, so it survives reboots and reads back what was set.
func (c *Client) GetAmbientLight(ctx context.Context) (AmbientLight, error) {
	const command = "Channel/GetAmbientLight"
	raw, err := c.postJSON(ctx, endpointAPI, plainCmd{Command: command})
	if err != nil {
		return AmbientLight{}, err
	}
	if _, err := parseResponse(command, raw); err != nil {
		return AmbientLight{}, err
	}
	var r struct {
		Brightness   *int    `json:"Brightness"`
		Color        *string `json:"Color"`
		ColorCycle   *int    `json:"ColorCycle"`
		EqOnOff      *int    `json:"EqOnOff"`
		SelectEffect *int    `json:"SelectEffect"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return AmbientLight{}, fmt.Errorf("%s: decode response %q: %w", command, truncate(raw), err)
	}
	if r.Brightness == nil || r.Color == nil || r.ColorCycle == nil || r.EqOnOff == nil || r.SelectEffect == nil {
		return AmbientLight{}, fmt.Errorf("%s: incomplete state %q", command, truncate(raw))
	}
	l := AmbientLight{
		Brightness:   *r.Brightness,
		Color:        *r.Color,
		ColorCycle:   *r.ColorCycle,
		EqOnOff:      *r.EqOnOff,
		SelectEffect: *r.SelectEffect,
	}
	if err := l.validate(); err != nil {
		return AmbientLight{}, fmt.Errorf("%s: %w", command, err)
	}
	return l, nil
}

func validHexColor(s string) bool {
	if len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// Ping issues a cheap read-only command to confirm the device is reachable.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.GetBrightness(ctx)
	return err
}

// CurrentClockID reads which dial is on screen (Device/GetLocalClockInfo with
// UseCurrentDisplayClock, a read-only command). The frame loop uses it to pick
// the off-screen dial of its pair after a restart or an uncertain switch.
func (c *Client) CurrentClockID(ctx context.Context) (int, error) {
	const command = "Device/GetLocalClockInfo"
	r, err := c.command(ctx, command, dialMeta{Command: command, UseCurrentDisplayClock: 1})
	if err != nil {
		return 0, err
	}
	if r.ClockID == nil || *r.ClockID <= 0 {
		return 0, fmt.Errorf("%s: response has no valid ClockId", command)
	}
	return *r.ClockID, nil
}

// SetClockSelect switches the active on-screen dial.
func (c *Client) SetClockSelect(ctx context.Context, clockID int) error {
	if clockID <= 0 {
		return fmt.Errorf("select clock: invalid clock id %d", clockID)
	}
	const command = "Channel/SetClockSelectId"
	_, err := c.command(ctx, command, selectCmd{ClockID: clockID, Command: command})
	return err
}

// SetBrightness sets the display brightness on the 0–100 scale.
func (c *Client) SetBrightness(ctx context.Context, level int) error {
	if level < 0 || level > 100 {
		return fmt.Errorf("brightness %d out of range (0-100)", level)
	}
	const command = "Channel/SetBrightness"
	_, err := c.command(ctx, command, brightnessCmd{Brightness: level, Command: command})
	return err
}

// OnOffScreen turns the display on (true) or off (false) via
// Channel/OnOffScreen. A quick off→on cycle clears the device's wedged
// image-upload path after a run of failed background pushes (the same fix as
// power-cycling the screen by hand).
func (c *Client) OnOffScreen(ctx context.Context, on bool) error {
	v := 0
	if on {
		v = 1
	}
	const command = "Channel/OnOffScreen"
	_, err := c.command(ctx, command, screenCmd{Command: command, OnOff: v})
	return err
}

// GetBrightness reads the current display brightness (0–100). An answer
// without the field, or with a value outside the scale, is an error.
func (c *Client) GetBrightness(ctx context.Context) (int, error) {
	const command = "Sys/GetBrightness"
	r, err := c.command(ctx, command, plainCmd{Command: command})
	if err != nil {
		return 0, err
	}
	if r.Brightness == nil {
		return 0, fmt.Errorf("%s: response has no Brightness", command)
	}
	if b := *r.Brightness; b < 0 || b > 100 {
		return 0, fmt.Errorf("%s: brightness %d out of range (0-100)", command, b)
	}
	return *r.Brightness, nil
}

// CreateLocalClock creates a new local dial from a background image plus an
// ItemList (e.g. the native clock layer) and returns the new ClockId, which must
// be reported and positive.
func (c *Client) CreateLocalClock(ctx context.Context, name string, items []ClockItem, itemIDList []string, background []byte) (int, error) {
	if err := validateBackground(background); err != nil {
		return 0, err
	}
	meta := createMeta{ClockName: name, DialAssets: "image", ItemIDList: itemIDList, ItemList: items}
	return c.create(ctx, meta, "clock_bg.jpg", background)
}

// CreateBundleClock is CreateLocalClock for a dial with an image element: the
// item that shows it carries the bundle's Name in ImageAddr.
func (c *Client) CreateBundleClock(ctx context.Context, name string, items []ClockItem, itemIDList []string, b Bundle) (int, error) {
	file, err := b.archive()
	if err != nil {
		return 0, err
	}
	meta := createMeta{ClockName: name, DialAssets: "bundle", ItemIDList: itemIDList, ItemList: items}
	return c.create(ctx, meta, "clock_bg.tar.gz", file)
}

func (c *Client) create(ctx context.Context, meta createMeta, fileName string, file []byte) (int, error) {
	const command = "Device/CreateLocalClock"
	meta.Command = command
	raw, err := c.postMultipart(ctx, endpointCreate, meta, boundaryCreate, fileName, file)
	if err != nil {
		return 0, err
	}
	r, err := parseResponse(command, raw)
	if err != nil {
		return 0, err
	}
	if r.ClockID == nil || *r.ClockID <= 0 {
		return 0, fmt.Errorf("%s: response has no valid ClockId: %q", command, truncate(raw))
	}
	return *r.ClockID, nil
}

// ReplaceDialBg replaces the cached background bitmap of a dial without touching
// its ItemList (the native clock layer keeps ticking). When clockID is 0 the
// currently displayed dial is targeted.
func (c *Client) ReplaceDialBg(ctx context.Context, clockID int, background []byte) error {
	if err := validateBackground(background); err != nil {
		return err
	}
	meta, err := targetDial("Device/ReplaceClockDialBgFile", clockID)
	if err != nil {
		return err
	}
	raw, err := c.postMultipart(ctx, endpointReplaceBg, meta, boundaryReplaceBg, "clock_bg.jpg", background)
	if err != nil {
		return err
	}
	_, err = parseResponse("Device/ReplaceClockDialBgFile", raw)
	return err
}

// PatchDialBg replaces the dial's actual stored backdrop via
// Device/PatchLocalClockInfo (multipart /patch_local_clock), preserving the
// ItemList (the native clock layer keeps ticking). Unlike ReplaceDialBg — whose
// cache the Times Frame does not show on the live display — this changes the
// stored background, so a following SetClockSelect makes the device redraw the
// new image. When clockID is 0 the currently displayed dial is targeted; a
// negative id is rejected (it must never fall through to the dial on screen).
func (c *Client) PatchDialBg(ctx context.Context, clockID int, background []byte) error {
	if err := validateBackground(background); err != nil {
		return err
	}
	meta, err := targetDial("Device/PatchLocalClockInfo", clockID)
	if err != nil {
		return err
	}
	raw, err := c.postMultipart(ctx, endpointPatch, meta, boundaryPatch, "clock_bg.jpg", background)
	if err != nil {
		return err
	}
	_, err = parseResponse("Device/PatchLocalClockInfo", raw)
	return err
}

// PatchDialBundle replaces the background and the image element of a dial and
// applies the item patches, one of which names the new image (BundleImage).
func (c *Client) PatchDialBundle(ctx context.Context, clockID int, b Bundle, patches []ItemPatch) error {
	const command = "Device/PatchLocalClockInfo"
	if clockID <= 0 {
		return fmt.Errorf("%s: invalid clock id %d", command, clockID)
	}
	file, err := b.archive()
	if err != nil {
		return err
	}
	meta := bundlePatchMeta{ClockID: clockID, Command: command, DialAssets: "bundle", ItemPatchList: patches}
	raw, err := c.postMultipart(ctx, endpointPatch, meta, boundaryPatch, "clock_bg.tar.gz", file)
	if err != nil {
		return err
	}
	_, err = parseResponse(command, raw)
	return err
}

// targetDial builds the meta for a dial write: a positive id names the dial, 0
// means the dial currently on screen, and a negative id is an error.
func targetDial(command string, clockID int) (dialMeta, error) {
	switch {
	case clockID > 0:
		return dialMeta{ClockID: clockID, Command: command}, nil
	case clockID == 0:
		return dialMeta{Command: command, UseCurrentDisplayClock: 1}, nil
	default:
		return dialMeta{}, fmt.Errorf("%s: invalid clock id %d", command, clockID)
	}
}

// command posts one JSON command (the payload already carries its name and
// ReturnCode 0) and checks the answer.
func (c *Client) command(ctx context.Context, command string, payload any) (apiResponse, error) {
	raw, err := c.postJSON(ctx, endpointAPI, payload)
	if err != nil {
		return apiResponse{}, err
	}
	return parseResponse(command, raw)
}

func (c *Client) postJSON(ctx context.Context, endpoint string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json; charset=UTF-8")
	req.ContentLength = int64(len(body))
	return c.do(req, endpoint)
}

func (c *Client) postMultipart(ctx context.Context, endpoint string, meta any, boundary, fileName string, file []byte) ([]byte, error) {
	body, size, err := buildMultipart(meta, file, fileName, boundary)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+endpoint, body)
	if err != nil {
		return nil, fmt.Errorf("new request: %w", err)
	}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.ContentLength = size
	return c.do(req, endpoint)
}

func (c *Client) do(req *http.Request, endpoint string) ([]byte, error) {
	resp, err := c.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("post %s: %w", endpoint, err)
	}
	out, err := hardening.ReadBody(resp.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("read %s response: %w", endpoint, err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("post %s: http %d", endpoint, resp.StatusCode)
	}
	return out, nil
}

// parseResponse checks the answer envelope. Success requires an explicit
// ReturnCode of 0: an empty object, null or a missing code is not a
// confirmation that the device applied the command.
func parseResponse(command string, raw []byte) (apiResponse, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return apiResponse{}, fmt.Errorf("%s: empty device response", command)
	}
	var r apiResponse
	if err := json.Unmarshal(raw, &r); err != nil {
		return apiResponse{}, fmt.Errorf("%s: decode response %q: %w", command, truncate(raw), err)
	}
	if r.ReturnCode == nil {
		return apiResponse{}, fmt.Errorf("%s: response has no ReturnCode: %q", command, truncate(raw))
	}
	if *r.ReturnCode != 0 {
		return r, fmt.Errorf("%s: device returned code %d: %s", command, *r.ReturnCode, r.ReturnMessage)
	}
	return r, nil
}

// buildMultipart assembles the firmware-strict two-part body: JSON part first
// (name="json", filename="cmd.json"), the single file second, each with its own
// Content-Length, CRLF throughout, closed by \r\n--boundary--\r\n. The file is
// streamed from the caller's slice rather than copied into a new buffer; the
// returned size is the exact body length for Content-Length.
func buildMultipart(meta any, file []byte, fileName, boundary string) (io.Reader, int64, error) {
	metaBytes, err := json.Marshal(meta)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal meta: %w", err)
	}
	const crlf = "\r\n"
	partName := strconv.FormatInt(time.Now().UnixMilli(), 10)

	var head strings.Builder
	head.Grow(len(metaBytes) + 512)
	head.WriteString("--" + boundary + crlf)
	head.WriteString(`Content-Disposition: form-data; name="json"; filename="cmd.json"` + crlf)
	head.WriteString("Content-Type: application/json" + crlf)
	head.WriteString("Content-Length: " + strconv.Itoa(len(metaBytes)) + crlf + crlf)
	head.Write(metaBytes)
	head.WriteString(crlf)
	head.WriteString("--" + boundary + crlf)
	head.WriteString(`Content-Disposition: form-data; name="` + partName + `"; filename="` + fileName + `"` + crlf)
	head.WriteString("Content-Type: application/octet-stream" + crlf)
	head.WriteString("Content-Length: " + strconv.Itoa(len(file)) + crlf + crlf)

	tail := crlf + "--" + boundary + "--" + crlf
	size := int64(head.Len() + len(file) + len(tail))
	return io.MultiReader(strings.NewReader(head.String()), bytes.NewReader(file), strings.NewReader(tail)), size, nil
}

func validateBackground(b []byte) error {
	if len(b) == 0 {
		return errors.New("background image is empty")
	}
	if len(b) > maxBackgroundBytes {
		return fmt.Errorf("background too large: %d bytes (max %d)", len(b), maxBackgroundBytes)
	}
	switch {
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xD8: // JPEG
		return nil
	case len(b) >= 12 && string(b[0:4]) == "RIFF" && string(b[8:12]) == "WEBP": // WebP
		return nil
	default:
		return errors.New("background must be JPEG (FF D8) or WebP (RIFF…WEBP)")
	}
}

func truncate(b []byte) string {
	const max = 200
	if len(b) > max {
		return string(b[:max]) + "…"
	}
	return string(b)
}
