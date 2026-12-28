package main

import (
	"encoding/binary"
	"errors"
	"image"
)

// part is what could be read of a damaged picture stored in tiles, the way phones store photos.
// The tiles that could not be read are fully transparent.
type part struct {
	img         *image.NRGBA
	tiles, read int
}

var errNotTiled = errors.New("the picture is not stored in tiles, so no part of it can be read")
var errNoTile = errors.New("no part of the picture could be read")

// place is where an item's data is, and where in the file the item list says so.
type place struct {
	method, reference, start, length uint64
	base, offset, size               int // positions of the three numbers
	extents                          uint64
}

// tiled is a picture stored in tiles, in a copy of the file.
type tiled struct {
	data                      []byte
	baseSize, offSize, lenLen int
	places                    map[uint64]place
	tiles                     []uint64 // item numbers, row by row
	cols, width, height       int
	tileW, tileH              int
	turns                     []turn
}

// readablePart decodes what is left of a damaged picture: of a file cut short, the tiles that
// are whole, and of any other the tiles the system decoder takes. A system decoder refuses the
// whole picture for one bad tile, so it gets a copy in which the bad ones point at the data of
// a good one. What it then shows in their place is wiped.
func readablePart(data []byte) (part, error) {
	t, err := readTiles(data)
	if err != nil {
		return part{}, err
	}
	var whole []int
	for i, id := range t.tiles {
		p := t.places[id]
		if p.reference != 0 || p.method != 0 || p.length == 0 || !p.fits(len(t.data)) {
			continue
		}
		// HEVC data never ends in a zero byte, so this tile was not written to its end, or was
		// overwritten. libheif would show it as a plain area.
		if t.data[p.start+p.length-1] != 0 {
			whole = append(whole, i)
		}
	}
	// The first good tile takes the place of every other one.
	for len(whole) > 0 {
		donor := t.tiles[whole[0]]
		img, err := t.decode(donor, whole[:1])
		if err == nil {
			rest, err := t.good(donor, whole[1:])
			if err != nil {
				return part{}, err
			}
			good := append([]int{whole[0]}, rest...)
			if len(good) > 1 {
				if img, err = t.decode(donor, good); err != nil {
					return part{}, err
				}
			}
			t.wipe(img, good)
			for _, turn := range t.turns {
				img = turn.apply(img)
			}
			return part{img, len(t.tiles), len(good)}, nil
		}
		var none *noDecoderError
		if errors.As(probe(), &none) {
			return part{}, none
		}
		if errors.Is(err, errMemory) {
			return part{}, err
		}
		whole = whole[1:]
	}
	return part{}, errNoTile
}

// good returns the tiles of list that the decoder takes, by halving the list until every half
// is either taken or a single tile. Without memory for the picture it says nothing about the tiles.
func (t *tiled) good(donor uint64, list []int) ([]int, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if _, err := t.decode(donor, list); err == nil {
		return list, nil
	} else if errors.Is(err, errMemory) {
		return nil, err
	}
	if len(list) == 1 {
		return nil, nil
	}
	half := len(list) / 2
	first, err := t.good(donor, list[:half])
	if err != nil {
		return nil, err
	}
	second, err := t.good(donor, list[half:])
	return append(append([]int{}, first...), second...), err
}

// decode decodes the picture with the tiles of list as they are and every other tile, and
// every item whose data is missing, replaced by donor.
func (t *tiled) decode(donor uint64, list []int) (*image.NRGBA, error) {
	out := append([]byte{}, t.data...)
	keep := map[uint64]bool{donor: true}
	for _, i := range list {
		keep[t.tiles[i]] = true
	}
	for _, id := range t.tiles {
		if !keep[id] {
			t.point(out, id, donor)
		}
	}
	for id, p := range t.places {
		if p.method == 0 && p.reference == 0 && !p.fits(len(out)) {
			t.point(out, id, donor)
		}
	}
	img, _, err := decodeWith(out)
	if err != nil {
		return nil, err
	}
	if img.Rect.Dx() != t.width || img.Rect.Dy() != t.height {
		return nil, errors.New("the system decoder returned another size than the file states")
	}
	for _, b := range img.Pix {
		if b != 0 {
			return img, nil
		}
	}
	return nil, errNoTile // what ImageIO answers for a picture with a damaged tile
}

