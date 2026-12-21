package render

import (
	"embed"
	"fmt"
	"math"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
)

//go:embed fonts/*.ttf
var fontFS embed.FS

// fontKind selects one of the embedded typefaces.
type fontKind int

const (
	fontRegular fontKind = iota // body text, Cyrillic-capable
	fontBold                    // headings and large numbers
	fontMono                    // tabular figures (prices, balances)
)

// fontSet parses the embedded fonts once and caches sized faces. The embedded
// fonts travel inside the binary, so no system fonts are required at runtime.
type fontSet struct {
	parsed   map[fontKind]*opentype.Font
	fallback font.Face // regular 24px, used if a size cannot be built

	mu    sync.Mutex
	cache map[faceKey]font.Face
}

// faceKey identifies one cached face; a struct key avoids formatting a string
// on every text call.
type faceKey struct {
	kind fontKind
	size float64
}

func newFace(f *opentype.Font, size float64) (font.Face, error) {
	face, err := opentype.NewFace(f, &opentype.FaceOptions{Size: size, DPI: 72, Hinting: font.HintingFull})
	if err != nil {
		return nil, fmt.Errorf("build %.1fpx face: %w", size, err)
	}
	return face, nil
}

func loadFonts() (*fontSet, error) {
	files := map[fontKind]string{
		fontRegular: "fonts/DejaVuSans.ttf",
		fontBold:    "fonts/DejaVuSans-Bold.ttf",
		fontMono:    "fonts/DejaVuSansMono-Bold.ttf",
	}
	parsed := make(map[fontKind]*opentype.Font, len(files))
	for kind, name := range files {
		b, err := fontFS.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read embedded font %s: %w", name, err)
		}
		f, err := opentype.Parse(b)
		if err != nil {
			return nil, fmt.Errorf("parse font %s: %w", name, err)
		}
		parsed[kind] = f
	}
	fallback, err := newFace(parsed[fontRegular], 24)
	if err != nil {
		return nil, err
	}
	return &fontSet{parsed: parsed, fallback: fallback, cache: make(map[faceKey]font.Face)}, nil
}

// face returns a cached face for the given kind and pixel size (DPI 72 makes
// the point size equal to the pixel height).
func (fs *fontSet) face(kind fontKind, size float64) font.Face {
	key := faceKey{kind: kind, size: math.Round(size*10) / 10}

	fs.mu.Lock()
	defer fs.mu.Unlock()
	if f, ok := fs.cache[key]; ok {
		return f
	}
	f, err := newFace(fs.parsed[kind], key.size)
	if err != nil {
		// Only a non-positive or absurd size fails; the layout never asks for
		// one, and a readable fallback beats a blank frame.
		f = fs.fallback
	}
	fs.cache[key] = f
	return f
}
