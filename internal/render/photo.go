package render

import (
	"image"
	"math"

	"github.com/fogleman/gg"
	"golang.org/x/image/draw"

	"github.com/semelyanov86/clock/internal/model"
)

const (
	// photoHeaderH is the height of the clock and date panel over a landscape
	// picture: the dashboard header without its weather row.
	photoHeaderH = 176.0
	// photoShadeH is how far the dark shade behind the clock reaches down an
	// upright picture.
	photoShadeH = 260.0
	// targetPhotoBytes is the size budget of a photo frame. A photo needs more
	// than the flat dashboard pages; uploads of up to 400 KB went through
	// reliably when this was measured (2027-01-01).
	targetPhotoBytes = 200 * 1024
)

// PhotoBox returns where a picture or video of the given size goes on the
// canvas: an upright one fills the screen (cut to its shape), any other spans
// the width, whole, in the middle of the space below the clock.
func PhotoBox(size image.Point) image.Rectangle {
	if size.Y > size.X || size.X <= 0 || size.Y <= 0 {
		return image.Rect(0, 0, CanvasW, CanvasH)
	}
	const top = 20 + photoHeaderH
	h := max(2, int(math.Round(float64(size.Y)*CanvasW/float64(size.X))))
	y := int(top) + (CanvasH-int(top)-h)/2
	return image.Rect(0, y, CanvasW, y+h)
}

// photoFrame draws the photo page: the picture with the clock over it and, when
// it is not upright, the date. A video comes as its still plus the clip to play
// in the same place.
func (r *Renderer) photoFrame(snap model.Snapshot) (Frame, error) {
	img := snap.Photo.Image
	box := PhotoBox(img.Bounds().Size())
	canvas := image.NewRGBA(image.Rect(0, 0, CanvasW, CanvasH))
	dc := gg.NewContextForRGBA(canvas)

	if box == canvas.Bounds() {
		draw.CatmullRom.Scale(canvas, box, img, coverCrop(img.Bounds(), box.Size()), draw.Src, nil)
		shade := gg.NewLinearGradient(0, 0, 0, photoShadeH)
		shade.AddColorStop(0, withAlpha("#000000", 0.6))
		shade.AddColorStop(0.6, withAlpha("#000000", 0.35))
		shade.AddColorStop(1, withAlpha("#000000", 0))
		dc.SetFillStyle(shade)
		dc.DrawRectangle(0, 0, CanvasW, photoShadeH)
		dc.Fill()
	} else {
		drawBlurred(canvas, img)
		dc.SetColor(withAlpha("#000000", 0.5))
		dc.DrawRectangle(0, 0, CanvasW, CanvasH)
		dc.Fill()
		draw.CatmullRom.Scale(canvas, box, img, img.Bounds(), draw.Src, nil)
		fillPanel(dc, 20, 20, CanvasW-40, photoHeaderH, 22)
		r.drawDate(dc, snap.Generated)
	}

	jpeg, err := encodeJPEG(canvas, targetPhotoBytes)
	if err != nil {
		return Frame{}, err
	}
	return Frame{JPEG: jpeg, Photo: true, Clip: snap.Photo.Clip, ClipBox: box}, nil
}

// coverCrop returns the largest centred part of src with the shape of size.
func coverCrop(src image.Rectangle, size image.Point) image.Rectangle {
	w, h := src.Dx(), src.Dy()
	if w*size.Y > h*size.X {
		w = max(1, h*size.X/size.Y)
	} else {
		h = max(1, w*size.Y/size.X)
	}
	at := src.Min.Add(image.Pt((src.Dx()-w)/2, (src.Dy()-h)/2))
	return image.Rectangle{Min: at, Max: at.Add(image.Pt(w, h))}
}

// drawBlurred fills dst with a strongly blurred img, by way of a tiny copy.
func drawBlurred(dst *image.RGBA, img image.Image) {
	tiny := image.NewRGBA(image.Rect(0, 0, CanvasW/50, CanvasH/50))
	draw.CatmullRom.Scale(tiny, tiny.Bounds(), img, coverCrop(img.Bounds(), dst.Bounds().Size()), draw.Src, nil)
	draw.CatmullRom.Scale(dst, dst.Bounds(), tiny, tiny.Bounds(), draw.Src, nil)
}
