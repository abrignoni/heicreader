"""Read HEIC and HEIF images through the heicreader helper that ships in this package.

The helper is a small Go program that asks the operating system to decode the picture:
ImageIO on macOS, the Windows Imaging Component on Windows, and libheif on Linux when it is
installed. It has no HEVC decoder of its own, so on a computer without one decode() raises
Unavailable. It is started once and kept running, so reading many images costs one process
start, not one per image. Threads that read at the same time get a helper each, up to four.

    import heicreader
    image = heicreader.to_pil('IMG_0001.HEIC')          # a Pillow image, or raises
    decoded = heicreader.decode(data_or_path)            # mode, width, height, pixels
    exif = heicreader.raw_exif(data_or_path)             # the stored Exif block, or None

A decode applies the file's clean aperture, rotation and mirroring, so the image comes
out the way it is meant to be shown. raw_exif returns the Exif block as stored, Orientation
tag included, without rewriting anything. It needs neither the helper nor a decoder.
"""

from __future__ import annotations

import atexit
import errno
import json
import os
import queue
import subprocess
import sys
import threading
from pathlib import Path
from typing import NamedTuple, Union

from heicreader import _exif

__version__ = "0.3.0"

Source = Union[str, bytes, bytearray, memoryview, os.PathLike]

DEFAULT_TIMEOUT = 120.0


class HeicReaderError(Exception):
    """The helper could not read the image."""


class Unavailable(HeicReaderError):
    """This computer cannot decode HEVC, so the file is not the reason."""


class CutShort(HeicReaderError):
    """The file ends before the data it names. True of the file on every computer."""


class Decoded(NamedTuple):
    mode: str        # "RGB" or "RGBA", 8 bits per sample
    width: int
    height: int
    pixels: bytes    # row by row, no padding


class ReadablePart(NamedTuple):
    image: Decoded   # "RGBA" when a tile is missing
    tiles: int       # how many tiles the picture has
    read: int        # how many of them could be read


def binary_path() -> Path | None:
    """The helper inside this package, or None when the platform has none.

    A frozen program built with PyInstaller keeps the same layout when the binary is
    added under heicreader/bin, so one rule finds it in both cases.
    """
    name = "heicreader.exe" if os.name == "nt" else "heicreader"
    path = Path(__file__).resolve().parent / "bin" / name
    return path if path.is_file() else None


def available(timeout: float = 30.0) -> bool:
    """Whether this computer can decode HEVC. The helper tries it on a picture it carries."""
    try:
        _helper.request("probe", b"", timeout)
    except HeicReaderError:
        return False
    return True


# What gives a computer an HEVC decoder. The error of a failed decode says the same in short.
_INSTALL = {
    "win32": ("HEIF Image Extension, free in the Microsoft Store: "
              "https://apps.microsoft.com/detail/9pmmsr1cgpwg",
              "HEVC Video Extensions, needed as well, $0.99 there in the United States: "
              "https://apps.microsoft.com/detail/9nmzlz57r3t7"),
    "linux": ("Ubuntu 24.04 or newer, Debian 13: sudo apt install libheif1 libheif-plugin-libde265",
              "Ubuntu 22.04, Debian 12: sudo apt install libheif1",
              "Fedora: add RPM Fusion free, then sudo dnf install libheif-freeworld"),
}


def what_to_install(timeout: float = 30.0) -> list[str]:
    """What this computer needs before it can decode, or nothing when it can.

    On Windows every line is needed. On Linux there is one line for each distribution.
    Nothing is returned either when the check itself fails or takes longer than timeout, so a
    line always means that there is no decoder. It uses a helper of its own, so it can run in
    a thread beside other calls.
    """
    helper = _Helper()
    try:
        helper.request("probe", b"", timeout)
    except Unavailable as ex:
        started = helper._proc is not None  # pylint: disable=protected-access
        return list(_INSTALL[sys.platform]) if started and sys.platform in _INSTALL else [str(ex)]
    except HeicReaderError:
        pass
    finally:
        helper.close()
    return []


def _environment() -> dict[str, str]:
    """The environment for the helper.

    A program frozen by PyInstaller on Linux points LD_LIBRARY_PATH at the libraries it
    carries and keeps the original value in LD_LIBRARY_PATH_ORIG. The helper loads the
    libheif of the system, which needs the libraries of the system.
    """
    env = dict(os.environ)
    if getattr(sys, "frozen", False) and sys.platform.startswith("linux"):
        original = env.pop("LD_LIBRARY_PATH_ORIG", None)
        env.pop("LD_LIBRARY_PATH", None)
        if original:
            env["LD_LIBRARY_PATH"] = original
    return env


def _read_exact(stream, size: int) -> bytes:
    chunks, left = [], size
    while left:
        chunk = stream.read(left)
        if not chunk:
            raise HeicReaderError("the helper stopped mid-answer")
        chunks.append(chunk)
        left -= len(chunk)
    return b"".join(chunks)


