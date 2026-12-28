package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
)

// container is what the helper itself needs to know about a HEIF file. The picture data is
// the system decoder's business.
type container struct {
	turns    []turn // the primary item's irot and imir, in the order the file lists them
	hasAlpha bool   // an alpha picture is attached to the primary item
	alpha    []byte // the file again, naming the alpha picture as its primary one
	// multiplied: the colours are stored already multiplied by the alpha
	multiplied bool
}

type turn struct {
	mirror bool
	value  int // irot: quarter turns anticlockwise; imir: 0 swaps top and bottom, 1 left and right
}

var errCut = errors.New("the file is damaged: it ends before the data it names")

type box struct {
	typ  string
	body []byte
}

// boxes splits b into boxes. A box that runs past the end of b is an error, returned with
// the boxes before it.
func boxes(b []byte) ([]box, error) {
	var out []box
	for len(b) > 0 {
		if len(b) < 8 {
			return out, errCut
		}
		size, head := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		if size == 1 {
			if len(b) < 16 {
				return out, errCut
			}
			size, head = binary.BigEndian.Uint64(b[8:]), 16
		} else if size == 0 {
			size = uint64(len(b))
		}
		if size > uint64(len(b)) {
			return out, errCut
		}
		if size < head {
			return out, fmt.Errorf("the file is damaged: a %q box has size %d", b[4:8], size)
		}
		out = append(out, box{string(b[4:8]), b[head:size]})
		b = b[size:]
	}
	return out, nil
}

func find(list []box, typ string) []byte {
	for _, x := range list {
		if x.typ == typ {
			return x.body
		}
	}
	return nil
}

// fields reads big-endian numbers and remembers when it ran out of bytes.
type fields struct {
	b     []byte
	short bool
}

func (f *fields) uint(size int) uint64 {
	if size > len(f.b) {
		f.b, f.short = nil, true
		return 0
	}
	var v uint64
	for _, c := range f.b[:size] {
		v = v<<8 | uint64(c)
	}
	f.b = f.b[size:]
	return v
}

func (f *fields) wide(cond bool) int {
	if cond {
		return 4
	}
	return 2
}

// readContainer checks that the file holds all the data its item list names and finds the
// primary item's rotation, mirroring and alpha. A file without a meta box, such as an image
// sequence, is left to the system decoder.
func readContainer(data []byte) (container, error) {
	var c container
	if len(data) < 12 || string(data[4:8]) != "ftyp" {
		return c, errors.New("not a HEIC or HEIF file")
	}
	// Programs append data of their own, so a broken box is not damage in itself. A file cut
	// short is caught by checkExtents.
	top, err := boxes(data)
	meta := find(top, "meta")
	if meta == nil {
		return c, err
	}
	if len(meta) < 4 {
		return c, errCut
	}
	parts, err := boxes(meta[4:])
	if err != nil {
		return c, err
	}
	if err := checkExtents(find(parts, "iloc"), uint64(len(data)), uint64(len(find(parts, "idat")))); err != nil {
		return c, err
	}
	pitmBody := find(parts, "pitm")
	pitm := fields{b: pitmBody}
	version := pitm.uint(4) >> 24
	size := pitm.wide(version > 0)
	primary := pitm.uint(size)
	if pitm.short {
		return c, nil
	}
	iprp, err := boxes(find(parts, "iprp"))
	if err != nil {
		return c, err
	}
	props, err := boxes(find(iprp, "ipco"))
	if err != nil {
		return c, err
	}
	assoc := associations(iprp)
	for _, p := range assoc[primary] {
		if p < 1 || p > len(props) || len(props[p-1].body) < 1 {
			continue
		}
		switch v := int(props[p-1].body[0]); props[p-1].typ {
		case "irot":
			c.turns = append(c.turns, turn{false, v & 3})
		case "imir":
			c.turns = append(c.turns, turn{true, v & 1})
		}
	}
	for _, from := range auxiliaries(find(parts, "iref"), primary) {
		alpha, multiplied := false, false
		for _, p := range assoc[from] {
			if p < 1 || p > len(props) {
				continue
			}
			if props[p-1].typ == "auxC" && isAlpha(props[p-1].body) {
				alpha, multiplied = true, isMultiplied(props[p-1].body)
			}
		}
		if alpha && !c.hasAlpha {
			c.hasAlpha, c.multiplied = true, multiplied
			if dropsAlpha {
				// pitmBody is a slice of data, so their capacities say where it starts.
				at := cap(data) - cap(pitmBody) + 4
				c.alpha = append([]byte{}, data...)
				for i := size - 1; i >= 0; i-- {
					c.alpha[at+i] = byte(from)
					from >>= 8
				}
			}
		}
	}
	return c, nil
}

