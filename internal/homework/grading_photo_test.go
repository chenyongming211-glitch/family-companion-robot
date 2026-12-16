package homework

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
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
func (e exercise) photo(t *testing.T, answer string, obscure bool) []byte {
	t.Helper()
	const unit = 12
	line := e.problem + "=" + answer
	sheet := image.NewRGBA(image.Rect(0, 0, (7*len(line)+6)*unit, 15*unit))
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
	if obscure {
		// Problem format is NN+NN or NN-NN.
		draw.Draw(sheet, image.Rect(24*unit, 3*unit, 38*unit, 12*unit), image.NewUniform(color.Gray{145}), image.Point{}, draw.Src)
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sheet); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}
