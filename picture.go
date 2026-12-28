package main

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"image"
)

// systemDecode is the one call each operating system answers in its own file: it has the
// system decode the primary picture and returns it as 8-bit RGBA with straight alpha, in the
// colour values the file stores. turned says whether the system applied the file's rotation
// and mirroring already.
//
// dropsAlpha says whether the system leaves the transparency out. It is then read as a
// picture of its own.
//
// dividesAlpha() says whether the system itself undoes colours stored multiplied by the alpha.
//
//	decode_darwin.go   ImageIO
//	decode_windows.go  Windows Imaging Component
//	decode_linux.go    libheif.so.1, when it is installed

var decodeWith = systemDecode // tests put their own here

// noDecoderError means this computer cannot decode HEVC at all.
type noDecoderError struct{ detail string }

// errMemory says nothing about the file or the decoder.
var errMemory = errors.New("the system has no memory for the picture")

func (e *noDecoderError) Error() string {
	if e.detail == "" {
		return "this computer has no HEVC decoder. " + installHint
	}
	return "this computer has no HEVC decoder (" + e.detail + "). " + installHint
}

// probe.heic is a 1024x1024 picture, blue with a red block at x 256-767, y 256-767. It is as
// large as a real picture so a decoder that refuses tiny ones still answers for real ones.
//
//go:embed probe.heic
var probePicture []byte

var probeResult *error

// probe decodes the picture this program carries, the same way as any other, once per run.
func probe() error {
	if probeResult == nil {
		err := checkProbe(systemPicture(probePicture, container{}))
		if errors.Is(err, errMemory) {
			return err
		}
		probeResult = &err
	}
	return *probeResult
}

func checkProbe(img *image.NRGBA, err error) error {
	if err != nil {
		var none *noDecoderError
		if errors.As(err, &none) || errors.Is(err, errMemory) {
			return err
		}
		return &noDecoderError{err.Error()}
	}
	if img.Rect.Dx() != 1024 || img.Rect.Dy() != 1024 {
		return &noDecoderError{"a test picture came back in the wrong size"}
	}
	in, out := img.NRGBAAt(512, 512), img.NRGBAAt(64, 64)
	if in.R < 180 || in.B > 80 || out.B < 180 || out.R > 80 {
		return &noDecoderError{"a test picture came back with the wrong colours"}
	}
	return nil
}

// decode reads the primary picture. When the system cannot, the test picture decides whether
// the file or the computer is the reason.
func decode(data []byte) (*image.NRGBA, error) {
	c, err := readContainer(data)
	if err != nil {
		return nil, err // true of the file whatever this computer can decode
	}
	img, err := systemPicture(data, c)
	if err != nil {
		var missing, here *noDecoderError
		if errors.Is(err, errMemory) || !errors.As(probe(), &missing) {
			// Seen once on Windows: a sound file refused right after the helper started. Ask twice.
			if img, again := systemPicture(data, c); again == nil {
				return img, nil
			}
			if errors.As(err, &here) {
				err = fmt.Errorf("the system decoder does not take this file: %s", here.detail)
			}
			return nil, err
		}
		return nil, missing
	}
	return img, nil
}

func systemPicture(data []byte, c container) (*image.NRGBA, error) {
	img, turned, err := decodeWith(data)
	if err != nil {
		return nil, err
	}
	if c.alpha != nil {
		if err := addAlpha(img, c.alpha); err != nil {
			return nil, err
		}
	}
	if c.multiplied && !dividesAlpha() {
		divideByAlpha(img)
	}
	// ImageIO answers a damaged file with an empty picture and no error.
	if len(bytes.Trim(img.Pix, "\x00")) == 0 {
		if c.hasAlpha {
			return nil, errors.New("no picture could be read: the result is fully transparent")
		}
		return nil, errors.New("the file is damaged: the system decoder returned an empty picture")
	}
	if !turned {
		for _, t := range c.turns {
			img = t.apply(img)
		}
	}
	return img, nil
}

// addAlpha reads the alpha picture and puts it in img. It carries the same rotation and
// mirroring as the picture it belongs to.
func addAlpha(img *image.NRGBA, file []byte) error {
	alpha, _, err := decodeWith(file)
	if err != nil {
		return fmt.Errorf("the transparency could not be read: %w", err)
	}
	if alpha.Rect != img.Rect {
		return errors.New("the transparency could not be read: it is not the size of the picture")
	}
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i+3] = alpha.Pix[i]
	}
	return nil
}

// divideByAlpha gives straight colours back to a picture stored multiplied by its alpha.
func divideByAlpha(img *image.NRGBA) {
	for i := 0; i < len(img.Pix); i += 4 {
		if a := int(img.Pix[i+3]); a > 0 && a < 255 {
			for j := i; j < i+3; j++ {
				img.Pix[j] = byte(min(255, (int(img.Pix[j])*255+a/2)/a))
			}
		}
	}
}

func (t turn) apply(src *image.NRGBA) *image.NRGBA {
	w, h := src.Rect.Dx(), src.Rect.Dy()
	if !t.mirror && t.value == 0 {
		return src
	}
	outW, outH := w, h
	if !t.mirror && t.value&1 == 1 {
		outW, outH = h, w
	}
	out := image.NewNRGBA(image.Rect(0, 0, outW, outH))
	for y := 0; y < h; y++ {
		row := src.Pix[y*src.Stride:]
		for x := 0; x < w; x++ {
			var dx, dy int
			switch {
			case t.mirror && t.value == 0:
				dx, dy = x, h-1-y
			case t.mirror:
				dx, dy = w-1-x, y
			case t.value == 1:
				dx, dy = y, w-1-x
			case t.value == 2:
				dx, dy = w-1-x, h-1-y
			default:
				dx, dy = h-1-y, x
			}
			copy(out.Pix[dy*out.Stride+dx*4:][:4], row[x*4:][:4])
		}
	}
	return out
}
