package app

import (
	"context"
	"errors"
	"image"
	"slices"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/config"
	"github.com/semelyanov86/clock/internal/model"
	"github.com/semelyanov86/clock/internal/render"
)

// scriptedRenderer returns the frames in turn.
type scriptedRenderer []render.Frame

func (r scriptedRenderer) Render(_ model.Snapshot, frame int) (render.Frame, error) {
	return r[frame%len(r)], nil
}

var (
	videoFrame = render.Frame{JPEG: []byte{0xFF, 0xD8}, Photo: true, Clip: []byte("RIFF0000WEBP"), ClipBox: image.Rect(0, 513, 800, 963)}
	photoFrame = render.Frame{JPEG: []byte{0xFF, 0xD8}, Photo: true}
)

func photoApp(dev *fakeDevice, videoDial int, frames ...render.Frame) *App {
	cfg := config.Config{
		Device:    config.Device{Timeout: time.Second, ClockID: 555, ClockIDAlt: 556, ClockIDVideo: videoDial},
		Intervals: config.Intervals{Frame: 30 * time.Second, Photo: 20 * time.Second},
	}
	return New(cfg, testLogger(), Deps{Renderer: scriptedRenderer(frames), Device: dev})
}

// TestVideoUsesItsOwnDial: the pair keeps alternating around the video dial, so
// every select stays a real switch.
func TestVideoUsesItsOwnDial(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{onScreen: 555}
	a := photoApp(dev, 900, testFrame, photoFrame, videoFrame)
	for frame := range 6 {
		if err := a.pushFrame(t.Context(), frame); err != nil {
			t.Fatal(err)
		}
	}
	if want := []int{556, 555, 900, 556, 555, 900}; !slices.Equal(dev.selectIDs, want) || dev.noopSelects != 0 {
		t.Errorf("selects = %v (%d no-ops), want %v", dev.selectIDs, dev.noopSelects, want)
	}
	if !slices.Equal(dev.bundleIDs, []int{900, 900}) || dev.bundleCreates != 0 {
		t.Errorf("bundle patches = %v, creates = %d", dev.bundleIDs, dev.bundleCreates)
	}
	if b := dev.bundles[0]; string(b.Image) != string(videoFrame.Clip) || len(b.Background) == 0 {
		t.Errorf("bundle = %+v", b)
	}
	s := render.NativeClockSlot()
	clip, clock := dev.itemPatches[0], dev.itemPatches[1]
	if clip.Index != 0 || clip.Patch.BundleImage != clipName || clip.Patch.Y != 513 || clip.Patch.W != 800 || clip.Patch.H != 450 {
		t.Errorf("clip patch = %+v", clip)
	}
	if clock.Index != 1 || clock.Patch.BundleImage != "" || clock.Patch.X != s.X || clock.Patch.Y != s.Y || clock.Patch.Size != s.Size {
		t.Errorf("clock patch = %+v", clock)
	}
}

func TestVideoDialIsCreatedOnce(t *testing.T) {
	t.Parallel()
	dev := &fakeDevice{onScreen: 555}
	a := photoApp(dev, 0, videoFrame, testFrame)
	for frame := range 4 {
		if err := a.pushFrame(t.Context(), frame); err != nil {
			t.Fatal(err)
		}
	}
	if dev.bundleCreates != 1 || !slices.Equal(dev.bundleIDs, []int{900}) || a.videoDial != 900 {
		t.Errorf("creates %d patches %v dial %d", dev.bundleCreates, dev.bundleIDs, a.videoDial)
	}

	// An id of the pair would make the clip overwrite the dashboard.
	a = photoApp(&fakeDevice{}, 0, videoFrame)
	a.dials[1] = 900
	if err := a.pushFrame(t.Context(), 0); !deviceFault(err) || a.videoDial != 0 {
		t.Errorf("err = %v, dial %d", err, a.videoDial)
	}
}

func TestPhotoPageStaysShorter(t *testing.T) {
	t.Parallel()
	a := photoApp(&fakeDevice{onScreen: 555}, 900, testFrame, photoFrame)
	for frame, want := range []time.Duration{30 * time.Second, 20 * time.Second, 30 * time.Second} {
		if err := a.pushFrame(t.Context(), frame); err != nil {
			t.Fatal(err)
		}
		if got := a.untilNext(time.Now()); got > want || got < want-time.Second {
			t.Errorf("frame %d stays %v, want %v", frame, got, want)
		}
	}
	if got := a.untilNext(time.Now().Add(-time.Minute)); got != 0 {
		t.Errorf("overdue frame waits %v", got)
	}
}

type fakePhotos struct {
	calls int
	err   error
}

func (f *fakePhotos) Random(context.Context) (model.Photo, error) {
	f.calls++
	return model.Photo{Image: image.NewRGBA(image.Rect(0, 0, f.calls, 1))}, f.err
}

// TestPhotoIsReplacedOnceShown: one fetch per showing, also when the device
// rejects the photo, and the old photo stays while the library is down.
func TestPhotoIsReplacedOnceShown(t *testing.T) {
	t.Parallel()
	src := &fakePhotos{}
	dev := &fakeDevice{onScreen: 555}
	a := photoApp(dev, 900, photoFrame, videoFrame, testFrame)
	a.deps.Photos = src
	width := func() int { return a.Snapshot(time.Now()).Photo.Image.Bounds().Dx() }
	poll := func(wantCalls, wantWidth int) {
		t.Helper()
		a.doPhoto(t.Context())
		if src.calls != wantCalls || width() != wantWidth {
			t.Errorf("calls %d photo %d, want %d and %d", src.calls, width(), wantCalls, wantWidth)
		}
	}
	poll(1, 1)
	poll(1, 1) // still waiting to be shown
	if err := a.pushFrame(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	poll(1, 1) // another page does not use it up
	if err := a.pushFrame(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	poll(2, 2)

	dev.failBundle = true
	if err := a.pushFrame(t.Context(), 1); !deviceFault(err) {
		t.Fatalf("err = %v, want a device fault", err)
	}
	src.err = errors.New("library down")
	poll(3, 2)
	src.err = nil
	poll(4, 4)
}

func TestPushOnceVideo(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name            string
		dial, onScreen  int
		failCurrent     bool
		wantErr         error
		creates, patchs int
	}{
		{name: "pinned", dial: 900, onScreen: 555, patchs: 1},
		{name: "already on screen", dial: 900, onScreen: 900, patchs: 1, wantErr: ErrRedrawUnconfirmed},
		{name: "unreadable", dial: 900, failCurrent: true, patchs: 1, wantErr: ErrRedrawUnconfirmed},
		{name: "not pinned", onScreen: 555, creates: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dev := &fakeDevice{onScreen: tt.onScreen, failCurrent: tt.failCurrent}
			err := photoApp(dev, tt.dial).PushOnce(t.Context(), videoFrame)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if dev.bundleCreates != tt.creates || len(dev.bundleIDs) != tt.patchs || !slices.Equal(dev.selectIDs, []int{900}) {
				t.Errorf("creates %d patches %v selects %v", dev.bundleCreates, dev.bundleIDs, dev.selectIDs)
			}
		})
	}
	if err := photoApp(&fakeDevice{failBundle: true}, 900).PushOnce(t.Context(), videoFrame); !deviceFault(err) {
		t.Errorf("failed write reported as %v", err)
	}
}