func isAlpha(auxC []byte) bool {
	if len(auxC) < 4 {
		return false
	}
	urn := auxC[4:]
	for i, ch := range urn {
		if ch == 0 {
			urn = urn[:i]
			break
		}
	}
	return string(urn) == "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha" || string(urn) == "urn:mpeg:hevc:2015:auxid:1"
}

// isMultiplied reads the HEVC "alpha channel information" message that an alpha picture's auxC
// can carry: the length of the list, then each message with its length in front. Its
// alpha_channel_use_idc is 1 when the colours are already multiplied by the alpha.
func isMultiplied(auxC []byte) bool {
	_, list, _ := bytes.Cut(auxC[4:], []byte{0})
	f := fields{b: list}
	f.uint(4)
	for len(f.b) > 0 {
		size := f.uint(4)
		if f.short || size > uint64(len(f.b)) {
			return false
		}
		message := f.b[:size]
		f.b = f.b[size:]
		// A prefix SEI unit (type 39, 2 bytes), message type 165, its length, its first byte.
		if len(message) > 4 && message[0]>>1&63 == 39 && message[2] == 165 {
			return message[4]>>4&7 == 1
		}
	}
	return false
}

// displayP3 is a small colour profile. See withProfile.
//
//go:embed profile.icc
var displayP3 []byte

// withProfile returns a copy of the file whose colour boxes hold a Display P3 profile. Windows
// guesses from the profile how the colours of a picture stored in one piece were packed: for
// Display P3 it takes the matrix nearly every HEIC uses (BT.601). Without a profile, or with an
// sRGB one, it takes BT.709 whatever the file states. The profile has to have every tag the
// format requires, "chad" included. The pixels keep the values the file stores either way.
//
// A file without a colour box gets one, because Windows takes BT.709 for it too.
//
// The new meta box goes at the end and the old one is marked as unused, so the picture data
// stays where the item list says. A file that states another matrix is returned as it is.
func withProfile(data []byte) []byte {
	top, _ := boxes(data)
	meta := find(top, "meta")
	if len(meta) < 4 {
		return data
	}
	parts, err := boxes(meta[4:])
	if err != nil {
		return data
	}
	body, found := append([]byte{}, meta[:4]...), false
	for _, part := range parts {
		if part.typ == "iprp" {
			lists, _ := boxes(part.body)
			if props, _ := boxes(find(lists, "ipco")); find(props, "colr") == nil {
				lists = withColourBox(lists, len(props)+1, find(parts, "pitm"))
			}
			part.body = nil
			for _, list := range lists {
				if list.typ == "ipco" {
					props, _ := boxes(list.body)
					list.body = nil
					for _, p := range props {
						if p.typ == "colr" {
							if len(p.body) >= 10 && string(p.body[:4]) == "nclx" {
								if m := binary.BigEndian.Uint16(p.body[8:]); m != 2 && m != 5 && m != 6 {
									return data
								}
							}
							p.body, found = append([]byte("prof"), displayP3...), true
						}
						list.body = p.appendTo(list.body)
					}
				}
				part.body = list.appendTo(part.body)
			}
		}
		body = part.appendTo(body)
	}
	at := cap(data) - cap(meta) - 4
	if !found || string(data[at:at+4]) != "meta" {
		return data
	}
	out := append(make([]byte, 0, len(data)+len(body)+8), data...)
	copy(out[at:], "free")
	out = box{"meta", body}.appendTo(out)
	// Data after the last box, or a last box without a size, would hide the new one.
	if top, err := boxes(out); err != nil || find(top, "meta") == nil {
		return data
	}
	return out
}

