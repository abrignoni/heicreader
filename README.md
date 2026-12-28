# heicreader

heicreader opens HEIC and HEIF images, the format iPhones save photos in, and hands back the
pixels and the Exif block. The LEAPPs use it to show HEIC media in their reports as JPEG or PNG.

It is a small Python package around a helper program written in Go. It has no HEVC decoder of
its own (HEVC is the compression inside a HEIC). The helper asks the computer to decode:

| System | What it uses | What to install |
| --- | --- | --- |
| macOS | ImageIO | Nothing |
| Windows | Windows Imaging Component | HEIF Image Extensions and HEVC Video Extensions, from the Microsoft Store |
| Linux with glibc | `libheif.so.1` | libheif 1.x with its HEVC plugin. On Debian and Ubuntu: `libheif1` and `libheif-plugin-libde265` |
| Linux with musl, such as Alpine | Nothing | It cannot decode there |

The licence texts of what is built into the helper are in
[LICENSES](LICENSES/THIRD-PARTY-NOTICES.md).

## Use

```python
import heicreader

image = heicreader.to_pil("IMG_0001.HEIC")       # a Pillow image (Pillow must be installed)
decoded = heicreader.decode(path_or_bytes)       # mode ("RGB" or "RGBA"), width, height, pixels
exif = heicreader.raw_exif(path_or_bytes)        # the Exif block as stored, or None
heicreader.available()                           # whether this computer can decode HEVC
```

A decode applies the rotation, mirroring and crop the file asks for, so the image comes out
the way it is meant to be shown. `raw_exif` returns the Exif block as stored in the file. The
Orientation tag is left as the file has it, it is not rewritten to 1. It is read in Python, so
it works on a computer that cannot decode.

When a decode fails, the helper tries a picture it carries. If the computer cannot decode that
one either, the error is `heicreader.Unavailable` and says what to install. Otherwise it is
`heicreader.HeicReaderError`, and the file is the reason.

The helper starts on the first call and stays running, so reading a thousand images costs one
program start. A damaged file raises `heicreader.HeicReaderError` and the next call carries on.
A decode that takes longer than its `timeout` (120 seconds by default) stops the helper and
raises; the next call starts a new one.

Colours are the values stored in the file, not converted to sRGB. The embedded colour profile is
not handed over. A picture with 10 bits per colour comes out with 8.

From the command line, the helper itself also converts single files:

```bash
heicreader convert IMG_0001.HEIC IMG_0001.jpg
heicreader probe                                 # says whether this computer can decode HEVC
```

## Install

Each release has one wheel per platform: Windows x64 and ARM, macOS Apple silicon and Intel,
and Linux x64 and ARM. A wheel works on any Python 3.9 or newer. Install the one for your
machine from the releases page, or list them in a requirements file with platform markers.

## What it was checked against

Version 0.2.0 on macOS 27.2 was compared with 0.1.0, which had a decoder of its own, on 54 HEIC
files from four public test images and 3 made-up ones. Size, orientation, transparency and
Exif were the same on all 57. Colours differed by at most 1.41 out of 255 on average per
picture. None of the 57 has 10 bits per colour.

## Damaged files

A file that ends too early is refused on every system. Changed bytes inside the picture data are
another matter, because the computer's decoder decides:

- On macOS a damaged picture stored in tiles, the way iPhones store photos, is refused.
- On macOS a damaged picture stored in one piece can come back partly wrong with no error.
  macOS gives no sign of it.

## Patents

HEVC is covered by patents. The licences here cover copyright only and give no rights under
those patents.

## Building

```bash
python tools/build_wheels.py --local     # the helper for this machine, for the tests
python -m unittest discover -s tests
python tools/build_wheels.py             # all six wheels into dist/
```

Needs Go 1.26 or newer. The helper calls the libraries of macOS and Linux through
[purego](https://github.com/ebitengine/purego), so no C compiler is needed and one machine
builds for all six.