func (p place) fits(size int) bool {
	return p.start <= uint64(size) && p.length <= uint64(size)-p.start
}

func (t *tiled) point(out []byte, id, donor uint64) {
	p, d := t.places[id], t.places[donor]
	if p.extents != 1 {
		return
	}
	put(out[p.base:][:t.baseSize], 0)
	if t.offSize > 0 {
		put(out[p.offset:][:t.offSize], d.start)
	} else {
		put(out[p.base:][:t.baseSize], d.start)
	}
	put(out[p.size:][:t.lenLen], d.length)
}

func put(b []byte, v uint64) {
	for i := len(b) - 1; i >= 0; i-- {
		b[i] = byte(v)
		v >>= 8
	}
}

// wipe makes every tile fully transparent that is not in good, and all others opaque.
func (t *tiled) wipe(img *image.NRGBA, good []int) {
	read := map[int]bool{}
	for _, i := range good {
		read[i] = true
	}
	for y := 0; y < t.height; y++ {
		row := img.Pix[y*img.Stride:][:t.width*4]
		for x := 0; x < t.width; x++ {
			if read[y/t.tileH*t.cols+x/t.tileW] {
				row[x*4+3] = 255
			} else {
				copy(row[x*4:][:4], []byte{0, 0, 0, 0})
			}
		}
	}
}