// withColourBox returns the property lists with an empty colour box added, as property number
// index, which belongs to the primary picture. A list it cannot add to is left as it is.
func withColourBox(lists []box, index int, pitm []byte) []box {
	p := fields{b: pitm}
	primary := p.uint(p.wide(p.uint(4)>>24 > 0))
	out, added := append([]box{}, lists...), false
	for i, x := range out {
		if x.typ != "ipma" || p.short || added {
			continue
		}
		f := fields{b: x.body}
		head := f.uint(4)
		one := 1 + int(head&1) // bytes for each property number
		for entries := f.uint(4); entries > 0 && !f.short; entries-- {
			item := f.uint(f.wide(head>>24 > 0))
			at := len(x.body) - len(f.b)
			count := int(f.uint(1))
			end := at + 1 + count*one
			if f.short || end > len(x.body) {
				return lists
			}
			f.b = x.body[end:]
			if item != primary {
				continue
			}
			if count == 255 || index > 127 {
				return lists
			}
			body := append([]byte{}, x.body[:end]...)
			body[at]++
			if one == 2 {
				body = append(body, 0)
			}
			body = append(body, byte(index))
			out[i].body, added = append(body, x.body[end:]...), true
			break
		}
	}
	if !added {
		return lists
	}
	for i, x := range out {
		if x.typ == "ipco" {
			out[i].body = box{"colr", nil}.appendTo(append([]byte{}, x.body...))
		}
	}
	return out
}

func (x box) appendTo(b []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(8+len(x.body)))
	return append(append(b, x.typ...), x.body...)
}

// checkExtents fails when an item's data lies outside the file.
func checkExtents(iloc []byte, size, idat uint64) error {
	if iloc == nil {
		return nil
	}
	f := fields{b: iloc}
	version := f.uint(4) >> 24
	sizes := f.uint(2)
	offsetSize, lengthSize, baseSize, indexSize := int(sizes>>12), int(sizes>>8&15), int(sizes>>4&15), int(sizes&15)
	if version == 0 {
		indexSize = 0
	}
	for _, n := range []int{offsetSize, lengthSize, baseSize, indexSize} {
		if n > 8 {
			return errors.New("the file is damaged: its item list has an unknown field size")
		}
	}
	if offsetSize+lengthSize == 0 {
		return errors.New("the file is damaged: its item list has no offsets and no lengths")
	}
	for items := f.uint(f.wide(version > 1)); items > 0 && !f.short; items-- {
		f.uint(f.wide(version > 1))
		method := uint64(0)
		if version > 0 {
			method = f.uint(2) & 15
		}
		reference := f.uint(2) // 0 means this file
		base := f.uint(baseSize)
		for extents := f.uint(2); extents > 0 && !f.short; extents-- {
			f.uint(indexSize)
			offset, length := f.uint(offsetSize), f.uint(lengthSize)
			limit := size
			if method == 1 {
				limit = idat
			} else if method != 0 {
				continue
			}
			if reference != 0 || f.short {
				continue
			}
			if base > limit || offset > limit-base || length > limit-base-offset {
				return errCut
			}
		}
	}
	if f.short {
		return errCut
	}
	return nil
}

// associations maps each item to its properties, as 1-based indexes in file order. They can be
// spread over several ipma boxes.
func associations(iprp []box) map[uint64][]int {
	out := map[uint64][]int{}
	for _, x := range iprp {
		if x.typ != "ipma" {
			continue
		}
		f := fields{b: x.body}
		head := f.uint(4)
		for entries := f.uint(4); entries > 0 && !f.short; entries-- {
			item := f.uint(f.wide(head>>24 > 0))
			for n := f.uint(1); n > 0 && !f.short; n-- {
				if head&1 != 0 {
					out[item] = append(out[item], int(f.uint(2)&0x7fff))
				} else {
					out[item] = append(out[item], int(f.uint(1)&0x7f))
				}
			}
		}
	}
	return out
}

// auxiliaries lists the items that say they are auxiliary pictures of item.
func auxiliaries(iref []byte, item uint64) []uint64 {
	if len(iref) < 4 {
		return nil
	}
	list, err := boxes(iref[4:])
	if err != nil {
		return nil
	}
	var out []uint64
	for _, x := range list {
		if x.typ != "auxl" {
			continue
		}
		f := fields{b: x.body}
		from := f.uint(f.wide(iref[0] > 0))
		for n := f.uint(2); n > 0 && !f.short; n-- {
			if f.uint(f.wide(iref[0] > 0)) == item && !f.short {
				out = append(out, from)
			}
		}
	}
	return out
}
