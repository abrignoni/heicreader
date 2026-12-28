package main

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"runtime"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

const installHint = "macOS normally has one built in."

// vImage_CGImageFormat and vImage_Buffer, from vImage/vImage_CVUtilities.h and vImage_Types.h.
type vImageFormat struct {
	bitsPerComponent, bitsPerPixel uint32
	colorSpace                     uintptr
	bitmapInfo, version            uint32
	decode                         uintptr
	renderingIntent                int32
}

type vImageBuffer struct {
	data          uintptr
	height, width uint
	rowBytes      uint
}

const dropsAlpha = false

// multipliedPicture is a 512x512 picture of one half transparent colour, stored multiplied by
// its alpha. Its red is stored as 120, so it is 239 when it is straight.
//
//go:embed multiplied.heic
var multipliedPicture []byte

// ImageIO divides on macOS 15 and 27 and does not on macOS 13.7, and nothing says since when.
// So it is asked with a picture, once per run and only when a file needs the answer.
var dividesAlpha = sync.OnceValue(func() bool {
	return isDivided(systemDecode(multipliedPicture))
})

func isDivided(img *image.NRGBA, _ bool, err error) bool {
	return err != nil || img.NRGBAAt(256, 256).R > 180
}

const (
	alphaLast         = 3       // kCGImageAlphaLast: straight alpha after the colours
	colorSpaceRGB     = 1       // kCGColorSpaceModelRGB
	alphaMask         = 0x1f    // kCGBitmapAlphaInfoMask
	packed10Bit       = 0x32000 // kCGImagePixelFormatRGB101010 | kCGImageByteOrder32Little
	vImageNoAllocate  = 512
	vImageMemoryError = -21771
	appleFrameworkDir = "/System/Library/Frameworks/"
)

var apple struct {
	dataCreate      func(uintptr, unsafe.Pointer, int) uintptr
	release         func(uintptr)
	sourceCreate    func(uintptr, uintptr) uintptr
	primaryIndex    func(uintptr) uint
	createImage     func(uintptr, uint, uintptr) uintptr
	imageWidth      func(uintptr) uint
	imageHeight     func(uintptr) uint
	imageSpace      func(uintptr) uintptr
	imageRowBytes   func(uintptr) uint
	imageInfo       func(uintptr) uint32
	imageProvider   func(uintptr) uintptr
	providerData    func(uintptr) uintptr
	dataBytes       func(uintptr) *byte
	dataLength      func(uintptr) int
	spaceModel      func(uintptr) int32
	spaceNamed      func(uintptr) uintptr
	initWithCGImage func(*vImageBuffer, *vImageFormat, uintptr, uintptr, uint32) int
	sRGB            uintptr
}

