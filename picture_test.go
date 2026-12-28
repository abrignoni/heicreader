package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"os"
	"strings"
	"testing"
)

// using puts a stand-in for the system decoder in place for one test.
func using(t *testing.T, f func([]byte) (*image.NRGBA, bool, error)) {
	t.Helper()
	before := decodeWith
	decodeWith, probeResult = f, nil
	t.Cleanup(func() { decodeWith, probeResult = before, nil })
}

func isProbe(data []byte) bool { return len(data) == len(probePicture) }

func goodProbe() *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, 1024, 1024))
	for y := 0; y < 1024; y++ {
		for x := 0; x < 1024; x++ {
			c := color.NRGBA{0, 0, 255, 255}
			if x >= 256 && x < 768 && y >= 256 && y < 768 {
				c = color.NRGBA{255, 0, 0, 255}
			}
			img.SetNRGBA(x, y, c)
		}
	}
	return img
}

// answers stands in for a decoder that reads the test picture as probe says and every other
// file as file says.
func answers(probe, file error) func([]byte) (*image.NRGBA, bool, error) {
	return func(data []byte) (*image.NRGBA, bool, error) {
		if isProbe(data) {
			if probe != nil {
				return nil, true, probe
			}
			return goodProbe(), true, nil
		}
		return image.NewNRGBA(image.Rect(0, 0, 2, 2)), true, file
	}
}

func TestAFailedDecodeNamesItsReason(t *testing.T) {
	refused := errors.New("refused")
	for name, c := range map[string]struct {
		probe, file error
		fixture     string
		unavailable bool
		says        string
	}{
		"a computer without a decoder":   {refused, refused, "plain.heic", true, "no HEVC decoder"},
		"a file the decoder refuses":     {nil, refused, "plain.heic", false, "refused"},
		"no memory for the file":         {nil, errMemory, "plain.heic", false, "no memory"},
		"no memory for either":           {errMemory, errMemory, "plain.heic", false, "no memory"},
		"no memory for the test only":    {errMemory, refused, "plain.heic", false, "refused"},
		"an empty picture":               {nil, nil, "plain.heic", false, "damaged"},
		"an empty picture, with alpha":   {nil, nil, "grid_alpha.heic", false, "no picture could be read"},
		"an empty picture, no decoder":   {refused, nil, "plain.heic", true, "no HEVC decoder"},
		"a decoder missing for one file": {nil, &noDecoderError{"x"}, "plain.heic", false, "does not take this file: x"},
		"a decoder missing by its word":  {&noDecoderError{"x"}, &noDecoderError{"x"}, "plain.heic", true, "(x)"},
	} {
		using(t, answers(c.probe, c.file))
		_, err := decode(fixture(t, c.fixture))
		if err == nil {
			t.Errorf("%s: no error", name)
			continue
		}
		if got := failed(err).Unavailable; got != c.unavailable || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: unavailable %v, %q", name, got, err)
		}
		if strings.Contains(err.Error(), "damaged") && c.says != "damaged" {
			t.Errorf("%s: called damaged: %q", name, err)
		}
	}
}

func TestATestPictureInTheWrongColoursIsNoDecoder(t *testing.T) {
	using(t, func([]byte) (*image.NRGBA, bool, error) {
		img := goodProbe()
		for i := range img.Pix {
			img.Pix[i] = 128
		}
		return img, true, nil
	})
	if err := probe(); err == nil || !failed(err).Unavailable {
		t.Errorf("got %v", err)
	}
}

func TestTurns(t *testing.T) {
	// 1 2 3
	// 4 5 6
	src := image.NewNRGBA(image.Rect(0, 0, 3, 2))
	for i := 0; i < 6; i++ {
		src.Pix[i*4] = byte(i + 1)
	}
	for _, c := range []struct {
		t    turn
		w    int
		want string
	}{
		{turn{false, 0}, 3, "123456"},
		{turn{false, 1}, 2, "362514"},
		{turn{false, 2}, 3, "654321"},
		{turn{false, 3}, 2, "415263"},
		{turn{true, 0}, 3, "456123"},
		{turn{true, 1}, 3, "321654"},
	} {
		got := c.t.apply(src)
		s := ""
		for i := 0; i < len(got.Pix); i += 4 {
			s += string(rune('0' + got.Pix[i]))
		}
		if s != c.want || got.Rect.Dx() != c.w {
			t.Errorf("%+v: %s, %d wide; want %s, %d wide", c.t, s, got.Rect.Dx(), c.want, c.w)
		}
	}
}

func TestContainer(t *testing.T) {
	c, err := readContainer(fixture(t, "orientation.heic"))
	if err != nil || len(c.turns) == 0 || c.hasAlpha {
		t.Errorf("orientation.heic: %+v, %v", c, err)
	}
	if c, err = readContainer(fixture(t, "grid_alpha.heic")); err != nil || !c.hasAlpha {
		t.Errorf("grid_alpha.heic: %+v, %v", c, err)
	}
	plain := fixture(t, "plain.heic")
	if _, err = readContainer(append(append([]byte{}, plain...), "appended"...)); err != nil {
		t.Errorf("data after the boxes: %v", err)
	}
	for n := 0; n < len(plain); n++ {
		// The first box on its own is a whole file without pictures, left to the decoder.
		if _, err := readContainer(plain[:n]); err == nil && n != int(plain[3]) {
			t.Fatalf("cut to %d of %d bytes: accepted", n, len(plain))
		}
	}
	// Any byte changed: an answer, never a crash.
	for i := range plain {
		for _, v := range []byte{0, 1, 0x7f, 0xff} {
			bad := append([]byte{}, plain...)
			bad[i] = v
			readContainer(bad)
		}
	}
}

