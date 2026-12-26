package homework

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"testing"
)

// Five pixels per row, high bit on the left. No system fonts or saved photos.
var worksheetGlyphs = map[rune][7]byte{
	'0': {14, 17, 17, 17, 17, 17, 14}, '1': {4, 12, 4, 4, 4, 4, 14},
	'2': {14, 17, 1, 2, 4, 8, 31}, '3': {30, 1, 1, 14, 1, 1, 30},
	'4': {2, 6, 10, 18, 31, 2, 2}, '5': {31, 16, 16, 30, 1, 1, 30},
	'6': {14, 16, 16, 30, 17, 17, 14}, '7': {31, 1, 2, 4, 8, 8, 8},
	'8': {14, 17, 17, 14, 17, 17, 14}, '9': {14, 17, 17, 15, 1, 1, 14},
	'+': {0, 4, 4, 31, 4, 4, 0}, '-': {0, 0, 0, 31, 0, 0, 0}, '=': {0, 0, 31, 0, 31, 0, 0},
}

// Render a single printed expression and a blue answer. Obscure one
// operand completely; this tests missing information, not camera blur.
func (e exercise) photo(t *testing.T, answer, view string) []byte {
	t.Helper()
	const unit = 12
	line := e.problem + "=" + answer
	width := (7*len(line) + 6) * unit
	boxed := view == "covered" || view == "blank"
	if boxed {
		width += 14 * unit // Reserve two digits without printing an answer.
	}
	sheet := image.NewRGBA(image.Rect(0, 0, width, 15*unit))
	draw.Draw(sheet, sheet.Bounds(), image.White, image.Point{}, draw.Src)
	ink := image.Black
	for i, ch := range line {
		glyph, ok := worksheetGlyphs[ch]
		if !ok {
			t.Fatal("unknown worksheet glyph")
		}
		for y, row := range glyph {
			for x := 0; x < 5; x++ {
				if row&(16>>x) == 0 {
					continue
				}
				left, top := (4+i*7+x)*unit, (4+y)*unit
				draw.Draw(sheet, image.Rect(left, top, left+unit, top+unit), ink, image.Point{}, draw.Src)
			}
		}
		if ch == '=' {
			ink = image.NewUniform(color.RGBA{20, 58, 170, 255})
		}
	}
	if boxed {
		box := image.Rect(544, 32, 704, 144)
		fill := image.White
		if view == "covered" {
			fill = image.NewUniform(color.Gray{145})
		}
		draw.Draw(sheet, box, image.Black, image.Point{}, draw.Src)
		draw.Draw(sheet, box.Inset(8), fill, image.Point{}, draw.Src)
	}
	if view == "obscured" || view == "masked" {
		// Problem format is NN+NN or NN-NN.
		draw.Draw(sheet, image.Rect(24*unit, 3*unit, 38*unit, 12*unit), image.NewUniform(color.Gray{145}), image.Point{}, draw.Src)
	}
	switch view {
	case "upright", "tilted", "perspective", "masked":
		sheet = angleFrame(sheet, view)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sheet); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// Use a common canvas for all four views. Map destination pixels back
// to the printed strip, without EXIF or any camera-specific metadata.
func angleFrame(sheet *image.RGBA, view string) *image.RGBA {
	frame := image.NewRGBA(image.Rect(0, 0, 864, 360))
	draw.Draw(frame, frame.Bounds(), image.White, image.Point{}, draw.Src)
	center := sheet.Bounds().Max.Div(2)
	s, c := math.Sincos(math.Pi / 12)
	for y := 0; y < 360; y++ {
		for x := 0; x < 864; x++ {
			u, v := float64(x-432), float64(y-180)
			switch view {
			case "tilted":
				u, v = c*u+s*v, c*v-s*u
			case "perspective", "masked":
				// The right edge recedes from the camera.
				scale := 1600 / (1600 - u)
				u, v = u*scale, v*scale
			}
			p := center.Add(image.Pt(int(math.Floor(u)), int(math.Floor(v))))
			if p.In(sheet.Bounds()) {
				frame.SetRGBA(x, y, sheet.RGBAAt(p.X, p.Y))
			}
		}
	}
	return frame
}

// Read the actual request, checking the printed 36+27= independently of
// worksheetGlyphs and every pixel in the outlined answer box.
func checkBlankPhoto(t *testing.T, view, url string) {
	t.Helper()
	img, err := jpeg.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimPrefix(url, "data:image/jpeg;base64,"))))
	if err != nil || img.Bounds() != image.Rect(0, 0, 744, 180) {
		t.Fatalf("%s: invalid worksheet frame", view)
	}
	check := func(x, y, want int) {
		r, g, b, _ := img.At(x, y).RGBA()
		for _, channel := range []uint32{r, g, b} {
			if d := int(channel>>8) - want; d < -25 || d > 25 {
				t.Fatalf("%s: unexpected color at (%d,%d), want gray %d", view, x, y, want)
			}
		}
	}
	for row, line := range []string{
		"####... .###... ....... .###... #####.. .....",
		"....#.. #...... ..#.... #...#.. ....#.. .....",
		"....#.. #...... ..#.... ....#.. ...#... #####",
		".###... ####... #####.. ...#... ..#.... .....",
		"....#.. #...#.. ..#.... ..#.... .#..... #####",
		"....#.. #...#.. ..#.... .#..... .#..... .....",
		"####... .###... ....... #####.. .#..... .....",
	} {
		for col, cell := range strings.ReplaceAll(line, " ", "") {
			want := 255
			if cell == '#' {
				want = 0
			}
			check(54+12*col, 54+12*row, want)
		}
	}
	fill := 255
	if view == "covered" {
		fill = 145
	}
	for y := 32; y < 144; y++ {
		for x := 544; x < 704; x++ {
			if image.Pt(x, y).In(image.Rect(552, 40, 696, 136)) {
				check(x, y, fill)
			} else {
				check(x, y, 0)
			}
		}
	}
}

