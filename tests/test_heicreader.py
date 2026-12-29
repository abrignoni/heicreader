"""heicreader against synthetic fixtures, through the helper binary in heicreader/bin.

tests/data holds three synthetic images, made for these tests:
  plain.heic        200x120, a red block at x 10-59, y 10-29 (saved by macOS sips)
  orientation.heic  the same picture with Exif Orientation 6 and the matching rotation,
                    so it decodes as 120x200 while its Exif still says 6
  grid_alpha.heic   1100x700, alpha stored as a grid of its own, the way macOS writes it:
                    opaque inside an ellipse, transparent outside, half transparent in
                    the first 40 columns (saved by sips)
  ten_bit.heic      the same picture as plain.heic with 10 bits per colour (saved by Core Image)
  transparent.heic  200x120 and fully transparent, a real picture that decodes to nothing
Build the helper first: python tools/build_wheels.py --local

The helper uses the decoder of the computer. HEICREADER_EXPECT=decoder or =none says which
answer this computer has to give, so that a skipped test cannot pass for a tested one.
"""
import os
import pathlib
import struct
import sys
import threading
import unittest
from concurrent.futures import ThreadPoolExecutor
from unittest import mock

ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.path[:0] = [str(ROOT), str(ROOT / "tests")]

import heicreader  # noqa: E402  pylint: disable=wrong-import-position
from turned import ask_for, crop, mirror, rotate, tile_places  # noqa: E402  pylint: disable=wrong-import-position

DATA = ROOT / "tests" / "data"


HELPER = heicreader.binary_path() is not None
DECODER = heicreader.available()
EXPECT = os.environ.get("HEICREADER_EXPECT")


class ThisComputerTests(unittest.TestCase):

    @unittest.skipUnless(EXPECT, "HEICREADER_EXPECT is not set")
    def test_this_computer_is_what_it_should_be(self):
        self.assertIn(EXPECT, ("decoder", "none"))
        self.assertTrue(HELPER)
        self.assertEqual(DECODER, EXPECT == "decoder")

    @unittest.skipIf(DECODER or not HELPER, "this computer has a decoder, or no helper is built")
    def test_without_a_decoder_a_good_file_raises_unavailable_and_exif_still_reads(self):
        with self.assertRaises(heicreader.Unavailable) as caught:
            heicreader.decode(DATA / "plain.heic")
        self.assertIn("no HEVC decoder", str(caught.exception))
        self.assertIsNotNone(heicreader.raw_exif(DATA / "orientation.heic"))
        # What is wrong with the file is still said.
        with self.assertRaises(heicreader.HeicReaderError) as caught:
            heicreader.decode((DATA / "plain.heic").read_bytes()[:-10])
        self.assertNotIsInstance(caught.exception, heicreader.Unavailable)


