package main

import (
	"image"
	"testing"
)

// Colours stored multiplied by the alpha come back straight whether this macOS divides or not.
func TestMultipliedColoursAreDividedOnce(t *testing.T) {
	if err := probe(); err != nil {
		t.Skip(err)
	}
	before := dividesAlpha
	t.Cleanup(func() { dividesAlpha = before })
	c, err := readContainer(multipliedPicture)
	if err != nil || !c.multiplied {
		t.Fatal(c, err)
	}
	red := func() byte {
		img, err := systemPicture(multipliedPicture, c)
		if err != nil {
			t.Fatal(err)
		}
		return img.NRGBAAt(256, 256).R
	}
	if got := red(); got < 235 || got > 243 {
		t.Errorf("red is %d, want 239", got)
	}

	// As a macOS that leaves them as they are stored.
	using(t, func([]byte) (*image.NRGBA, bool, error) {
		img := image.NewNRGBA(image.Rect(0, 0, 512, 512))
		for i := 0; i < len(img.Pix); i += 4 {
			copy(img.Pix[i:], []byte{120, 61, 31, 128})
		}
		return img, false, nil
	})
	dividesAlpha = func() bool { return isDivided(decodeWith(multipliedPicture)) }
	if got := red(); got != 239 {
		t.Errorf("red is %d, want 239", got)
	}
}