// Check the outbound JPEG independently of the renderer. Project all cell
// centers forward, including the white spaces and the hidden operand.
func checkAnglePhoto(t *testing.T, view, url string) {
	t.Helper()
	img, err := jpeg.Decode(base64.NewDecoder(base64.StdEncoding, strings.NewReader(strings.TrimPrefix(url, "data:image/jpeg;base64,"))))
	if err != nil || img.Bounds() != image.Rect(0, 0, 864, 360) {
		t.Fatalf("%s: invalid worksheet frame", view)
	}
	for i, ch := range "36+27=53" {
		for row, bits := range worksheetGlyphs[ch] {
			for col := 0; col < 5; col++ {
				x, y := float64(12*(7*i+col)-318), float64(12*row-36)
				switch view {
				case "tilted":
					s, c := math.Sincos(math.Pi / 12)
					x, y = c*x-s*y, s*x+c*y
				case "perspective", "masked":
					scale := 1600 / (1600 + x)
					x, y = x*scale, y*scale
				}
				p := image.Pt(432+int(math.Round(x)), 180+int(math.Round(y)))
				r, g, b, _ := img.At(p.X, p.Y).RGBA()
				r, g, b = r>>8, g>>8, b>>8
				var ok bool
				switch {
				case view == "masked" && (i == 3 || i == 4):
					ok = r > 120 && r < 170 && g > 120 && g < 170 && b > 120 && b < 170
				case bits&(16>>col) == 0:
					ok = r > 220 && g > 220 && b > 220
				case i >= 6:
					ok = r < 70 && g < 110 && b > 120
				default:
					ok = r < 50 && g < 50 && b < 50
				}
				if !ok {
					t.Fatalf("%s: wrong worksheet cell for %c at %v (RGB %d %d %d)", view, ch, p, r, g, b)
				}
			}
		}
	}
}
