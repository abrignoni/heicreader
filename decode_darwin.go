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

const (
	alphaLast         = 3 // kCGImageAlphaLast: straight alpha after the colours
	colorSpaceRGB     = 1 // kCGColorSpaceModelRGB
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
