package homework

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestNormalizePhoto(t *testing.T) {
	const limit = 8 << 20
	checkInvalid := func(t *testing.T, raw []byte) {
		t.Helper()
		out, err := NormalizePhoto(raw)
		if len(out) != 0 || err == nil || err.Error() != "invalid homework photo" {
			t.Fatalf("expected no image and a fixed error, got %d bytes, %v", len(out), err)
		}
	}
	normalize := func(t *testing.T, raw []byte, bounds image.Rectangle) image.Image {
		t.Helper()
		out, err := NormalizePhoto(raw)
		if err != nil || len(out) > limit || bytes.Contains(out, []byte("private-comment")) {
			t.Fatalf("expected a bounded, clean JPEG, got %d bytes, %v", len(out), err)
		}
		img, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil {
			t.Fatal(err)
		}
		if img.Bounds() != bounds {
			t.Fatalf("bounds = %v, want %v", img.Bounds(), bounds)
		}
		return img
	}
	encodePNG := func(t *testing.T, img image.Image) []byte {
		t.Helper()
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	var buf bytes.Buffer
	gray := image.NewGray(image.Rect(0, 0, 8192, 1))
	if err := jpeg.Encode(&buf, gray, nil); err != nil {
		t.Fatal(err)
	}
	const comment = "private-comment"
	annotated := append([]byte{0xff, 0xd8, 0xff, 0xfe, 0, byte(len(comment) + 2)}, comment...)
	annotated = append(annotated, buf.Bytes()[2:]...)
	padded := make([]byte, limit+1)
	copy(padded, annotated)
	t.Run("jpeg_at_limits", func(t *testing.T) {
		img := normalize(t, padded[:limit], gray.Bounds())
		if color.GrayModel.Convert(img.At(0, 0)).(color.Gray).Y > 3 {
			t.Fatal("lost black pixels")
		}
	})

	paper := image.NewNRGBA(image.Rect(0, 0, 24, 8))
	for y := range 8 {
		for x := range 24 {
			paper.SetNRGBA(x, y, color.NRGBA{A: []uint8{0, 128, 255}[x/8]})
		}
	}
	transparent := encodePNG(t, paper)
	t.Run("png_white_background", func(t *testing.T) {
		img := normalize(t, transparent, paper.Bounds())
		for i, want := range []int{255, 127, 0} {
			got := int(color.GrayModel.Convert(img.At(8*i+4, 4)).(color.Gray).Y)
			if got < want-3 || got > want+3 {
				t.Errorf("block %d gray = %d, want about %d", i, got, want)
			}
		}
	})

	buf.Reset()
	if err := gif.Encode(&buf, paper, nil); err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string][]byte{
		"empty":          nil,
		"disguised":      []byte("\xff\xd8private image.jpg"),
		"gif":            buf.Bytes(),
		"truncated_jpeg": annotated[:len(annotated)-2],
		"truncated_png":  transparent[:len(transparent)-1],
		"input_bytes":    padded,
		"width":          encodePNG(t, image.NewGray(image.Rect(0, 0, 8193, 1))),
		"height":         encodePNG(t, image.NewGray(image.Rect(0, 0, 1, 8193))),
	} {
		t.Run(name, func(t *testing.T) { checkInvalid(t, raw) })
	}
	t.Run("pixels", func(t *testing.T) {
		checkInvalid(t, encodePNG(t, image.NewGray(image.Rect(0, 0, 4001, 4000))))
	})
	t.Run("output_bytes", func(t *testing.T) {
		// Repeated high-frequency blocks compress well as PNG but expand as JPEG.
		img := image.NewGray(image.Rect(0, 0, 3600, 3600))
		for y := range 8 {
			for x := range img.Stride {
				i := 8*y + x%8
				img.Pix[y*img.Stride+x] = byte((uint64(0x394a3c1375c20deb) >> i & 1) * 255)
			}
		}
		for n := 8 * img.Stride; n < len(img.Pix); n *= 2 {
			copy(img.Pix[n:], img.Pix[:n])
		}
		raw := encodePNG(t, img)
		if len(raw) > limit {
			t.Fatal("test must fit the input limit")
		}
		checkInvalid(t, raw)
	})
}