func TestPropertiesInSeveralBoxesAreAllRead(t *testing.T) {
	one := func(item, property byte) box {
		return box{"ipma", []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, item, 1, property}}
	}
	got := associations([]box{one(1, 3), {"ipco", nil}, one(1, 4), one(2, 0x85)})
	if len(got[1]) != 2 || got[1][0] != 3 || got[1][1] != 4 || len(got[2]) != 1 || got[2][0] != 5 {
		t.Errorf("got %v", got)
	}
}

func TestAnItemListOfNothingEnds(t *testing.T) {
	// 65535 items with 65535 pieces each, and no bytes for any piece.
	iloc := make([]byte, 8+65535*6)
	binary.BigEndian.PutUint16(iloc[6:], 65535)
	for i := 8; i < len(iloc); i += 6 {
		binary.BigEndian.PutUint16(iloc[i+4:], 65535)
	}
	if err := checkExtents(iloc, 1<<20, 0); err == nil {
		t.Error("accepted")
	}
}

func TestAProfileIsAddedOnlyWhenTheMatrixAllowsIt(t *testing.T) {
	for _, name := range []string{"plain.heic", "orientation.heic", "grid_alpha.heic"} {
		data := fixture(t, name)
		out := withProfile(data)
		if bytes.Equal(out, data) || !bytes.Contains(out, displayP3) {
			t.Fatalf("%s: no profile", name)
		}
		before, err := readContainer(data)
		after, err2 := readContainer(out)
		if err != nil || err2 != nil || len(before.turns) != len(after.turns) || before.hasAlpha != after.hasAlpha {
			t.Errorf("%s: %+v, %v and %+v, %v", name, before, err, after, err2)
		}
		other := append([]byte{}, data...)
		for at := 0; ; {
			i := bytes.Index(other[at:], []byte("colrnclx"))
			if i < 0 {
				break
			}
			at += i + 8
			other[at+5] = 1 // BT.709
		}
		if !bytes.Equal(withProfile(other), other) {
			t.Errorf("%s: a file that states BT.709 was changed", name)
		}
		if tail := append(append([]byte{}, data...), "tail"...); !bytes.Equal(withProfile(tail), tail) {
			t.Errorf("%s: a file with data after its boxes was changed", name)
		}
	}
}

// Files without a colour box: Windows takes BT.709 for them too, so they get one.
func TestAFileWithoutAColourBoxGetsOne(t *testing.T) {
	data := fixture(t, "plain.heic")
	at := bytes.Index(data, []byte("colr"))
	if at < 0 {
		t.Fatal("no colour box to take away")
	}
	copy(data[at:], "free")
	out := withProfile(data)
	top, _ := boxes(out)
	parts, _ := boxes(find(top, "meta")[4:])
	iprp, _ := boxes(find(parts, "iprp"))
	props, _ := boxes(find(iprp, "ipco"))
	if len(props) == 0 || props[len(props)-1].typ != "colr" || !bytes.HasSuffix(props[len(props)-1].body, displayP3) {
		t.Fatal("no colour box")
	}
	before, _ := boxes(data)
	parts, _ = boxes(find(before, "meta")[4:])
	old, _ := boxes(find(parts, "iprp"))
	pitm := fields{b: find(parts, "pitm")}
	primary := pitm.uint(pitm.wide(pitm.uint(4)>>24 > 0))
	was, is := associations(old), associations(iprp)
	if n := len(was[primary]); len(is[primary]) != n+1 || is[primary][n] != len(props) {
		t.Errorf("the primary picture had %v and has %v of %d", was[primary], is[primary], len(props))
	}
	for item := range was {
		if item != primary && len(was[item]) != len(is[item]) {
			t.Errorf("item %d had %v and has %v", item, was[item], is[item])
		}
	}
}

// A computer that runs out of memory half way must not make whole tiles look lost.
func TestNoMemoryIsNotALostTile(t *testing.T) {
	data, err := os.ReadFile("tests/data/grid_alpha.heic")
	if err != nil {
		t.Fatal(err)
	}
	for first := 1; first <= 3; first++ {
		calls := 0
		using(t, func([]byte) (*image.NRGBA, bool, error) {
			if calls++; calls >= first {
				return nil, true, errMemory
			}
			img := image.NewNRGBA(image.Rect(0, 0, 1100, 700))
			img.Pix[0] = 1
			return img, true, nil
		})
		if _, err := readablePart(data); !errors.Is(err, errMemory) {
			t.Errorf("no memory from call %d on: %v", first, err)
		}
	}
}
