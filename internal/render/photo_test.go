package render

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"testing"
	"time"

	"github.com/semelyanov86/clock/internal/model"
)

func TestPhotoBox(t *testing.T) {
	t.Parallel()
	full := image.Rect(0, 0, CanvasW, CanvasH)
	tests := []struct {
		name string
		size image.Point
		want image.Rectangle
	}{
		{"upright", image.Pt(1440, 1920), full},
		{"barely upright", image.Pt(999, 1000), full},
		{"landscape", image.Pt(1920, 1440), image.Rect(0, 438, 800, 1038)},
		{"square", image.Pt(500, 500), image.Rect(0, 338, 800, 1138)},
		{"panorama", image.Pt(8000, 1000), image.Rect(0, 688, 800, 788)},
		{"no size", image.Point{}, full},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := PhotoBox(tt.size); got != tt.want {
				t.Errorf("PhotoBox(%v) = %v, want %v", tt.size, got, tt.want)
			}
		})
	}
}

func TestCoverCrop(t *testing.T) {
	t.Parallel()
	screen := image.Pt(CanvasW, CanvasH)
	for _, tt := range []struct{ src, want image.Rectangle }{
		{image.Rect(0, 0, 1000, 1280), image.Rect(100, 0, 900, 1280)},  // too wide: the sides go
		{image.Rect(0, 0, 400, 1000), image.Rect(0, 180, 400, 820)},    // too tall: top and bottom go
		{image.Rect(10, 20, 810, 1300), image.Rect(10, 20, 810, 1300)}, // exact, with an offset
	} {
		if got := coverCrop(tt.src, screen); got != tt.want {
			t.Errorf("coverCrop(%v) = %v, want %v", tt.src, got, tt.want)
		}
	}
}

// photoOf is a plain red picture of the given size.
func photoOf(w, h int) model.Photo {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{R: 220, A: 255}), image.Point{}, draw.Src)
	return model.Photo{Image: img}
}

func TestPhotoPage(t *testing.T) {
	t.Parallel()
	r := newTestRenderer(t)
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	render := func(p model.Photo) (Frame, image.Image) {
		t.Helper()
		snap := model.Snapshot{Generated: now, Photo: p}
		pages := bodyPages(snap)
		if pages[len(pages)-1] != bodyPhoto {
			t.Fatalf("pages = %v, want the photo last", pages)
		}
		f, err := r.Render(snap, len(pages)-1)
		if err != nil {
			t.Fatal(err)
		}
		img, err := jpeg.Decode(bytes.NewReader(f.JPEG))
		if err != nil {
			t.Fatal(err)
		}
		if !f.Photo || img.Bounds() != image.Rect(0, 0, CanvasW, CanvasH) {
			t.Fatalf("photo %v, size %v", f.Photo, img.Bounds())
		}
		return f, img
	}
	red := func(img image.Image, x, y int) uint32 { v, _, _, _ := img.At(x, y).RGBA(); return v >> 8 }

	_, img := render(photoOf(300, 400))
	if red(img, 5, 1275) < 200 || red(img, 795, 640) < 200 {
		t.Error("an upright picture does not fill the screen")
	}
	if red(img, 400, 5) > 120 {
		t.Error("no shade behind the clock")
	}

	_, img = render(photoOf(400, 300))
	if red(img, 2, 700) < 200 || red(img, 400, 1200) > 150 || red(img, 100, 100) > 60 {
		t.Errorf("landscape: photo %d, backdrop %d, clock panel %d", red(img, 2, 700), red(img, 400, 1200), red(img, 100, 100))
	}

	video := photoOf(1600, 900)
	video.Clip = []byte("webp")
	f, _ := render(video)
	if string(f.Clip) != "webp" || f.ClipBox != PhotoBox(image.Pt(1600, 900)) {
		t.Errorf("clip %q in %v", f.Clip, f.ClipBox)
	}

	// Every other page is an ordinary frame.
	if f, err := r.Render(model.Snapshot{Generated: now, Photo: video}, 0); err != nil || f.Photo || f.Clip != nil {
		t.Errorf("first page: photo %v clip %q err %v", f.Photo, f.Clip, err)
	}
}
