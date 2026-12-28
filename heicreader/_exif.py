"""Find the Exif block in a HEIF file, in plain Python.

Nothing here trusts a length or an offset. Every box and every piece of an item has to lie
inside the file, and a file where one does not gives no Exif.
"""

from __future__ import annotations

TIFF = (b"II*\x00", b"MM\x00*")


class _Damaged(Exception):
    pass


class _Fields:
    """Big-endian numbers read one after another. Reading past the end raises."""

    def __init__(self, data: bytes):
        self.data, self.at = data, 0

    def uint(self, size: int) -> int:
        end = self.at + size
        if size > 8 or end > len(self.data):
            raise _Damaged
        value = int.from_bytes(self.data[self.at:end], "big")
        self.at = end
        return value


def _boxes(data: bytes, strict: bool = True) -> list[tuple[bytes, bytes]]:
    """The boxes in data. When strict is off, the list ends at the first broken one."""
    found, at = [], 0
    while at < len(data):
        if not strict and len(data) - at < 16:
            break
        head = _Fields(data[at:at + 16])
        size, kind, start = head.uint(4), head.uint(4), 8
        if size == 1:
            size, start = head.uint(8), 16
        elif size == 0:
            size = len(data) - at
        if size < start or size > len(data) - at:
            if strict:
                raise _Damaged
            break
        found.append((kind.to_bytes(4, "big"), data[at + start:at + size]))
        at += size
    return found


def _first(boxes, kind: bytes) -> bytes | None:
    return next((body for name, body in boxes if name == kind), None)


def _exif_items(iinf: bytes) -> list[int]:
    """The ids of the items of type Exif, in file order."""
    items = []
    for kind, body in _boxes(iinf[6 if iinf[:1] == b"\x00" else 8:]):
        fields = _Fields(body)
        version = fields.uint(4) >> 24
        if kind != b"infe" or version < 2:
            continue
        item = fields.uint(2 if version == 2 else 4)
        fields.uint(2)  # protection index
        if fields.uint(4) == 0x45786966:  # "Exif"
            items.append(item)
    return items


def _describing(iref: bytes, primary: int) -> set[int]:
    """The items that say they describe the primary picture (cdsc)."""
    size, items = 4 if iref[:1] != b"\x00" else 2, set()
    for kind, body in _boxes(iref[4:]):
        if kind == b"cdsc":
            fields = _Fields(body)
            source = fields.uint(size)
            if primary in [fields.uint(size) for _ in range(fields.uint(2))]:
                items.add(source)
    return items


def _item(iloc: bytes, wanted: int, data: bytes, idat: bytes) -> bytes | None:
    """The bytes of one item, or None when they are not stored in this file."""
    fields = _Fields(iloc)
    version = fields.uint(4) >> 24
    sizes = fields.uint(2)
    offset_size, length_size, base_size, index_size = (sizes >> 12, sizes >> 8 & 15, sizes >> 4 & 15, sizes & 15)
    if not offset_size + length_size:
        raise _Damaged  # pieces without a place or a length would cost nothing to repeat
    wide = 4 if version > 1 else 2
    for _ in range(fields.uint(wide)):
        item = fields.uint(wide)
        method = fields.uint(2) & 15 if version else 0
        reference = fields.uint(2)
        base = fields.uint(base_size)
        pieces, total = [], 0
        for _ in range(fields.uint(2)):
            if version:
                fields.uint(index_size)
            pieces.append((base + fields.uint(offset_size), fields.uint(length_size)))
        if item != wanted:
            continue
        if reference or method > 1:
            return None
        source = idat if method else data
        for start, length in pieces:
            total += length
            if start + length > len(source) or total > len(source):
                raise _Damaged
        return b"".join(source[start:start + length] for start, length in pieces)
    return None


def _tiff(block: bytes) -> bytes | None:
    """The block from its TIFF header on. The first 4 bytes say where that is."""
    start = 4 + int.from_bytes(block[:4], "big")
    if block[start:start + 4] in TIFF:
        return block[start:]
    # Some writers store a wrong offset, so look for the header itself.
    found = [at for at in (block.find(mark) for mark in TIFF) if at >= 0]
    return block[min(found):] if found else None


def read(data: bytes) -> bytes | None:
    """The Exif block of the primary picture, from its TIFF header on, or None."""
    try:
        # Programs append data of their own, so what follows the boxes is not damage.
        meta = _first(_boxes(data, strict=False), b"meta")
        if data[4:8] != b"ftyp" or meta is None:
            return None
        parts = _boxes(meta[4:])
        iinf, iloc, pitm = (_first(parts, kind) for kind in (b"iinf", b"iloc", b"pitm"))
        items = _exif_items(iinf) if iinf else []
        if not items or not iloc or not pitm:
            return None
        # Only the block that says it describes the primary picture is that picture's.
        fields = _Fields(pitm)
        primary = fields.uint(4 if fields.uint(4) >> 24 else 2)
        describing = _describing(_first(parts, b"iref") or b"", primary)
        items = [item for item in items if item in describing]
        if not items:
            return None
        block = _item(iloc, items[0], data, _first(parts, b"idat") or b"")
        return _tiff(block) if block else None
    except _Damaged:
        return None