@unittest.skipUnless(DECODER, "this computer has no HEVC decoder, or no helper is built")
class HelperTests(unittest.TestCase):

    def test_a_plain_image_decodes_to_rgb_with_its_colours(self):
        for name in ("plain.heic", "ten_bit.heic"):
            with self.subTest(name):
                decoded = heicreader.decode(DATA / name)
                self.assertEqual((decoded.mode, decoded.width, decoded.height), ("RGB", 200, 120))
                self.assertEqual(len(decoded.pixels), 200 * 120 * 3)
                offset = (20 * 200 + 35) * 3
                red, green, blue = decoded.pixels[offset:offset + 3]
                self.assertGreater(red, 225)
                self.assertLess(max(green, blue), 35)
                self.assertLess(decoded.pixels[0], 60)  # outside the block

    def test_bytes_and_paths_give_the_same_pixels(self):
        path = DATA / "plain.heic"
        self.assertEqual(heicreader.decode(path), heicreader.decode(path.read_bytes()))
        self.assertEqual(heicreader.decode(path), heicreader.decode(str(path)))

    def test_a_grid_whose_alpha_is_a_grid_keeps_its_alpha(self):
        decoded = heicreader.decode(DATA / "grid_alpha.heic")
        self.assertEqual((decoded.mode, decoded.width, decoded.height), ("RGBA", 1100, 700))

        def alpha(x, y):
            return decoded.pixels[(y * decoded.width + x) * 4 + 3]

        self.assertGreaterEqual(alpha(550, 350), 250)
        self.assertLessEqual(alpha(150, 20), 5)
        self.assertTrue(115 <= alpha(10, 350) <= 140, alpha(10, 350))

    def test_rotation_is_applied_and_the_stored_exif_is_left_alone(self):
        decoded = heicreader.decode(DATA / "orientation.heic")
        self.assertEqual((decoded.width, decoded.height), (120, 200))
        exif = heicreader.raw_exif(DATA / "orientation.heic")
        self.assertIsNotNone(exif)
        self.assertTrue(exif.startswith((b"MM\x00*", b"II*\x00")), exif[:4])
        try:
            from PIL import Image  # pylint: disable=import-outside-toplevel
        except ImportError:
            return
        tags = Image.Exif()
        tags.load(exif)
        self.assertEqual(tags.get(274), 6)
        self.assertEqual(tags.get(271), "heicreader test")

    def test_a_crop_a_rotation_and_a_mirroring_are_applied_once_and_in_order(self):
        data = (DATA / "plain.heic").read_bytes()
        # For each request: the size, and where the middle of the red block ends up.
        for wanted, size, red in (
                ((), (200, 120), (35, 20)),
                ((rotate(1),), (120, 200), (20, 164)),
                ((rotate(2),), (200, 120), (164, 99)),
                ((rotate(3),), (120, 200), (99, 35)),
                ((mirror(0),), (200, 120), (35, 99)),
                ((mirror(1),), (200, 120), (164, 20)),
                ((rotate(1), mirror(0)), (120, 200), (20, 35)),
                ((rotate(1), mirror(1)), (120, 200), (99, 164)),
                ((crop(100, 60, -30, -20),), (100, 60), (19, 9)),  # and cuts the block
                ((crop(100, 60, -30, -20), rotate(1)), (60, 100), (9, 80))):
            with self.subTest(wanted=wanted):
                decoded = heicreader.decode(ask_for(data, *wanted))
                self.assertEqual((decoded.width, decoded.height), size)
                reds = [(i // 3 % size[0], i // 3 // size[0]) for i in range(0, len(decoded.pixels), 3)
                        if decoded.pixels[i] > 200 and decoded.pixels[i + 1] < 60 and decoded.pixels[i + 2] < 60]
                self.assertTrue(reds)
                middle = [(min(axis) + max(axis)) / 2 for axis in zip(*reds)]
                self.assertLessEqual(max(abs(a - b) for a, b in zip(middle, red)), 2, middle)

    def test_the_transparency_turns_with_its_picture(self):
        data = (DATA / "grid_alpha.heic").read_bytes()
        before = heicreader.decode(data)
        after = heicreader.decode(ask_for(data, rotate(1)))
        self.assertEqual((after.mode, after.width, after.height), ("RGBA", 700, 1100))
        for x, y in ((10, 350), (150, 20), (550, 350), (1090, 690)):
            old = before.pixels[(y * 1100 + x) * 4 + 3]
            new = after.pixels[((1099 - x) * 700 + y) * 4 + 3]
            self.assertLessEqual(abs(old - new), 3, (x, y))

    def test_colours_are_the_ones_the_file_stores(self):
        for name, wanted in (("plain", {(100, 60): (127, 127, 90), (35, 20): (254, 0, 0)}),
                             ("grid_alpha", {(550, 350): (127, 127, 127), (10, 350): (2, 127, 51)}),
                             ("ten_bit", {(35, 20): (255, 0, 0)})):
            decoded = heicreader.decode(DATA / f"{name}.heic")
            for (x, y), colour in wanted.items():
                at = (y * decoded.width + x) * len(decoded.mode)
                got = tuple(decoded.pixels[at:at + 3])
                self.assertLessEqual(max(abs(a - b) for a, b in zip(got, colour)), 5, (name, x, y, got))

    def test_colours_stored_multiplied_by_the_alpha_come_back_straight(self):
        data = (DATA / "grid_alpha.heic").read_bytes()
        marked = data.replace(bytes.fromhex("4e01a50400"), bytes.fromhex("4e01a50410"))
        self.assertNotEqual(data, marked)
        before, after = heicreader.decode(data), heicreader.decode(marked)
        changed = 0
        for at in range(0, len(before.pixels), 4 * 97):
            *old, alpha = before.pixels[at:at + 4]
            *new, same = after.pixels[at:at + 4]
            self.assertEqual(alpha, same)
            if alpha > 16:
                for a, b in zip(old, new):
                    self.assertLessEqual(abs(min(255, a * 255 / alpha) - b), 4, (at, old, alpha, new))
                changed += old != new
        self.assertGreater(changed, 100)

    def test_to_pil(self):
        try:
            import PIL  # noqa: F401  pylint: disable=import-outside-toplevel,unused-import
        except ImportError:
            self.skipTest("Pillow is not installed")
        image = heicreader.to_pil(DATA / "grid_alpha.heic")
        self.assertEqual((image.mode, image.size), ("RGBA", (1100, 700)))

    def test_damaged_input_raises_and_the_helper_keeps_working(self):
        data = (DATA / "plain.heic").read_bytes()
        for bad in (data[:200], data[:-10], b"not an image at all", b""):
            with self.assertRaises(heicreader.HeicReaderError) as caught:
                heicreader.decode(bad)
            self.assertNotIsInstance(caught.exception, heicreader.Unavailable)
        self.assertEqual(heicreader.decode(DATA / "plain.heic").width, 200)

    def _read_tiles(self, part, whole, turned=False):
        """Which of the 6 tiles are there, each checked to be all there and right, or all empty."""
        image, there = part.image, set()
        self.assertEqual((image.width, image.height), (700, 1100) if turned else (1100, 700))
        size = len(image.mode)
        for y in range(0, 700, 7):
            for x in range(0, 1100, 11):
                at = ((1099 - x) * 700 + y if turned else y * 1100 + x) * size
                pixel = image.pixels[at:at + size]
                if size == 3 or pixel[3]:
                    self.assertEqual(pixel[:3] + pixel[3:], whole.pixels[(y * 1100 + x) * 3:][:3] + b"\xff" * (size - 3))
                    there.add(y // 512 * 3 + x // 512)
                else:
                    self.assertEqual(pixel, bytes(4))
        gone = sum(1 for at in range(3, len(image.pixels), 4) if not image.pixels[at]) if size == 4 else 0
        areas = [w * h for h in (512, 188) for w in (512, 512, 76)]
        self.assertEqual(gone, sum(area for i, area in enumerate(areas) if i not in there))
        self.assertEqual((part.tiles, part.read), (6, len(there)))
        return there

    def test_the_readable_part_of_a_damaged_picture(self):
        data = (DATA / "grid_alpha.heic").read_bytes()
        places = tile_places(data)
        self.assertEqual(len(places), 6)
        whole = heicreader.readable_part(data)
        self.assertEqual((whole.tiles, whole.read, whole.image.mode), (6, 6, "RGB"))
        whole = whole.image
        for lost in ({4}, {0}, {1, 2, 5}):
            bad = bytearray(data)
            for i in lost:
                at, size = places[i]
                bad[at + size // 2:at + size] = bytes(size - size // 2)
            with self.subTest(lost=lost):
                self.assertEqual(self._read_tiles(heicreader.readable_part(bad), whole), set(range(6)) - lost)
                turned = heicreader.readable_part(ask_for(bytes(bad), rotate(1)))
                self.assertEqual(self._read_tiles(turned, whole, turned=True), set(range(6)) - lost)
        for i in range(6):
            cut = places[i][0] + places[i][1] - 1
            left = {j for j, (at, size) in enumerate(places) if at + size <= cut}
            with self.subTest(cut=cut):
                with self.assertRaises(heicreader.HeicReaderError):
                    heicreader.decode(data[:cut])
                if left:
                    self.assertEqual(self._read_tiles(heicreader.readable_part(data[:cut]), whole), left)
                else:
                    with self.assertRaises(heicreader.HeicReaderError) as caught:
                        heicreader.readable_part(data[:cut])
                    self.assertIn("no part of the picture", str(caught.exception))

    def test_there_is_no_readable_part_of_a_picture_in_one_piece(self):
        data = (DATA / "plain.heic").read_bytes()
        for bad in (data, data[:-10], data[:200], b"", b"not an image at all"):
            with self.assertRaises(heicreader.HeicReaderError) as caught:
                heicreader.readable_part(bad)
            self.assertNotIsInstance(caught.exception, heicreader.Unavailable)

    def test_only_a_file_that_ends_too_early_is_called_cut_short(self):
        data = (DATA / "plain.heic").read_bytes()
        for cut in (data[:200], data[:-10]):
            with self.assertRaises(heicreader.CutShort):
                heicreader.decode(cut)
        for other in (b"not an image at all", b"", data[:-200] + bytes(200)):
            try:
                heicreader.decode(other)
            except heicreader.HeicReaderError as ex:
                self.assertNotIsInstance(ex, heicreader.CutShort)

    def test_a_fully_transparent_picture_is_not_called_damaged(self):
        try:
            decoded = heicreader.decode(DATA / "transparent.heic")
        except heicreader.HeicReaderError as ex:
            self.assertIn("no picture could be read", str(ex))
            self.assertNotIn("damaged", str(ex))
        else:
            self.assertEqual(set(decoded.pixels[3::4]), {0})

    def test_a_timeout_kills_the_helper_and_the_next_call_starts_a_new_one(self):
        # A stand-in helper that never answers, so the timeout is what ends the request.
        helper = heicreader._Helper()  # pylint: disable=protected-access
        silent = [sys.executable, "-c", "import time; time.sleep(60)"]
        with mock.patch.object(helper, "_command", return_value=silent):
            with self.assertRaises(heicreader.HeicReaderError) as caught:
                helper.request("decode", (DATA / "plain.heic").read_bytes(), 0.5)
        self.assertIn("timed out", str(caught.exception))
        self.assertIsNone(helper._proc)  # pylint: disable=protected-access
        answer, body = helper.request("decode", (DATA / "plain.heic").read_bytes(), 30)
        self.assertEqual((answer["w"], len(body)), (200, 200 * 120 * 3))
        helper.close()

    def test_pictures_read_at_the_same_time_are_not_mixed_up(self):
        names = ["plain.heic", "orientation.heic", "grid_alpha.heic", "ten_bit.heic"]
        alone = {name: heicreader.decode(DATA / name) for name in names}
        with ThreadPoolExecutor(8) as pool:
            for name, got in zip(names * 10, pool.map(lambda n: heicreader.decode(DATA / n), names * 10)):
                self.assertEqual(got, alone[name], name)

    def test_the_helper_reports_a_version(self):
        self.assertTrue(heicreader.helper_version())

    def test_close_then_use_again(self):
        heicreader.close()
        self.assertEqual(heicreader.decode(DATA / "plain.heic").height, 120)


def _box(kind, body):
    return struct.pack(">I", 8 + len(body)) + kind + body


def _heif(block, *, items=(2,), describes=1, extents=None):
    """A made-up file with an Exif item: primary picture 1, Exif items as named."""
    ftyp = _box(b"ftyp", b"heic\0\0\0\0heic")
    infe = b"".join(_box(b"infe", struct.pack(">IHH4s", 2 << 24, i, 0, b"Exif") + b"\0") for i in items)

    def meta(at):
        places = extents(at) if extents else [(at, len(block))]
        iloc = struct.pack(">IBBH", 0, 0x44, 0, len(items))
        for i in items:
            iloc += struct.pack(">HHH", i, 0, len(places)) + b"".join(struct.pack(">II", *p) for p in places)
        return _box(b"meta", bytes(4) + _box(b"pitm", struct.pack(">IH", 0, 1))
                    + _box(b"iinf", struct.pack(">IH", 0, len(items)) + infe) + _box(b"iloc", iloc)
                    + _box(b"iref", bytes(4) + _box(b"cdsc", struct.pack(">HHH", items[-1], 1, describes))))
    start = len(ftyp) + len(meta(0)) + 8
    return ftyp + meta(start) + _box(b"mdat", block)


class ExifTests(unittest.TestCase):
    TIFF = b"II*\x00\x08\0\0\0\0\0"

    def test_no_helper_is_needed(self):
        with mock.patch.object(heicreader, "binary_path", return_value=None):
            exif = heicreader.raw_exif(DATA / "orientation.heic")
            self.assertTrue(exif.startswith((b"MM\x00*", b"II*\x00")), exif[:4])
            self.assertIsNone(heicreader.raw_exif(DATA / "plain.heic"))

    def test_the_offset_in_front_is_followed_and_a_wrong_one_is_not_trusted(self):
        for front in (bytes(4), b"\0\0\0\6Exif\0\0", b"\xff\xff\xff\xffExif\0\0", b"\0\0\0\1"):
            self.assertEqual(heicreader.raw_exif(_heif(front + self.TIFF)), self.TIFF, front)

    def test_a_block_that_describes_another_picture_is_not_returned(self):
        self.assertIsNone(heicreader.raw_exif(_heif(bytes(4) + self.TIFF, describes=7)))
        self.assertEqual(heicreader.raw_exif(_heif(bytes(4) + self.TIFF, items=(2, 3))), self.TIFF)

    def test_a_block_in_two_pieces_is_joined(self):
        block = bytes(4) + self.TIFF
        data = _heif(block, extents=lambda at: [(at, 6), (at + 6, len(block) - 6)])
        self.assertEqual(heicreader.raw_exif(data), self.TIFF)

    def test_a_place_outside_the_file_gives_no_exif(self):
        block = bytes(4) + self.TIFF
        for places in ([(0xFFFFFFF0, 14)], [(0, 0xFFFFFFFF)], [(0, 150)] * 60000):
            self.assertIsNone(heicreader.raw_exif(_heif(block, extents=lambda at, p=places: p)))

    def test_an_item_list_of_nothing_ends(self):
        good = _heif(bytes(4) + self.TIFF)
        start = good.index(b"iloc") - 4
        size = struct.unpack_from(">I", good, start)[0]
        iloc = _box(b"iloc", struct.pack(">IHH", 0, 0, 65535) + struct.pack(">HHH", 9, 0, 65535) * 65535)
        meta = good.index(b"meta") - 4
        data = bytearray(good[:start] + iloc + good[start + size:])
        struct.pack_into(">I", data, meta, struct.unpack_from(">I", good, meta)[0] - size + len(iloc))
        self.assertIsNone(heicreader.raw_exif(bytes(data)))

    def test_any_changed_byte_or_cut_gives_an_answer_never_an_exception(self):
        for data in (_heif(bytes(4) + self.TIFF), (DATA / "orientation.heic").read_bytes()):
            for at in range(min(len(data), 1200)):
                self.assertLessEqual(len(heicreader.raw_exif(data[:at]) or b""), len(data))
                for value in (0, 1, 0x7F, 0xFF):
                    changed = data[:at] + bytes([value]) + data[at + 1:]
                    self.assertLessEqual(len(heicreader.raw_exif(changed) or b""), len(data))


class SideBySideTests(unittest.TestCase):

    def test_as_many_requests_as_helpers_run_at_once_and_the_next_one_waits(self):
        inside, most, lock, meet = [], [0], threading.Lock(), threading.Barrier(3)

        def request(helper, *_args):
            with lock:
                inside.append(helper)
                most[0] = max(most[0], len(inside))
                self.assertEqual(len(set(inside)), len(inside))
            meet.wait(30)       # passes only when three requests are here at the same time
            with lock:
                inside.remove(helper)

        with mock.patch.object(heicreader._Helper, "request", request):  # pylint: disable=protected-access
            helpers = heicreader._Helpers(3)  # pylint: disable=protected-access
            with ThreadPoolExecutor(9) as pool:
                list(pool.map(lambda _n: helpers.request("decode", b"", 1), range(9)))
        self.assertEqual(most, [3])

    def test_one_caller_uses_one_helper_and_an_error_gives_it_back(self):
        used = []

        def request(helper, *_args):
            used.append(helper)
            raise heicreader.HeicReaderError("no")

        with mock.patch.object(heicreader._Helper, "request", request):  # pylint: disable=protected-access
            helpers = heicreader._Helpers(4)  # pylint: disable=protected-access
            for _ in range(9):
                with self.assertRaises(heicreader.HeicReaderError):
                    helpers.request("decode", b"", 1)
        self.assertEqual((len(used), len(set(used))), (9, 1))


class NoHelperTests(unittest.TestCase):

    def test_a_helper_that_does_not_start_is_unavailable(self):
        helper = heicreader._Helper()  # pylint: disable=protected-access
        with mock.patch.object(helper, "_command", return_value=[str(ROOT / "no-such-program")]):
            with self.assertRaises(heicreader.Unavailable) as caught:
                helper.request("probe", b"", 5)
        self.assertNotIn(str(ROOT), str(caught.exception))

    def test_a_frozen_linux_program_hands_the_helper_the_library_path_of_the_system(self):
        environment = heicreader._environment  # pylint: disable=protected-access
        with mock.patch.object(sys, "platform", "linux"), \
                mock.patch.dict(os.environ, {"LD_LIBRARY_PATH": "/app"}, clear=True):
            self.assertEqual(environment(), {"LD_LIBRARY_PATH": "/app"})
            with mock.patch.object(sys, "frozen", True, create=True):
                self.assertEqual(environment(), {})
                os.environ["LD_LIBRARY_PATH_ORIG"] = "/own"
                self.assertEqual(environment(), {"LD_LIBRARY_PATH": "/own"})

    @unittest.skipUnless(HELPER, "no helper is built")
    def test_what_to_install_speaks_only_when_there_is_no_decoder(self):
        steps = heicreader.what_to_install()
        self.assertEqual(bool(steps), not DECODER, steps)
        if steps:
            self.assertGreater(len(steps), 1)

    def test_what_to_install_says_nothing_when_the_check_fails(self):
        silent = [sys.executable, "-c", "import time; time.sleep(60)"]
        with mock.patch.object(heicreader._Helper, "_command", return_value=silent):  # pylint: disable=protected-access
            self.assertEqual(heicreader.what_to_install(timeout=0.5), [])

    def test_what_to_install_without_a_helper_gives_the_reason(self):
        with mock.patch.object(heicreader, "binary_path", return_value=None):
            self.assertEqual(heicreader.what_to_install(), ["no heicreader helper is installed for this platform"])

    def test_no_binary_raises_unavailable(self):
        helper = heicreader._Helper()  # pylint: disable=protected-access
        with mock.patch.object(heicreader, "binary_path", return_value=None):
            with self.assertRaises(heicreader.Unavailable):
                helper.request("version", b"", 5)

    def test_unavailable_is_a_heicreader_error(self):
        self.assertTrue(issubclass(heicreader.Unavailable, heicreader.HeicReaderError))


if __name__ == "__main__":
    unittest.main()