// readTiles finds the tiles of the primary picture, and makes the copy of the file that
// decode works on: its last box ends where the file ends, the rotation is left to the caller,
// and the transparency is left out, because its tiles are at the end and are the first to go.
func readTiles(original []byte) (*tiled, error) {
	if len(original) < 12 || string(original[4:8]) != "ftyp" {
		return nil, errors.New("not a HEIC or HEIF file")
	}
	data := append(make([]byte, 0, len(original)), original...)
	data = data[:len(data):len(data)]
	top, _ := boxes(data)
	end := 0
	for _, b := range top {
		end = cap(data) - cap(b.body) + len(b.body)
	}
	if left := data[end:]; len(left) >= 8 {
		// The box that was cut.
		if size := binary.BigEndian.Uint32(left); size == 1 && len(left) >= 16 {
			binary.BigEndian.PutUint64(left[8:], uint64(len(left)))
		} else if size >= 8 {
			binary.BigEndian.PutUint32(left, uint32(len(left)))
		}
	}
	at := func(b []byte) int { return len(data) - cap(b) }
	meta := find(top, "meta")
	if len(meta) < 4 {
		return nil, errNoTile
	}
	parts, err := boxes(meta[4:])
	if err != nil {
		return nil, err
	}
	pitm := fields{b: find(parts, "pitm")}
	primary := pitm.uint(pitm.wide(pitm.uint(4)>>24 > 0))
	t := &tiled{data: data, places: map[uint64]place{}}
	if err := t.readPlaces(find(parts, "iloc"), at); err != nil {
		return nil, err
	}
	if iref := find(parts, "iref"); len(iref) >= 4 {
		list, _ := boxes(iref[4:])
		for _, x := range list {
			f := fields{b: x.body}
			from := f.uint(f.wide(iref[0] > 0))
			switch {
			case x.typ == "dimg" && from == primary:
				for n := f.uint(2); n > 0; n-- {
					t.tiles = append(t.tiles, f.uint(f.wide(iref[0] > 0)))
				}
				if f.short {
					return nil, errCut
				}
			case x.typ == "auxl":
				copy(data[at(x.body)-4:], "free")
			}
		}
	}
	// The grid: version, flags, rows and columns less one, width, height.
	p := t.places[primary]
	from := data
	if p.method == 1 {
		from = find(parts, "idat")
	}
	if pitm.short || len(t.tiles) == 0 || p.extents != 1 || p.length < 8 {
		return nil, errNotTiled
	}
	if !p.fits(len(from)) {
		return nil, errNoTile
	}
	g := fields{b: from[p.start:][:p.length]}
	head := g.uint(4)
	w, h, err := checkSize(g.uint(g.wide(head>>16&1 == 1)), g.uint(g.wide(head>>16&1 == 1)))
	rows, cols := int(head>>8&255)+1, int(head&255)+1
	if err != nil || g.short || rows*cols != len(t.tiles) {
		return nil, errNotTiled
	}
	t.width, t.height, t.cols = w, h, cols

	iprp, _ := boxes(find(parts, "iprp"))
	props, _ := boxes(find(iprp, "ipco"))
	assoc := associations(iprp)
	of := func(item uint64, typ string) (out []box) {
		for _, i := range assoc[item] {
			if i >= 1 && i <= len(props) && props[i-1].typ == typ {
				out = append(out, props[i-1])
			}
		}
		return out
	}
	if size := of(t.tiles[0], "ispe"); len(size) == 1 && len(size[0].body) >= 12 {
		t.tileW, t.tileH, err = checkSize(uint64(binary.BigEndian.Uint32(size[0].body[4:])), uint64(binary.BigEndian.Uint32(size[0].body[8:])))
	}
	if err != nil || t.tileW*cols < w || t.tileH*rows < h {
		return nil, errNotTiled
	}
	if len(of(primary, "clap")) > 0 {
		return nil, errors.New("the picture has a crop, so its tiles cannot be placed")
	}
	for _, i := range assoc[primary] {
		if i < 1 || i > len(props) || len(props[i-1].body) < 1 {
			continue
		}
		b := props[i-1]
		switch b.typ {
		case "irot":
			t.turns = append(t.turns, turn{false, int(b.body[0]) & 3})
		case "imir":
			t.turns = append(t.turns, turn{true, int(b.body[0]) & 1})
		}
	}
	for _, b := range props {
		if (b.typ == "irot" || b.typ == "imir") && len(b.body) > 0 {
			copy(data[at(b.body)-4:], "irot") // no quarter turns: nothing
			b.body[0] = 0
		}
	}
	return t, nil
}

func (t *tiled) readPlaces(iloc []byte, at func([]byte) int) error {
	f := fields{b: iloc}
	version := f.uint(4) >> 24
	sizes := f.uint(2)
	indexSize := int(sizes & 15)
	t.offSize, t.lenLen, t.baseSize = int(sizes>>12), int(sizes>>8&15), int(sizes>>4&15)
	if version == 0 {
		indexSize = 0
	}
	if max(t.offSize, t.lenLen, t.baseSize, indexSize) > 8 || t.lenLen == 0 || t.offSize+t.baseSize == 0 {
		return errNotTiled
	}
	for items := f.uint(f.wide(version > 1)); items > 0 && !f.short; items-- {
		var p place
		id := f.uint(f.wide(version > 1))
		if version > 0 {
			p.method = f.uint(2) & 15
		}
		p.reference = f.uint(2)
		p.base = at(f.b)
		base := f.uint(t.baseSize)
		p.extents = f.uint(2)
		for n := p.extents; n > 0 && !f.short; n-- {
			f.uint(indexSize)
			p.offset = at(f.b)
			p.start = base + f.uint(t.offSize)
			p.size = at(f.b)
			p.length = f.uint(t.lenLen)
		}
		if p.extents != 1 {
			p.length = 0 // split data: not used by phones, and not read here
		}
		t.places[id] = p
	}
	if f.short {
		return errCut
	}
	return nil
}
