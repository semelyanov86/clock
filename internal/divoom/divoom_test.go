package divoom

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestBuildMultipart(t *testing.T) {
	t.Parallel()

	meta := map[string]any{"Command": "Device/CreateLocalClock", "ReturnCode": 0}
	file := []byte{0xFF, 0xD8, 0x01, 0x02, 0x03}
	const boundary = "BND"

	reader, size, err := buildMultipart(meta, file, "clock_bg.jpg", boundary)
	if err != nil {
		t.Fatalf("buildMultipart: %v", err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if int64(len(body)) != size {
		t.Errorf("declared size %d != body length %d", size, len(body))
	}
	s := string(body)

	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	checks := []string{
		"--" + boundary + "\r\n",
		`Content-Disposition: form-data; name="json"; filename="cmd.json"` + "\r\n",
		"Content-Type: application/json\r\n",
		"Content-Length: " + strconv.Itoa(len(metaJSON)) + "\r\n\r\n",
		`filename="clock_bg.jpg"`,
		"Content-Type: application/octet-stream\r\n",
		"Content-Length: " + strconv.Itoa(len(file)) + "\r\n\r\n",
	}
	for _, c := range checks {
		if !strings.Contains(s, c) {
			t.Errorf("multipart body missing %q", c)
		}
	}
	if !strings.HasSuffix(s, "\r\n--"+boundary+"--\r\n") {
		t.Errorf("multipart body has wrong ending: %q", s[len(s)-20:])
	}
	// JSON part appears before the file part.
	if strings.Index(s, "cmd.json") > strings.Index(s, "clock_bg.jpg") {
		t.Error("JSON part must precede file part")
	}
}

func TestValidateBackground(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   []byte
		ok   bool
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0x00}, true},
		{"webp", append([]byte("RIFF\x00\x00\x00\x00WEBP"), 0x00), true},
		{"png rejected", []byte{0x89, 0x50, 0x4E, 0x47}, false},
		{"empty", nil, false},
		{"too big", make([]byte, maxBackgroundBytes+1), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateBackground(tt.in)
			if (err == nil) != tt.ok {
				t.Fatalf("validateBackground(%s) err=%v, want ok=%v", tt.name, err, tt.ok)
			}
		})
	}
}

func TestReplaceDialBg(t *testing.T) {
	t.Parallel()

	var gotCT, gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCT = r.Header.Get("Content-Type")
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"ReturnCode":0}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	jpeg := []byte{0xFF, 0xD8, 0xAA, 0xBB}
	if err := c.ReplaceDialBg(context.Background(), 60001, jpeg); err != nil {
		t.Fatalf("ReplaceDialBg: %v", err)
	}
	if gotPath != endpointReplaceBg {
		t.Errorf("path = %q, want %q", gotPath, endpointReplaceBg)
	}
	if !strings.HasPrefix(gotCT, "multipart/form-data; boundary=") || strings.Contains(gotCT, `"`) {
		t.Errorf("unexpected Content-Type %q (boundary must be present and unquoted)", gotCT)
	}
	if !strings.Contains(string(gotBody), `"ClockId":60001`) {
		t.Errorf("request JSON missing ClockId; body=%q", truncate(gotBody))
	}
}

func TestCommandReturnCodeError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ReturnCode":1,"ReturnMessage":"boom"}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	err := c.SetClockSelect(context.Background(), 42)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("want error mentioning device message, got %v", err)
	}
}

func TestSetAmbientLightSendsEveryField(t *testing.T) {
	t.Parallel()

	var gotPath string
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotBody, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"ReturnCode":0}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	want := AmbientLight{Brightness: 100, Color: "#FFD166", ColorCycle: 1, EqOnOff: 0, SelectEffect: AmbientEffectWaveUp}
	if err := c.SetAmbientLight(context.Background(), want); err != nil {
		t.Fatalf("SetAmbientLight: %v", err)
	}
	if gotPath != endpointAPI {
		t.Errorf("path = %q, want %q", gotPath, endpointAPI)
	}

	// A partial write zeroes the whole structure on the device, so every field must
	// be on the wire — including the ones that happen to be zero.
	var sent map[string]any
	if err := json.Unmarshal(gotBody, &sent); err != nil {
		t.Fatalf("decode request %q: %v", gotBody, err)
	}
	for _, key := range []string{"Command", "ReturnCode", "Brightness", "Color", "ColorCycle", "EqOnOff", "SelectEffect"} {
		if _, ok := sent[key]; !ok {
			t.Errorf("request missing %s; body=%s", key, gotBody)
		}
	}
	if sent["Command"] != "Channel/SetAmbientLight" || sent["Color"] != "#FFD166" {
		t.Errorf("request = %s", gotBody)
	}
}

