"""Verify the ARM64 executable and the bundle slots in its ad-hoc signature."""

import hashlib
import pathlib
import struct
import sys


def verify(app):
    contents = app / "Contents"
    image = (contents / "MacOS/FanqieTXT").read_bytes()
    magic, cpu_type, _, _, command_count = struct.unpack_from("<5I", image)
    if magic != 0xFEEDFACF or cpu_type != 0x0100000C:
        raise ValueError("expected an ARM64 Mach-O")

    position = 32
    for _ in range(command_count):
        command, length = struct.unpack_from("<II", image, position)
        if command == 0x1D:  # LC_CODE_SIGNATURE
            offset, size = struct.unpack_from("<II", image, position + 8)
            break
        position += length
    else:
        raise ValueError("no embedded Mach-O signature")

    signature = image[offset:offset + size]
    magic, _, entry_count = struct.unpack_from(">3I", signature)
    if magic != 0xFADE0CC0:
        raise ValueError("unexpected signature container")
    for index in range(entry_count):
        slot, entry_offset = struct.unpack_from(">II", signature, 12 + 8 * index)
        if slot == 0:
            directory = signature[entry_offset:]
            break
    else:
        raise ValueError("no primary CodeDirectory")

    header = struct.unpack_from(">9I4B", directory)
    magic, _, _, flags, hashes, _, specials, pages, limit, width, hash_type, _, page_exp = header
    page_size = 1 << page_exp
    if (magic != 0xFADE0C02 or not flags & 2 or specials < 3 or hash_type != 2
        or width != 32 or limit != offset or pages != (limit + page_size - 1) // page_size):
        raise ValueError("unexpected ad-hoc CodeDirectory")

    def check(slot, data):
        start = hashes + slot * width
        if directory[start:start + width] != hashlib.sha256(data).digest():
            raise ValueError(f"signature hash mismatch at slot {slot}")

    for page in range(pages):
        check(page, image[page * page_size:min((page + 1) * page_size, limit)])
    check(-1, (contents / "Info.plist").read_bytes())
    check(-3, (contents / "_CodeSignature/CodeResources").read_bytes())
    print(f"Verified {pages} ARM64 code pages and the signed bundle metadata")


if __name__ == "__main__":
    verify(pathlib.Path(sys.argv[1]))
