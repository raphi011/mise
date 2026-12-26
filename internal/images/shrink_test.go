package images

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"testing"
)

func TestShrink(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)
	// Turned a quarter: 1000x2000 once upright.
	in := withOrientation(encodeJPEG(t, 2000, 1000), 6)
	if !bytes.Contains(in, []byte("Exif")) {
		t.Fatal("the upload has no metadata")
	}
	out, err := s.Shrink(t.Context(), bytes.NewReader(in), 1500, 400)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range [][2]int{{750, 1500}, {200, 400}} {
		cfg, err := jpeg.DecodeConfig(bytes.NewReader(out[i].Data))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Width != want[0] || cfg.Height != want[1] || out[i].Width != cfg.Width || out[i].Height != cfg.Height {
			t.Errorf("size %d: %dx%d, said %dx%d, want %v", i, cfg.Width, cfg.Height, out[i].Width, out[i].Height, want)
		}
		if bytes.Contains(out[i].Data, []byte("Exif")) {
			t.Error("metadata left")
		}
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("stored something: %v, %v", left, err)
	}
	for want, data := range map[error][]byte{
		ErrUnsupported: []byte("GIF89a"), ErrTooLarge: make([]byte, MaxUploadBytes+1), ErrTooManyPx: pngHeader(20000, 20000),
		ErrHEIC: []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"),
	} {
		if _, err := s.Shrink(t.Context(), bytes.NewReader(data), 1500); !errors.Is(err, want) {
			t.Errorf("%v, want %v", err, want)
		}
	}
}

// JPEG has no transparency: what shows through is white, not black.
func TestTransparent(t *testing.T) {
	s := New(t.TempDir())
	for _, edge := range []int{100, 1000} { // scaled down, and as it is
		img := image.NewNRGBA(image.Rect(0, 0, 200, 100))
		img.SetNRGBA(0, 0, color.NRGBA{A: 1})
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		out, err := s.Shrink(t.Context(), &b, edge)
		if err != nil {
			t.Fatal(err)
		}
		got, err := jpeg.Decode(bytes.NewReader(out[0].Data))
		if err != nil {
			t.Fatal(err)
		}
		if r, g, bl, _ := got.At(50, 25).RGBA(); min(r, g, bl) < 0xf000 {
			t.Errorf("edge %d: %x %x %x, want white", edge, r, g, bl)
		}
	}
}