func TestSetAmbientLightRejectsInvalidState(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ReturnCode":0}`)
	}))
	defer srv.Close()
	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))

	valid := AmbientLight{Brightness: 50, Color: "#0a84ff", SelectEffect: AmbientEffectSolid}
	tests := map[string]AmbientLight{
		// The firmware stores an unknown effect as 0 rather than refusing it, so the
		// client has to guard the range itself.
		"effect above range": {Brightness: 50, Color: "#0a84ff", SelectEffect: AmbientEffectMax + 1},
		"negative effect":    {Brightness: 50, Color: "#0a84ff", SelectEffect: -1},
		"brightness above":   {Brightness: 101, Color: "#0a84ff"},
		"missing colour":     {Brightness: 50},
		"short colour":       {Brightness: 50, Color: "#fff"},
		"non-hex colour":     {Brightness: 50, Color: "#gggggg"},
		"colour without #":   {Brightness: 50, Color: "0a84ff"},
		"cycle out of range": {Brightness: 50, Color: "#0a84ff", ColorCycle: 2},
		"eq out of range":    {Brightness: 50, Color: "#0a84ff", EqOnOff: 5},
	}
	for name, l := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := c.SetAmbientLight(context.Background(), l); err == nil {
				t.Errorf("SetAmbientLight(%+v) accepted an invalid state", l)
			}
		})
	}
	if err := c.SetAmbientLight(context.Background(), valid); err != nil {
		t.Errorf("SetAmbientLight(%+v) = %v, want accepted", valid, err)
	}
}

func TestGetAmbientLight(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ReturnCode":0,"Brightness":100,"ColorCycle":0,"EqOnOff":0,"Color":"#ffffff","SelectEffect":6}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	got, err := c.GetAmbientLight(context.Background())
	if err != nil {
		t.Fatalf("GetAmbientLight: %v", err)
	}
	want := AmbientLight{Brightness: 100, Color: "#ffffff", ColorCycle: 0, EqOnOff: 0, SelectEffect: AmbientEffectFadeInOut}
	if got != want {
		t.Errorf("state = %+v, want %+v", got, want)
	}
	if !got.On() {
		t.Error("On() = false for a strip at brightness 100")
	}
	// The device lowercases the colour it echoes back; a set/read-back comparison
	// must not trip over that.
	if !got.SameAs(AmbientLight{Brightness: 100, Color: "#FFFFFF", SelectEffect: AmbientEffectFadeInOut}) {
		t.Error("SameAs must ignore colour case")
	}
}

func TestGetAmbientLightDeviceError(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ReturnCode":1,"ReturnMessage":"Only accept JSON parameters"}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	if _, err := c.GetAmbientLight(context.Background()); err == nil {
		t.Fatal("want an error when the device rejects the command")
	}
}

func TestCreateLocalClockReturnsID(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ReturnCode":0,"ClockId":60123}`)
	}))
	defer srv.Close()

	c := New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
	id, err := c.CreateLocalClock(context.Background(), "Test", []ClockItem{{Disp: 4}}, []string{"time_main"}, []byte{0xFF, 0xD8, 0x01})
	if err != nil {
		t.Fatalf("CreateLocalClock: %v", err)
	}
	if id != 60123 {
		t.Errorf("ClockId = %d, want 60123", id)
	}
}

