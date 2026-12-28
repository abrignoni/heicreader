"""Rewrite a HEIC so its primary picture asks for a crop, a rotation or a mirroring."""
import struct


def _boxes(data, at, end):
    while at < end:
        size, kind = struct.unpack_from(">I4s", data, at)
        yield kind, at, size
        at += size


def _box(kind, body):
    return struct.pack(">I", 8 + len(body)) + kind + body


def crop(width, height, right, down):
    """A clean aperture, its centre moved right and down from the centre of the picture."""
    return b"clap", struct.pack(">IIIIiIiI", width, 1, height, 1, right, 1, down, 1)


def rotate(quarters):
    return b"irot", bytes([quarters])


def mirror(axis):
    """Axis 0 swaps top and bottom, axis 1 swaps left and right."""
    return b"imir", bytes([axis])


def tile_places(data):
    """(offset, length) of each tile of a picture stored in tiles, row by row.

    Made for the files in tests/data, like ask_for.
    """
    start, size = next((at, size) for kind, at, size in _boxes(data, 0, len(data)) if kind == b"meta")
    where = {kind: (at, size) for kind, at, size in _boxes(data, start + 12, start + size)}
    primary, = struct.unpack_from(">H", data, where[b"pitm"][0] + 12)
    at, size = where[b"iref"]
    tiles = next(struct.unpack_from(">%dH" % count, data, ref + 12)
                 for kind, ref, _size in _boxes(data, at + 12, at + size)
                 for source, count in [struct.unpack_from(">HH", data, ref + 8)]
                 if kind == b"dimg" and source == primary)
    at = where[b"iloc"][0]
    assert data[at + 8] == 1 and data[at + 12:at + 14] == b"\x44\x00", data[at + 8:at + 14]
    count, = struct.unpack_from(">H", data, at + 14)
    places = {}
    for i in range(count):  # each entry: item, method, reference, one extent, offset, length
        item, _method, _reference, extents, offset, length = struct.unpack_from(">HHHHII", data, at + 16 + i * 16)
        assert extents == 1
        places[item] = offset, length
    return [places[item] for item in tiles]


def ask_for(data, *properties):
    """data with these properties, in this order, in place of the primary picture's own.

    A picture that belongs to the primary one, such as its transparency, gets them too, which
    is how Apple writes them.
    Made for the files in tests/data: 16-bit item ids, 4-byte offsets and lengths.
    """
    start, size = next((at, size) for kind, at, size in _boxes(data, 0, len(data)) if kind == b"meta")
    parts = list(_boxes(data, start + 12, start + size))
    where = {kind: (at, size) for kind, at, size in parts}
    primary, = struct.unpack_from(">H", data, where[b"pitm"][0] + 12)
    changed = {primary}
    if b"iref" in where:
        iref_at, iref_size = where[b"iref"]
        for kind, at, _size in _boxes(data, iref_at + 12, iref_at + iref_size):
            item, _count, first = struct.unpack_from(">HHH", data, at + 8)
            if kind == b"auxl" and first == primary:
                changed.add(item)

    iprp_at, iprp_size = where[b"iprp"]
    inner = {kind: (at, size) for kind, at, size in _boxes(data, iprp_at + 8, iprp_at + iprp_size)}
    ipco_at, ipco_size = inner[b"ipco"]
    known = [kind for kind, _at, _size in _boxes(data, ipco_at + 8, ipco_at + ipco_size)]
    replaced = {i for i, kind in enumerate(known, 1) if kind in (b"clap", b"irot", b"imir")}
    added = [0x80 | (len(known) + i) for i in range(1, len(properties) + 1)]
    ipco = _box(b"ipco", data[ipco_at + 8:ipco_at + ipco_size] + b"".join(_box(*p) for p in properties))

    at = inner[b"ipma"][0] + 8
    ipma = data[at:at + 8]
    entries, = struct.unpack_from(">I", data, at + 4)
    at += 8
    for _ in range(entries):
        item, count = struct.unpack_from(">HB", data, at)
        links = list(data[at + 3:at + 3 + count])
        at += 3 + count
        if item in changed:
            links = [link for link in links if link & 0x7F not in replaced] + added
        ipma += struct.pack(">HB", item, len(links)) + bytes(links)
    iprp = _box(b"iprp", ipco + _box(b"ipma", ipma))
    grown = len(iprp) - iprp_size

    iloc_at, iloc_size = where[b"iloc"]
    iloc = bytearray(data[iloc_at:iloc_at + iloc_size])
    version = iloc[8]
    at = 16
    for _ in range(struct.unpack_from(">H", iloc, 14)[0]):
        at += 2
        in_file = True
        if version:
            in_file = iloc[at + 1] & 15 == 0
            at += 2
        at += 2 + (iloc[13] >> 4)
        extents, = struct.unpack_from(">H", iloc, at)
        at += 2
        for _ in range(extents):
            if in_file:
                struct.pack_into(">I", iloc, at, struct.unpack_from(">I", iloc, at)[0] + grown)
            at += 8

    new = {b"iprp": iprp, b"iloc": bytes(iloc)}
    meta = b"".join(new.get(kind, data[at:at + size]) for kind, at, size in parts)
    return (data[:start] + _box(b"meta", data[start + 8:start + 12] + meta) + data[start + size:])
