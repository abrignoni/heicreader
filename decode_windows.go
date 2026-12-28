package main

import (
	"errors"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unsafe"
)

const installHint = "Install the HEIF Image Extensions and the HEVC Video Extensions from the Microsoft Store."

// GUIDs from wincodec.h.
var (
	clsidImagingFactory = syscall.GUID{Data1: 0xcacaf262, Data2: 0x9370, Data3: 0x4615, Data4: [8]byte{0xa1, 0x3b, 0x9f, 0x55, 0x39, 0xda, 0x4c, 0x0a}}
	iidImagingFactory   = syscall.GUID{Data1: 0xec5ec8a9, Data2: 0xc395, Data3: 0x4314, Data4: [8]byte{0x9c, 0x77, 0x54, 0xd7, 0xa9, 0x35, 0xff, 0x70}}
	pixelFormatRGBA     = syscall.GUID{Data1: 0xf5c7ad2d, Data2: 0x6a8d, Data3: 0x43dd, Data4: [8]byte{0xa7, 0xa8, 0xa2, 0x99, 0x35, 0x26, 0x1a, 0xe9}}
)

// Places of the methods in their interfaces, from wincodec.h, IUnknown's three included.
const (
	methodRelease            = 2
	factoryDecoderFromStream = 4
	factoryCreateStream      = 14
	streamFromMemory         = 16
	decoderGetFrame          = 13
	sourceGetSize            = 3
	sourceCopyPixels         = 7
)

const (
	clsctxInprocServer = 1
	outOfMemory        = 0x8007000E // E_OUTOFMEMORY
	unknownFormat      = 0x88982F07 // WINCODEC_ERR_UNKNOWNIMAGEFORMAT
	componentNotFound  = 0x88982F50 // WINCODEC_ERR_COMPONENTNOTFOUND
	noVideoDecoder     = 0xC00D5212 // MF_E_TOPO_CODEC_NOT_FOUND
)

type comObject struct{ vtable *[32]uintptr }

func (o *comObject) call(method int, args ...uintptr) error {
	r, _, _ := syscall.SyscallN(o.vtable[method], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

func (o *comObject) release() {
	syscall.SyscallN(o.vtable[methodRelease], uintptr(unsafe.Pointer(o)))
}

func hresult(r uintptr) error {
	code := uint32(r)
	switch {
	case int32(code) >= 0:
		return nil
	case code == componentNotFound || code == noVideoDecoder:
		return &noDecoderError{fmt.Sprintf("Windows error 0x%08X", code)}
	case code == outOfMemory:
		return errMemory
	case code == unknownFormat:
		return errors.New("the system decoder does not know the file (Windows error 0x88982F07)")
	}
	return fmt.Errorf("the system decoder refused the file (Windows error 0x%08X)", code)
}

var wic struct {
	factory *comObject
	convert *syscall.LazyProc
}

// The system folder is named in full, so a DLL beside this program is never loaded instead.
func systemDLL(name string) *syscall.LazyDLL {
	root := os.Getenv("SystemRoot")
	if root == "" {
		root = `C:\Windows`
	}
	return syscall.NewLazyDLL(filepath.Join(root, "System32", name))
}

var loadWIC = sync.OnceValue(func() error {
	ole, codecs := systemDLL("ole32.dll"), systemDLL("windowscodecs.dll")
	wic.convert = codecs.NewProc("WICConvertBitmapSource")
	initialize, create := ole.NewProc("CoInitializeEx"), ole.NewProc("CoCreateInstance")
	for _, p := range []*syscall.LazyProc{wic.convert, initialize, create} {
		if err := p.Find(); err != nil {
			return &noDecoderError{err.Error()}
		}
	}
	// COM belongs to a thread. This one is held for the life of the program: every request
	// is answered on the main goroutine.
	runtime.LockOSThread()
	initialize.Call(0, 0) // COINIT_MULTITHREADED
	r, _, _ := create.Call(uintptr(unsafe.Pointer(&clsidImagingFactory)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&iidImagingFactory)), uintptr(unsafe.Pointer(&wic.factory)))
	if err := hresult(r); err != nil {
		return &noDecoderError{err.Error()}
	}
	return nil
})

// Measured with HEIF Image Extension 1.2.70 and HEVC Video Extension 2.5.48: Windows applies
// the file's crop, rotation and mirroring by itself, its frame 0 is the primary picture, and
// it leaves the transparency out.
const (
	wicTurns   = true
	dropsAlpha = true
)

func dividesAlpha() bool { return false }

func systemDecode(data []byte) (*image.NRGBA, bool, error) {
	if err := loadWIC(); err != nil {
		return nil, wicTurns, err
	}
	data = withProfile(data)
	// Pinned, because Windows gets their addresses as plain numbers.
	got := new(struct {
		stream, decoder, frame, rgba *comObject
		w, h                         uint32
	})
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(unsafe.SliceData(data))
	pin.Pin(got)
	out := func(o **comObject) uintptr { return uintptr(unsafe.Pointer(o)) }
	if err := wic.factory.call(factoryCreateStream, out(&got.stream)); err != nil {
		return nil, wicTurns, err
	}
	defer got.stream.release()
	if err := got.stream.call(streamFromMemory, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data))); err != nil {
		return nil, wicTurns, err
	}
	if err := wic.factory.call(factoryDecoderFromStream, uintptr(unsafe.Pointer(got.stream)), 0, 0, out(&got.decoder)); err != nil {
		return nil, wicTurns, err
	}
	defer got.decoder.release()
	if err := got.decoder.call(decoderGetFrame, 0, out(&got.frame)); err != nil {
		return nil, wicTurns, err
	}
	defer got.frame.release()
	r, _, _ := wic.convert.Call(uintptr(unsafe.Pointer(&pixelFormatRGBA)), uintptr(unsafe.Pointer(got.frame)), out(&got.rgba))
	if err := hresult(r); err != nil {
		return nil, wicTurns, err
	}
	defer got.rgba.release()
	if err := got.rgba.call(sourceGetSize, uintptr(unsafe.Pointer(&got.w)), uintptr(unsafe.Pointer(&got.h))); err != nil {
		return nil, wicTurns, err
	}
	w, h, err := checkSize(uint64(got.w), uint64(got.h))
	if err != nil {
		return nil, wicTurns, err
	}
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	if err := got.rgba.call(sourceCopyPixels, 0, uintptr(img.Stride), uintptr(len(img.Pix)), uintptr(unsafe.Pointer(&img.Pix[0]))); err != nil {
		return nil, wicTurns, err
	}
	return img, wicTurns, nil
}
