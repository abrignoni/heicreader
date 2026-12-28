// heicreader reads HEIC and HEIF images with the decoder of the operating system and hands
// the pixels to whoever asked for them. It has no HEVC decoder of its own.
//
//	heicreader version
//	heicreader convert IN OUT      OUT ending in .jpg/.jpeg (quality 90) or .png
//	heicreader probe               says whether this computer can decode HEVC
//	heicreader serve               the protocol the Python package speaks, on stdin/stdout
//
// serve reads one request at a time: a JSON line {"op": "decode"|"readable"|"probe"|
// "version", "len": N} followed by N bytes of file data. It answers with a JSON line
// {"ok": true|false, "error": "...", "unavailable": true, "w": W, "h": H,
// "mode": "RGB"|"RGBA", "len": M} followed by M bytes: 8-bit pixels, row by row, for decode and
// readable, which reads what it can of a damaged picture and adds "tiles" and "read".
// "unavailable" means the computer has no HEVC decoder, so the file is not the reason.
// "cut" means the file ends before the data its item list names.
// A decode applies the file's clean aperture, rotation and mirroring.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"strings"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// maxInput bounds one request's file data. A HEIC far larger than this is not a photo.
const maxInput = 1 << 30

// maxPixels bounds one picture, at 4 bytes a pixel.
const maxPixels = 1 << 28

func checkSize(w, h uint64) (int, int, error) {
	if w == 0 || h == 0 || w > maxPixels || h > maxPixels || w*h > maxPixels {
		return 0, 0, fmt.Errorf("the picture size %d x %d is out of range", w, h)
	}
	return int(w), int(h), nil
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "version", "--version":
		fmt.Println(version)
	case "serve":
		if err := serve(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "heicreader:", err)
			os.Exit(1)
		}
	case "convert":
		if len(os.Args) != 4 {
			usage()
		}
		exitOn(convert(os.Args[2], os.Args[3]))
	case "probe":
		exitOn(probe())
		fmt.Println("this computer can decode HEVC")
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: heicreader version | convert IN OUT | probe | serve")
	os.Exit(2)
}

func exitOn(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "heicreader:", err)
		os.Exit(1)
	}
}

// pixels returns 8-bit samples row by row: RGB when every pixel is opaque, RGBA otherwise.
func pixels(n *image.NRGBA) (string, []byte) {
	w, h := n.Rect.Dx(), n.Rect.Dy()
	if !n.Opaque() {
		out := make([]byte, 0, w*h*4)
		for y := 0; y < h; y++ {
			out = append(out, n.Pix[y*n.Stride:y*n.Stride+w*4]...)
		}
		return "RGBA", out
	}
	out := make([]byte, w*h*3)
	o := 0
	for y := 0; y < h; y++ {
		row := n.Pix[y*n.Stride : y*n.Stride+w*4]
		for x := 0; x < len(row); x += 4 {
			out[o], out[o+1], out[o+2] = row[x], row[x+1], row[x+2]
			o += 3
		}
	}
	return "RGB", out
}

type request struct {
	Op  string `json:"op"`
	Len int64  `json:"len"`
}

type response struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
	Cut         bool   `json:"cut,omitempty"`
	W           int    `json:"w,omitempty"`
	H           int    `json:"h,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Tiles       int    `json:"tiles,omitempty"`
	Read        int    `json:"read,omitempty"`
	Len         int    `json:"len"`
}

func serve(stdin io.Reader, stdout io.Writer) error {
	in := bufio.NewReaderSize(stdin, 1<<20)
	out := bufio.NewWriterSize(stdout, 1<<20)
	enc := json.NewEncoder(out)
	for {
		line, err := in.ReadBytes('\n')
		if err == io.EOF && len(bytes.TrimSpace(line)) == 0 {
			return nil
		}
		if err != nil {
			return err
		}
		var req request
		if err := json.Unmarshal(line, &req); err != nil {
			return fmt.Errorf("bad request: %w", err)
		}
		if req.Len < 0 || req.Len > maxInput {
			return fmt.Errorf("request length %d out of range", req.Len)
		}
		data := make([]byte, req.Len)
		if _, err := io.ReadFull(in, data); err != nil {
			return err
		}
		res, body := handle(req.Op, data)
		res.Len = len(body)
		if err := enc.Encode(res); err != nil {
			return err
		}
		if _, err := out.Write(body); err != nil {
			return err
		}
		if err := out.Flush(); err != nil {
			return err
		}
	}
}

func failed(err error) response {
	var none *noDecoderError
	return response{Error: err.Error(), Unavailable: errors.As(err, &none), Cut: errors.Is(err, errCut)}
}

func handle(op string, data []byte) (response, []byte) {
	switch op {
	case "version":
		return response{OK: true}, []byte(version)
	case "decode":
		img, err := decode(data)
		if err != nil {
			return failed(err), nil
		}
		mode, body := pixels(img)
		return response{OK: true, W: img.Bounds().Dx(), H: img.Bounds().Dy(), Mode: mode}, body
	case "readable":
		p, err := readablePart(data)
		if err != nil {
			return failed(err), nil
		}
		mode, body := pixels(p.img)
		return response{OK: true, W: p.img.Rect.Dx(), H: p.img.Rect.Dy(), Mode: mode, Tiles: p.tiles, Read: p.read}, body
	case "probe":
		if err := probe(); err != nil {
			return failed(err), nil
		}
		return response{OK: true}, nil
	}
	return response{Error: "unknown op " + op}, nil
}

func convert(in, outPath string) error {
	data, err := os.ReadFile(in)
	if err != nil {
		return err
	}
	img, err := decode(data)
	if err != nil {
		return err
	}
	f, err := os.Create(outPath)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	switch ext := strings.ToLower(outPath[strings.LastIndex(outPath, ".")+1:]); ext {
	case "jpg", "jpeg":
		err = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	case "png":
		err = png.Encode(w, img)
	default:
		err = fmt.Errorf("output must end in .jpg, .jpeg or .png, not .%s", ext)
	}
	if err == nil {
		err = w.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
