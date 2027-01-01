package divoom

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var testBundle = Bundle{Background: []byte{0xFF, 0xD8, 1}, Name: "clip.webp", Image: []byte("RIFF0000WEBPdata")}

// bundleServer records the command JSON and the unpacked archive of one upload.
func bundleServer(t *testing.T, path, answer string) (c *Client, meta map[string]any, files map[string]string) {
	t.Helper()
	meta, files = map[string]any{}, map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path {
			t.Errorf("path = %s, want %s", r.URL.Path, path)
		}
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			t.Error(err)
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		first, err := mr.NextPart()
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.NewDecoder(first).Decode(&meta); err != nil {
			t.Error(err)
		}
		second, err := mr.NextPart()
		if err != nil || second.FileName() != "clock_bg.tar.gz" {
			t.Errorf("second part: %v", err)
			return
		}
		zr, err := gzip.NewReader(second)
		if err != nil {
			t.Error(err)
			return
		}
		for tr := tar.NewReader(zr); ; {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Error(err)
				break
			}
			data, err := io.ReadAll(tr)
			if err != nil || h.Format != tar.FormatUSTAR {
				t.Errorf("%s: format %v, %v", h.Name, h.Format, err)
			}
			files[h.Name] = string(data)
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(srv.Close)
	return New("", 0, time.Second, WithBaseURL(srv.URL)), meta, files
}

func checkFiles(t *testing.T, files map[string]string) {
	t.Helper()
	if len(files) != 2 || files["clock_bg.jpg"] != string(testBundle.Background) || files["clip.webp"] != string(testBundle.Image) {
		t.Errorf("archive = %q", files)
	}
}

func TestPatchDialBundle(t *testing.T) {
	t.Parallel()
	c, meta, files := bundleServer(t, endpointPatch, `{"ReturnCode":0}`)
	err := c.PatchDialBundle(t.Context(), 900, testBundle, []ItemPatch{
		{Index: 0, Patch: ItemFields{BundleImage: "clip.webp", W: 800, H: 450, Y: 513}},
		{Index: 1, Patch: ItemFields{X: 40, Y: 34, W: 430, H: 150, Size: 128}},
	})
	if err != nil {
		t.Fatal(err)
	}
	checkFiles(t, files)
	got, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	// Zero coordinates are sent: leaving them out would keep the old ones.
	const want = `{"ClockId":900,"Command":"Device/PatchLocalClockInfo","DialAssets":"bundle","ItemPatchList":[` +
		`{"index":0,"patch":{"bundle_image":"clip.webp","h":450,"w":800,"x":0,"y":513}},` +
		`{"index":1,"patch":{"h":150,"size":128,"w":430,"x":40,"y":34}}],"ReturnCode":0}`
	if string(got) != want {
		t.Errorf("command = %s\nwant      %s", got, want)
	}
}

func TestCreateBundleClock(t *testing.T) {
	t.Parallel()
	c, meta, files := bundleServer(t, endpointCreate, `{"ReturnCode":0,"ClockId":900}`)
	id, err := c.CreateBundleClock(t.Context(), "Clock Video", []ClockItem{{ItemID: "clip", ImageAddr: "clip.webp"}}, []string{"clip"}, testBundle)
	if err != nil || id != 900 {
		t.Fatalf("id = %d, %v", id, err)
	}
	checkFiles(t, files)
	if meta["DialAssets"] != "bundle" || meta["Command"] != "Device/CreateLocalClock" || meta["ClockName"] != "Clock Video" {
		t.Errorf("command = %v", meta)
	}
}

func TestBundleErrors(t *testing.T) {
	t.Parallel()
	c, _, _ := bundleServer(t, endpointPatch, `{"ReturnCode":1,"ReturnMessage":"bundle element image exceeds 500KiB limit"}`)
	if err := c.PatchDialBundle(t.Context(), 900, testBundle, nil); err == nil || !strings.Contains(err.Error(), "500KiB") {
		t.Errorf("device rejection = %v", err)
	}

	unused := New("", 0, time.Second, WithBaseURL("http://127.0.0.1:1"))
	huge := append([]byte("RIFF0000WEBP"), bytes.Repeat([]byte{0}, maxBackgroundBytes)...)
	for name, b := range map[string]Bundle{
		"no background": {Name: "clip.webp", Image: testBundle.Image},
		"no image":      {Background: testBundle.Background, Name: "clip.webp"},
		"gif":           {Background: testBundle.Background, Name: "clip.webp", Image: []byte("GIF89a")},
		"too large":     {Background: testBundle.Background, Name: "clip.webp", Image: huge},
	} {
		if err := unused.PatchDialBundle(t.Context(), 900, b, nil); err == nil || strings.Contains(err.Error(), "post ") {
			t.Errorf("%s: %v, want a local validation error", name, err)
		}
	}
	// 0 means "the dial on screen" elsewhere; a clip must never land there.
	if err := unused.PatchDialBundle(t.Context(), 0, testBundle, nil); err == nil || !strings.Contains(err.Error(), "invalid clock id") {
		t.Errorf("id 0 = %v", err)
	}
}