class _Helper:
    """One running helper, used by one request at a time."""

    def __init__(self):
        self._proc = None
        self._lock = threading.Lock()

    def _command(self) -> list[str]:
        exe = binary_path()
        if exe is None:
            raise Unavailable("no heicreader helper is installed for this platform")
        return [str(exe), "serve"]

    def _start(self):
        command = self._command()
        kwargs = {}
        if os.name == "nt":
            # A windowed program would otherwise flash a console for the helper.
            kwargs["creationflags"] = getattr(subprocess, "CREATE_NO_WINDOW", 0)
        try:
            self._proc = subprocess.Popen(
                command, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                stderr=subprocess.DEVNULL, env=_environment(), **kwargs)
        except OSError as ex:
            reason = f"the heicreader helper did not start: {ex.strerror}"
            if ex.errno in (errno.ENOMEM, errno.EAGAIN, errno.EMFILE, errno.ENFILE):
                raise HeicReaderError(reason) from ex
            # On a Linux without glibc, such as Alpine, this is "No such file or directory".
            raise Unavailable(reason) from ex

    @staticmethod
    def _end(proc, kill: bool):
        """Stop a helper and close both of its pipes."""
        try:
            if kill:
                proc.kill()
            else:
                proc.stdin.close()
            proc.wait(timeout=5)
        except (OSError, ValueError, subprocess.TimeoutExpired):
            try:
                proc.kill()
                proc.wait()
            except OSError:
                pass
        for pipe in (proc.stdin, proc.stdout):
            try:
                pipe.close()
            except (OSError, ValueError):
                pass

    def close(self):
        proc, self._proc = self._proc, None
        if proc is not None:
            self._end(proc, kill=False)

    def request(self, op: str, data: bytes, timeout: float) -> tuple[dict, bytes]:
        with self._lock:
            if self._proc is None or self._proc.poll() is not None:
                self._start()
            proc = self._proc
            # A damaged file must not hang the caller: past the timeout the helper is
            # killed, the read below ends, and the next request starts a new one.
            timer = threading.Timer(timeout, proc.kill)
            timer.daemon = True
            timer.start()
            try:
                proc.stdin.write(json.dumps({"op": op, "len": len(data)}).encode() + b"\n")
                proc.stdin.write(data)
                proc.stdin.flush()
                line = proc.stdout.readline()
                if not line:
                    raise HeicReaderError("the helper stopped")
                answer = json.loads(line)
                body = _read_exact(proc.stdout, int(answer.get("len", 0)))
            except (OSError, ValueError, HeicReaderError) as ex:
                self._proc = None
                self._end(proc, kill=True)
                timed_out = not timer.is_alive()
                raise HeicReaderError(f"timed out after {timeout:g}s" if timed_out else str(ex)) from ex
            finally:
                timer.cancel()
            if not answer.get("ok"):
                kind = (Unavailable if answer.get("unavailable")
                        else CutShort if answer.get("cut") else HeicReaderError)
                raise kind(answer.get("error") or "the helper refused the request")
            return answer, body


class _Helpers:
    """Helpers side by side. One is started only when a request finds the others at work."""

    def __init__(self, most: int):
        self._all = [_Helper() for _ in range(most)]
        self._idle = queue.LifoQueue()      # the one used last comes first, so one caller keeps one
        for helper in self._all:
            self._idle.put(helper)

    def request(self, op: str, data: bytes, timeout: float) -> tuple[dict, bytes]:
        helper = self._idle.get()
        try:
            return helper.request(op, data, timeout)
        finally:
            self._idle.put(helper)

    def close(self):
        for helper in self._all:
            helper.close()


# More than four gained almost nothing where it was measured, and each holds a whole picture.
_helper = _Helpers(min(4, os.cpu_count() or 1))
atexit.register(_helper.close)


def _data(source: Source) -> bytes:
    if isinstance(source, (bytes, bytearray, memoryview)):
        return bytes(source)
    # Read here, not in the helper, so a path in any encoding or length works the same.
    with open(source, "rb") as handle:
        return handle.read()


def decode(source: Source, timeout: float = DEFAULT_TIMEOUT) -> Decoded:
    """Decode a HEIC or HEIF image from a path or its bytes."""
    answer, body = _helper.request("decode", _data(source), timeout)
    return Decoded(answer["mode"], answer["w"], answer["h"], body)


def to_pil(source: Source, timeout: float = DEFAULT_TIMEOUT):
    """Decode into a Pillow image (Pillow must be installed)."""
    from PIL import Image  # pylint: disable=import-outside-toplevel
    decoded = decode(source, timeout)
    return Image.frombytes(decoded.mode, (decoded.width, decoded.height), decoded.pixels)


def readable_part(source: Source, timeout: float = DEFAULT_TIMEOUT) -> ReadablePart:
    """What can be read of a damaged picture, for a file that decode() refuses.

    Only for pictures stored in tiles, the way phones store photos: the tiles that are whole
    are decoded, the others are fully transparent. Transparency the picture itself has is
    left out. Raises when nothing can be read. It cannot find damage the system decoder does
    not report, so a tile that was read can still be wrong.
    """
    answer, body = _helper.request("readable", _data(source), timeout)
    return ReadablePart(Decoded(answer["mode"], answer["w"], answer["h"], body), answer["tiles"], answer["read"])


def raw_exif(source: Source, timeout: float = DEFAULT_TIMEOUT) -> bytes | None:
    """The Exif TIFF block as stored in the file, or None when it has none it can read.

    timeout is kept for callers written for 0.1.0. Nothing here waits.
    """
    del timeout
    return _exif.read(_data(source))


def helper_version(timeout: float = 30.0) -> str:
    """The version the running helper reports."""
    _answer, body = _helper.request("version", b"", timeout)
    return body.decode("ascii", "replace")


def close() -> None:
    """Stop the helpers. The next call starts a new one."""
    _helper.close()


if __name__ == "__main__":  # pragma: no cover
    print(binary_path() or "no helper installed", file=sys.stderr)
