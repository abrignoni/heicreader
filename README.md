# heicreader

heicreader opens HEIC and HEIF images, the format iPhones save photos in, and hands back the
pixels and the Exif block. The LEAPPs use it to show HEIC media in their reports as JPEG or PNG.

It is a small Python package around a helper program written in Go. It has no HEVC decoder of
its own (HEVC is the compression inside a HEIC). The helper asks the computer to decode:

| System | What it uses | What to install |
| --- | --- | --- |
| macOS | ImageIO | Nothing |
| Windows | Windows Imaging Component | HEIF Image Extensions and HEVC Video Extensions, from the Microsoft Store |
| Linux with glibc | `libheif.so.1` | libheif 1.x with its HEVC plugin, see below |
| Linux with musl, such as Alpine | Nothing | It cannot decode there |

The packages for Linux, each tried in a container of that system:

| System | Command |
| --- | --- |
| Ubuntu 24.04 and 26.04, Debian 13 | `sudo apt install libheif1 libheif-plugin-libde265` |
| Ubuntu 22.04, Debian 12 | `sudo apt install libheif1` |
| Fedora 43 and 44 | `sudo dnf install libheif-freeworld`, after adding [RPM Fusion free](https://rpmfusion.org/Configuration) |

The licence texts of what is built into the helper are in
[LICENSES](LICENSES/THIRD-PARTY-NOTICES.md).

## Use

```python
import heicreader

image = heicreader.to_pil("IMG_0001.HEIC")       # a Pillow image (Pillow must be installed)
decoded = heicreader.decode(path_or_bytes)       # mode ("RGB" or "RGBA"), width, height, pixels
exif = heicreader.raw_exif(path_or_bytes)        # the Exif block as stored, or None
part = heicreader.readable_part(path_or_bytes)   # what is left of a damaged picture, see below
heicreader.available()                           # whether this computer can decode HEVC
heicreader.what_to_install()                     # what it needs when it cannot, line by line
```

A decode applies the rotation, mirroring and crop the file asks for, so the image comes out
the way it is meant to be shown. `raw_exif` returns the Exif block as stored in the file. The
Orientation tag is left as the file has it, it is not rewritten to 1. It is read in Python, so
it works on a computer that cannot decode.

When a decode fails, the helper tries a picture it carries. If the computer cannot decode that
one either, the error is `heicreader.Unavailable` and says what to install. Otherwise it is
`heicreader.HeicReaderError`, and the file is the reason.

The helper starts on the first call and stays running, so reading a thousand images costs one
program start. Threads that read at the same time get a helper each, up to four (fewer on a computer
with fewer cores); more callers than that wait. A damaged file raises `heicreader.HeicReaderError` and the next call carries on.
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

Version 0.2.0 was compared with 0.1.0, which had a decoder of its own. The differences are the
average per colour, out of 255.

- On macOS 27.2: 54 HEIC files from four public test images and 3 made-up ones. Size,
  orientation, transparency and Exif were the same on all 57. Colours differed by at most 1.41.
  In a run of iLEAPP over two public images, one more picture in 295 differed clearly: its colours
  are stored multiplied by its transparency. 0.1.0 showed its soft edges too dark, 0.2.0 does not.
- On Windows 11 (ARM) with HEVC Video Extensions 2.5.48: made-up files only. Size and
  transparency were the same. Colours differed by at most 1.4, with and without a colour profile.
- On Windows 11 (ARM) with HEVC Video Extensions 2.5.55, against 0.2.0 on macOS: 142 HEIC files
  from 14 public test images. Windows refuses two of them, 5x10 pixels with 12 bits per colour.
  Size and transparency were the same on the other 140. Colours differed by at most 1.9, apart
  from three small pictures whose crop starts at half a pixel (3.4 to 5.2).
- On Ubuntu 24.04 with libheif: made-up files only. Size and transparency were the same. Colours
  differed by at most 1.9.

Left to itself, Windows gives a one-piece picture without a colour profile other colours than macOS
and Linux: 5 to 8 off on average, and pure red comes out as 255, 25, 0. The helper hands Windows a
copy in memory with a Display P3 profile, which makes it use the values the file states. Nothing is
converted to Display P3, and the file itself is never changed.

On macOS a HEIC whose colours are stored multiplied by its transparency is a case of its own: macOS 15
and 27 give the straight colours back, macOS 13.7.8 does not. The helper asks the system with a small
picture and does it itself where needed.

Rotation, mirroring, crop, colours and 10 bits per colour are tested on macOS, Windows 11 and
Ubuntu each time this repository changes. The helper for x64 gave the same pictures on
Windows 11 on ARM, which runs it emulated: two of them differ, by at most 1. The tests also pass on
an x64 computer with Windows 11, HEVC Video Extensions 2.5.55 and HEIF Image Extensions 1.2.70.

## Damaged files

A file that ends too early is refused on every system, with `heicreader.CutShort`. When
bytes inside the picture data have changed, the computer's decoder decides, and it can return a
picture that is partly wrong with no error. Measured by changing 1 to 512 bytes at a time in five made-up pictures of 500x400 to
4032x3024, two of them stored in tiles, the way iPhones store photos:

| Decoder | Damaged copies returned as a picture, with no error | How much of that picture was still right |
| --- | --- | --- |
| 0.1.0, on macOS | None of 60 | |
| macOS 27.2 | None of 120, on four of the five | |
| Windows 11 | 79 of 210 | Anything from almost nothing to 99.9% |
| Ubuntu 24.04, libheif with libde265 | 210 of 210 | Anything from almost nothing to all of it |

These numbers hold for the versions they were measured on. macOS 13.7.8 on an Intel Mac returned a
picture with 600 zeroed bytes as whole, with no error and 27,053 of its 770,000 pixels wrong. macOS
27.2.1 refuses the same file.

The same on 54 real pictures from public test images, on macOS 27.2 only:

| Decoder | 20 pictures in one piece, 240 damaged copies | 34 pictures in tiles, 408 damaged copies |
| --- | --- | --- |
| 0.1.0 | 1 wrong picture | 9 wrong pictures, 83% right or better |
| macOS 27.2 | 1 wrong picture | 1 wrong picture |

A few more copies came back unchanged, because the damaged bytes were not part of the picture.
So a picture that looks broken may come from a damaged file, and on Linux nothing else will
say so. Go back to the original file when a picture matters.

`readable_part` is for a file that `decode` refuses. Phones store a photo in tiles, and it returns
the tiles that can still be read, in their places. The others are fully transparent. `part.tiles`
is how many there are, `part.read` how many could be read. A picture in one piece has no such
parts, so it raises. It finds the tiles that are missing, end too early, or are refused by the
computer's decoder. Damage the decoder does not report stays unseen here too.

## Building

```bash
python tools/build_wheels.py --local     # the helper for this machine, for the tests
python -m unittest discover -s tests
python tools/build_wheels.py             # all six wheels into dist/
```

Needs Go 1.26 or newer. The helper calls the libraries of macOS and Linux through
[purego](https://github.com/ebitengine/purego), so no C compiler is needed and one machine
builds for all six.
