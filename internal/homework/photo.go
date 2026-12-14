package homework

import (
	"bytes"
	"errors"
	"image"
	"image/draw"
	"image/jpeg"
	_ "image/png"
)

const (
	maxPhotoBytes  = 8 << 20
	maxPhotoSide   = 8192
	maxPhotoPixels = 16_000_000
)

var errInvalidPhoto = errors.New("invalid homework photo")

// NormalizePhoto decodes one upright JPEG or PNG and returns a metadata-free JPEG.
// Clients must apply camera orientation before upload.
func NormalizePhoto(raw []byte) ([]byte, error) {
	if len(raw) == 0 || len(raw) > maxPhotoBytes {
		return nil, errInvalidPhoto
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || (format != "jpeg" && format != "png") ||
		cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxPhotoSide || cfg.Height > maxPhotoSide ||
		cfg.Width*cfg.Height > maxPhotoPixels {
		return nil, errInvalidPhoto
	}

	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, errInvalidPhoto
	}
	if opaque, ok := img.(interface{ Opaque() bool }); !ok || !opaque.Opaque() {
		bounds := img.Bounds()
		paper := image.NewRGBA(bounds)
		draw.Draw(paper, bounds, image.White, image.Point{}, draw.Src)
		draw.Draw(paper, bounds, img, bounds.Min, draw.Over)
		img = paper
	}

	var out bytes.Buffer
	if err := jpeg.Encode(&out, img, &jpeg.Options{Quality: 90}); err != nil || out.Len() > maxPhotoBytes {
		return nil, errInvalidPhoto
	}
	return out.Bytes(), nil
}