// TestWireFormatUnchanged pins the typed payloads to the exact bytes the
// firmware was verified with (the previous map encoding, keys sorted).
func TestWireFormatUnchanged(t *testing.T) {
	t.Parallel()
	mapJSON := func(m map[string]any) string {
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tests := []struct {
		name string
		got  any
		want map[string]any
	}{
		{"select", selectCmd{ClockID: 7, Command: "Channel/SetClockSelectId"},
			map[string]any{"ClockId": 7, "Command": "Channel/SetClockSelectId", "ReturnCode": 0}},
		{"brightness", brightnessCmd{Brightness: 40, Command: "Channel/SetBrightness"},
			map[string]any{"Brightness": 40, "Command": "Channel/SetBrightness", "ReturnCode": 0}},
		{"screen", screenCmd{Command: "Channel/OnOffScreen", OnOff: 1},
			map[string]any{"Command": "Channel/OnOffScreen", "OnOff": 1, "ReturnCode": 0}},
		{"get", plainCmd{Command: "Sys/GetBrightness"},
			map[string]any{"Command": "Sys/GetBrightness", "ReturnCode": 0}},
		{"ambient", ambientCmd{Brightness: 70, Color: "#FFFFFF", ColorCycle: 1, Command: "Channel/SetAmbientLight", SelectEffect: 6},
			map[string]any{"Brightness": 70, "Color": "#FFFFFF", "ColorCycle": 1, "Command": "Channel/SetAmbientLight", "EqOnOff": 0, "ReturnCode": 0, "SelectEffect": 6}},
		{"patch id", dialMeta{ClockID: 60001, Command: "Device/PatchLocalClockInfo"},
			map[string]any{"ClockId": 60001, "Command": "Device/PatchLocalClockInfo", "ReturnCode": 0}},
		{"patch current", dialMeta{Command: "Device/PatchLocalClockInfo", UseCurrentDisplayClock: 1},
			map[string]any{"Command": "Device/PatchLocalClockInfo", "ReturnCode": 0, "UseCurrentDisplayClock": 1}},
		{"create", createMeta{ClockName: "Clock Dashboard", Command: "Device/CreateLocalClock", DialAssets: "image",
			ItemIDList: []string{"time_main"}, ItemList: []ClockItem{{
				Alig: 4, Color1: "#EAF2FF", Color2: "#0B0E14", Disp: 4, Font: 24, H: 150, Hier: 2,
				ItemID: "time_main", Size: 128, Transp: 100, W: 430, X: 40, Y: 34,
			}}},
			map[string]any{"ClockName": "Clock Dashboard", "Command": "Device/CreateLocalClock", "DialAssets": "image",
				"ItemIdList": []string{"time_main"}, "ReturnCode": 0,
				"ItemList": []map[string]any{{
					"item_id": "time_main", "disp": 4, "x": 40, "y": 34, "w": 430, "h": 150, "size": 128, "font": 24,
					"alig": 4, "color_1": "#EAF2FF", "color_2": "#0B0E14", "transp": 100, "hier": 2, "sep": 0,
					"angle": 0, "animation": 0, "image_id": 0, "image_addr": "",
				}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := json.Marshal(tt.got)
			if err != nil {
				t.Fatal(err)
			}
			if want := mapJSON(tt.want); string(got) != want {
				t.Errorf("wire bytes changed\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

func deviceReplying(t *testing.T, status int, body string) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Errorf("read request: %v", err)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return New("ignored", 0, 5*time.Second, WithBaseURL(srv.URL))
}

// TestIncompleteAnswersAreNotSuccess pins D05.
func TestIncompleteAnswersAreNotSuccess(t *testing.T) {
	t.Parallel()
	jpeg := []byte{0xFF, 0xD8, 0x01}
	ops := map[string]func(*Client) error{
		"select": func(c *Client) error { return c.SetClockSelect(t.Context(), 7) },
		"patch":  func(c *Client) error { return c.PatchDialBg(t.Context(), 7, jpeg) },
		"create": func(c *Client) error {
			_, err := c.CreateLocalClock(t.Context(), "x", nil, nil, jpeg)
			return err
		},
		"brightness": func(c *Client) error {
			_, err := c.GetBrightness(t.Context())
			return err
		},
		"ambient": func(c *Client) error {
			_, err := c.GetAmbientLight(t.Context())
			return err
		},
	}
	for _, body := range []string{`{}`, `null`, `{"ReturnMessage":"ok"}`, `{"ReturnCode":"0"}`, `[]`} {
		for name, op := range ops {
			t.Run(name+" "+body, func(t *testing.T) {
				t.Parallel()
				if err := op(deviceReplying(t, 200, body)); err == nil {
					t.Errorf("%s accepted %s as success", name, body)
				}
			})
		}
	}
}

func TestFieldPresenceAndRange(t *testing.T) {
	t.Parallel()
	jpeg := []byte{0xFF, 0xD8, 0x01}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0}`).CreateLocalClock(t.Context(), "x", nil, nil, jpeg); err == nil {
		t.Error("create without ClockId accepted")
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0,"ClockId":0}`).CreateLocalClock(t.Context(), "x", nil, nil, jpeg); err == nil {
		t.Error("create with ClockId 0 accepted")
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0}`).GetBrightness(t.Context()); err == nil {
		t.Error("brightness without value accepted")
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0,"Brightness":140}`).GetBrightness(t.Context()); err == nil {
		t.Error("brightness 140 accepted")
	}
	if b, err := deviceReplying(t, 200, `{"ReturnCode":0,"Brightness":0}`).GetBrightness(t.Context()); err != nil || b != 0 {
		t.Errorf("real zero brightness = %d, %v", b, err)
	}
	if err := deviceReplying(t, 200, `{"ReturnCode":0,"Brightness":75}`).Ping(t.Context()); err != nil {
		t.Errorf("Ping: %v", err)
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0,"Brightness":100,"Color":"#ffffff","ColorCycle":0,"EqOnOff":0}`).GetAmbientLight(t.Context()); err == nil {
		t.Error("ambient state without SelectEffect accepted")
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0,"Brightness":100,"Color":"white","ColorCycle":0,"EqOnOff":0,"SelectEffect":1}`).GetAmbientLight(t.Context()); err == nil {
		t.Error("ambient state with invalid colour accepted")
	}
}

func TestInvalidIDsAndHTTPFailures(t *testing.T) {
	t.Parallel()
	jpeg := []byte{0xFF, 0xD8, 0x01}
	c := deviceReplying(t, 200, `{"ReturnCode":0}`)
	if err := c.PatchDialBg(t.Context(), -3, jpeg); err == nil {
		t.Error("PatchDialBg(-3) must not fall back to the dial on screen")
	}
	if err := c.ReplaceDialBg(t.Context(), -1, jpeg); err == nil {
		t.Error("ReplaceDialBg(-1) accepted")
	}
	if err := c.SetClockSelect(t.Context(), 0); err == nil {
		t.Error("SetClockSelect(0) accepted")
	}
	if err := c.SetBrightness(t.Context(), 101); err == nil {
		t.Error("SetBrightness(101) accepted")
	}
	if err := c.SetBrightness(t.Context(), 30); err != nil {
		t.Errorf("SetBrightness(30): %v", err)
	}
	if err := c.OnOffScreen(t.Context(), false); err != nil {
		t.Errorf("OnOffScreen: %v", err)
	}
	if err := c.PatchDialBg(t.Context(), 0, jpeg); err != nil {
		t.Errorf("PatchDialBg(0) (current dial): %v", err)
	}
	if err := deviceReplying(t, 500, `{"ReturnCode":0}`).SetClockSelect(t.Context(), 7); err == nil {
		t.Error("HTTP 500 accepted")
	}
	if err := deviceReplying(t, 200, strings.Repeat(" ", maxResponseBytes+1)).SetClockSelect(t.Context(), 7); err == nil {
		t.Error("oversized answer accepted")
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/x", http.StatusFound)
	}))
	t.Cleanup(redirect.Close)
	if err := New("x", 0, time.Second, WithBaseURL(redirect.URL)).SetClockSelect(t.Context(), 7); err == nil {
		t.Error("redirect followed or accepted")
	}
}

// TestPatchUploadsExactBytes checks the streamed multipart body end to end.
func TestPatchUploadsExactBytes(t *testing.T) {
	t.Parallel()
	jpeg := append([]byte{0xFF, 0xD8}, []byte(strings.Repeat("x", 4096))...)
	var gotLen int64
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotLen = r.ContentLength
		var err error
		if gotBody, err = io.ReadAll(r.Body); err != nil {
			t.Errorf("read: %v", err)
		}
		_, _ = io.WriteString(w, `{"ReturnCode":0}`)
	}))
	t.Cleanup(srv.Close)
	if err := New("x", 0, time.Second, WithBaseURL(srv.URL)).PatchDialBg(t.Context(), 60001, jpeg); err != nil {
		t.Fatalf("PatchDialBg: %v", err)
	}
	if gotLen != int64(len(gotBody)) {
		t.Errorf("Content-Length %d != body %d", gotLen, len(gotBody))
	}
	if !bytes.Contains(gotBody, jpeg) || !bytes.Contains(gotBody, []byte(`"ClockId":60001`)) {
		t.Error("body lacks the image or the dial id")
	}
}

