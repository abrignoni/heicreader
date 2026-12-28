package main

import (
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const installHint = "Install libheif 1.x with its HEVC plugin (Ubuntu 24.04, Debian 13 and newer: libheif1 and libheif-plugin-libde265. Ubuntu 22.04 and Debian 12: libheif1. Fedora: libheif-freeworld, from RPM Fusion)."

const dropsAlpha = false

func dividesAlpha() bool { return false }

// Values from libheif/heif.h.
const (
	heifHEVC            = 1  // heif_compression_HEVC
	heifRGB             = 1  // heif_colorspace_RGB
	heifInterleavedRGBA = 11 // heif_chroma_interleaved_RGBA
	heifInterleaved     = 10 // heif_channel_interleaved
	heifMemoryError     = 6  // heif_error_Memory_allocation_error
)

var heif struct {
	contextAlloc, contextFree, readMemory, primaryHandle, handleRelease uintptr
	decodeImage, imageRelease, planeReadonly, imageWidth, imageHeight   uintptr
	optionsAlloc, optionsFree, haveDecoder                              uintptr
}

var loadHeif = sync.OnceValue(func() error {
	h, err := purego.Dlopen("libheif.so.1", purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return &noDecoderError{err.Error()}
	}
	for name, at := range map[string]*uintptr{
		"heif_context_alloc":                    &heif.contextAlloc,
		"heif_context_free":                     &heif.contextFree,
		"heif_context_read_from_memory":         &heif.readMemory,
		"heif_context_get_primary_image_handle": &heif.primaryHandle,
		"heif_image_handle_release":             &heif.handleRelease,
		"heif_decode_image":                     &heif.decodeImage,
		"heif_image_release":                    &heif.imageRelease,
		"heif_image_get_plane_readonly":         &heif.planeReadonly,
		"heif_image_get_width":                  &heif.imageWidth,
		"heif_image_get_height":                 &heif.imageHeight,
		"heif_decoding_options_alloc":           &heif.optionsAlloc,
		"heif_decoding_options_free":            &heif.optionsFree,
		"heif_have_decoder_for_format":          &heif.haveDecoder,
	} {
		if *at, err = purego.Dlsym(h, name); err != nil {
			return &noDecoderError{err.Error()}
		}
	}
	// Loads the decoder plugins. libheif before 1.13 has no such function and no plugins.
	if start, err := purego.Dlsym(h, "heif_init"); err == nil {
		if err := heifCall(start, 0); err != nil {
			return &noDecoderError{err.Error()}
		}
	}
	return nil
})

// heifCall runs a function that returns a struct heif_error: two 32-bit codes and a pointer to
// a message, 16 bytes, which both x86-64 and arm64 return in the first two result registers.
func heifCall(fn uintptr, args ...uintptr) error {
	codes, message, _ := purego.SyscallN(fn, args...)
	switch uint32(codes) {
	case 0:
		return nil
	case heifMemoryError:
		return errMemory
	}
	return fmt.Errorf("the system decoder refused the file: %s (libheif error %d.%d)",
		cString(message), uint32(codes), uint32(codes>>32))
}

func cString(p uintptr) string {
	if p == 0 {
		return "no message"
	}
	start := *(**byte)(unsafe.Pointer(&p))
	n := 0
	for n < 500 && *(*byte)(unsafe.Add(unsafe.Pointer(start), n)) != 0 {
		n++
	}
	return string(unsafe.Slice(start, n))
}

// systemDecode uses the libheif of the system, which applies the file's rotation itself.
func systemDecode(data []byte) (*image.NRGBA, bool, error) {
	if err := loadHeif(); err != nil {
		return nil, true, err
	}
	if have, _, _ := purego.SyscallN(heif.haveDecoder, heifHEVC); uint32(have) == 0 {
		return nil, true, &noDecoderError{"libheif is installed without its HEVC plugin"}
	}
	// Pinned, because libheif gets their addresses as plain numbers.
	out := new([2]uintptr) // the handle and the image
	stride := new(int32)
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(unsafe.SliceData(data))
	pin.Pin(out)
	pin.Pin(stride)

	ctx, _, _ := purego.SyscallN(heif.contextAlloc)
	if ctx == 0 {
		return nil, true, errMemory
	}
	defer purego.SyscallN(heif.contextFree, ctx)
	if err := heifCall(heif.readMemory, ctx, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)), 0); err != nil {
		return nil, true, err
	}
	if err := heifCall(heif.primaryHandle, ctx, uintptr(unsafe.Pointer(&out[0]))); err != nil {
		return nil, true, err
	}
	defer purego.SyscallN(heif.handleRelease, out[0])
	options, _, _ := purego.SyscallN(heif.optionsAlloc)
	if options != 0 {
		defer purego.SyscallN(heif.optionsFree, options)
		// struct heif_decoding_options: version, ignore_transformations, four pointers, then
		// convert_hdr_to_8bit (version 2) and strict_decoding (version 3).
		o := unsafe.Slice(*(**byte)(unsafe.Pointer(&options)), 42)
		if o[0] >= 2 {
			o[40] = 1
		}
		if o[0] >= 3 {
			o[41] = 1
		}
	}
	if err := heifCall(heif.decodeImage, out[0], uintptr(unsafe.Pointer(&out[1])), heifRGB, heifInterleavedRGBA, options); err != nil {
		return nil, true, err
	}
	defer purego.SyscallN(heif.imageRelease, out[1])
	rawW, _, _ := purego.SyscallN(heif.imageWidth, out[1], heifInterleaved)
	rawH, _, _ := purego.SyscallN(heif.imageHeight, out[1], heifInterleaved)
	w, h, err := checkSize(uint64(uint32(rawW)), uint64(uint32(rawH)))
	if err != nil {
		return nil, true, err
	}
	plane, _, _ := purego.SyscallN(heif.planeReadonly, out[1], heifInterleaved, uintptr(unsafe.Pointer(stride)))
	if plane == 0 || int(*stride) < w*4 {
		return nil, true, errors.New("the system decoder returned no pixels")
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	pixels := unsafe.Slice(*(**byte)(unsafe.Pointer(&plane)), int(*stride)*(h-1)+w*4)
	for y := 0; y < h; y++ {
		copy(img.Pix[y*img.Stride:][:w*4], pixels[y*int(*stride):])
	}
	return img, true, nil
}
