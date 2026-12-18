package security

import (
	"errors"
	"image"
	"image/color"
	"image/draw"
	"testing"
)

func TestQRBudgetRejectsRatherThanSkipping(t *testing.T) {
	img := image.NewGray(image.Rect(0, 0, 22, 22))
	if found, err := scanQRCode(img, 20_000); found || err != nil {
		t.Fatalf("plain image within budget: found=%v, err=%v", found, err)
	}
	if found, err := scanQRCode(img, 1); found || !errors.Is(err, ErrQRBudget) {
		t.Fatalf("one-unit budget must fail closed: found=%v, err=%v", found, err)
	}
}

func TestQRRecognizesFinderTriad(t *testing.T) {
	for _, invert := range []bool{false, true} {
		img := image.NewGray(image.Rect(0, 0, 100, 100))
		fg, bg := color.Gray{Y: 0}, color.Gray{Y: 255}
		if invert {
			fg, bg = bg, fg
		}
		draw.Draw(img, img.Bounds(), image.NewUniform(bg), image.Point{}, draw.Src)
		for _, origin := range []image.Point{{20, 20}, {62, 20}, {20, 62}} {
			for y := range 7 {
				for x := range 7 {
					if x == 0 || x == 6 || y == 0 || y == 6 || (x >= 2 && x <= 4 && y >= 2 && y <= 4) {
						r := image.Rect(x*3, y*3, x*3+3, y*3+3).Add(origin)
						draw.Draw(img, r, image.NewUniform(fg), image.Point{}, draw.Src)
					}
				}
			}
		}
		if found, err := ScanQRCode(img); !found || err != nil {
			t.Fatalf("QR finder triad (inverted=%v): found=%v, err=%v", invert, found, err)
		}
	}
}