var loadApple = sync.OnceValue(func() (err error) {
	defer func() {
		if r := recover(); r != nil { // purego panics when a function is missing
			err = &noDecoderError{fmt.Sprint(r)}
		}
	}()
	open := func(name string) uintptr {
		h, e := purego.Dlopen(appleFrameworkDir+name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if e != nil {
			panic(e)
		}
		return h
	}
	cf := open("CoreFoundation.framework/CoreFoundation")
	cg := open("CoreGraphics.framework/CoreGraphics")
	io := open("ImageIO.framework/ImageIO")
	vi := open("Accelerate.framework/Accelerate")
	purego.RegisterLibFunc(&apple.dataCreate, cf, "CFDataCreate")
	purego.RegisterLibFunc(&apple.release, cf, "CFRelease")
	purego.RegisterLibFunc(&apple.sourceCreate, io, "CGImageSourceCreateWithData")
	purego.RegisterLibFunc(&apple.primaryIndex, io, "CGImageSourceGetPrimaryImageIndex")
	purego.RegisterLibFunc(&apple.createImage, io, "CGImageSourceCreateImageAtIndex")
	purego.RegisterLibFunc(&apple.imageWidth, cg, "CGImageGetWidth")
	purego.RegisterLibFunc(&apple.imageHeight, cg, "CGImageGetHeight")
	purego.RegisterLibFunc(&apple.imageSpace, cg, "CGImageGetColorSpace")
	purego.RegisterLibFunc(&apple.imageRowBytes, cg, "CGImageGetBytesPerRow")
	purego.RegisterLibFunc(&apple.imageInfo, cg, "CGImageGetBitmapInfo")
	purego.RegisterLibFunc(&apple.imageProvider, cg, "CGImageGetDataProvider")
	purego.RegisterLibFunc(&apple.providerData, cg, "CGDataProviderCopyData")
	purego.RegisterLibFunc(&apple.dataBytes, cf, "CFDataGetBytePtr")
	purego.RegisterLibFunc(&apple.dataLength, cf, "CFDataGetLength")
	purego.RegisterLibFunc(&apple.spaceModel, cg, "CGColorSpaceGetModel")
	purego.RegisterLibFunc(&apple.spaceNamed, cg, "CGColorSpaceCreateWithName")
	purego.RegisterLibFunc(&apple.initWithCGImage, vi, "vImageBuffer_InitWithCGImage")
	name, e := purego.Dlsym(cg, "kCGColorSpaceSRGB")
	if e != nil {
		return &noDecoderError{e.Error()}
	}
	apple.sRGB = apple.spaceNamed(**(**uintptr)(unsafe.Pointer(&name)))
	return nil
})

// systemDecode uses ImageIO. It does not apply the file's rotation, so turned is false.
func systemDecode(data []byte) (*image.NRGBA, bool, error) {
	if err := loadApple(); err != nil {
		return nil, false, err
	}
	cfData := apple.dataCreate(0, unsafe.Pointer(unsafe.SliceData(data)), len(data))
	if cfData == 0 {
		return nil, false, errMemory
	}
	defer apple.release(cfData)
	source := apple.sourceCreate(cfData, 0)
	if source == 0 {
		return nil, false, errors.New("the system decoder does not know the file")
	}
	defer apple.release(source)
	cgImage := apple.createImage(source, apple.primaryIndex(source), 0)
	if cgImage == 0 {
		return nil, false, errors.New("the system decoder found no picture in the file")
	}
	defer apple.release(cgImage)

	// The image's own colour space keeps the stored values; a grey image needs an RGB one.
	space := apple.imageSpace(cgImage)
	if space == 0 || apple.spaceModel(space) != colorSpaceRGB {
		space = apple.sRGB
	}
	w, h, err := checkSize(uint64(apple.imageWidth(cgImage)), uint64(apple.imageHeight(cgImage)))
	if err != nil {
		return nil, false, err
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if apple.imageInfo(cgImage)&^alphaMask == packed10Bit {
		return img, false, unpack10Bit(cgImage, img)
	}
	format := vImageFormat{bitsPerComponent: 8, bitsPerPixel: 32, colorSpace: space, bitmapInfo: alphaLast}
	var pin runtime.Pinner
	pin.Pin(&img.Pix[0])
	defer pin.Unpin()
	buffer := vImageBuffer{uintptr(unsafe.Pointer(&img.Pix[0])), uint(h), uint(w), uint(img.Stride)}
	if code := apple.initWithCGImage(&buffer, &format, 0, cgImage, vImageNoAllocate); code == vImageMemoryError {
		return nil, false, errMemory
	} else if code != 0 {
		return nil, false, fmt.Errorf("the system could not convert the picture (vImage error %d)", code)
	}
	return img, false, nil
}

// unpack10Bit reads the form ImageIO gives a picture with 10 bits per colour, which vImage
// does not take: 32-bit numbers holding 2 unused bits, red, green and blue.
func unpack10Bit(cgImage uintptr, img *image.NRGBA) error {
	data := apple.providerData(apple.imageProvider(cgImage))
	if data == 0 {
		return errors.New("the system decoder returned no pixels")
	}
	defer apple.release(data)
	w, h, rowBytes := img.Rect.Dx(), img.Rect.Dy(), int(apple.imageRowBytes(cgImage))
	if rowBytes < w*4 || apple.dataLength(data) < rowBytes*(h-1)+w*4 {
		return errors.New("the system decoder returned too few pixels")
	}
	src := unsafe.Slice(apple.dataBytes(data), rowBytes*(h-1)+w*4)
	used := uint32(0)
	for y := 0; y < h; y++ {
		out := img.Pix[y*img.Stride:][:w*4]
		for x := 0; x < w*4; x += 4 {
			v := binary.LittleEndian.Uint32(src[y*rowBytes+x:])
			used |= v
			out[x], out[x+1], out[x+2], out[x+3] = to8(v>>20), to8(v>>10), to8(v), 255
		}
	}
	if used == 0 {
		// A damaged file gives this too, and nothing tells the two apart.
		return errors.New("no picture could be read: the result is completely black")
	}
	return nil
}

// to8 rounds a 10-bit value to 8 bits.
func to8(v uint32) byte {
	return byte(((v&1023)*255 + 511) / 1023)
}