func BenchmarkBuildMultipart(b *testing.B) {
	file := bytes.Repeat([]byte{0xAB}, 110*1024)
	meta := dialMeta{ClockID: 60001, Command: "Device/PatchLocalClockInfo"}
	b.ReportAllocs()
	for b.Loop() {
		r, size, err := buildMultipart(meta, file, "clock_bg.jpg", boundaryPatch)
		if err != nil {
			b.Fatal(err)
		}
		n, err := io.Copy(io.Discard, r)
		if err != nil || n != size {
			b.Fatalf("copied %d of %d: %v", n, size, err)
		}
	}
}

func TestCurrentClockID(t *testing.T) {
	t.Parallel()
	var got []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		if got, err = io.ReadAll(r.Body); err != nil {
			t.Errorf("read: %v", err)
		}
		_, _ = io.WriteString(w, `{"ClockId":60002,"ItemList":[],"Command":"Device/GetLocalClockInfo","ReturnCode":0}`)
	}))
	t.Cleanup(srv.Close)
	id, err := New("x", 0, time.Second, WithBaseURL(srv.URL)).CurrentClockID(t.Context())
	if err != nil || id != 60002 {
		t.Fatalf("CurrentClockID = %d, %v", id, err)
	}
	if want := `{"Command":"Device/GetLocalClockInfo","ReturnCode":0,"UseCurrentDisplayClock":1}`; string(got) != want {
		t.Errorf("request = %s, want %s", got, want)
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":0}`).CurrentClockID(t.Context()); err == nil {
		t.Error("answer without ClockId accepted")
	}
	if _, err := deviceReplying(t, 200, `{"ReturnCode":1,"ReturnMessage":"x"}`).CurrentClockID(t.Context()); err == nil {
		t.Error("device error accepted")
	}
}
