"""Check the macOS archive's architecture and read-only segment flags."""

from pathlib import Path
from struct import Struct
import sys
from zipfile import ZipFile


MACHO_HEADER = Struct("<8I")
LOAD_COMMAND = Struct("<2I")
SEGMENT_64 = Struct("<2I16s4Q4I")
MACHO_64 = 0xFEEDFACF
LC_SEGMENT_64 = 0x19
SG_READ_ONLY = 0x10
CPU_TYPES = {"amd64": 0x01000007, "arm64": 0x0100000C}


def verify(path):
    architecture = path.stem.rsplit("_", 1)[-1]
    with ZipFile(path) as archive, archive.open("goecs") as binary:
        magic, cpu, _, _, count, command_size, _, _ = MACHO_HEADER.unpack(binary.read(MACHO_HEADER.size))
        if magic != MACHO_64 or cpu != CPU_TYPES[architecture]:
            raise ValueError(f"{path.name}: unexpected Mach-O architecture")
        commands = binary.read(command_size)

    offset = 0
    for _ in range(count):
        kind, size = LOAD_COMMAND.unpack_from(commands, offset)
        if size < LOAD_COMMAND.size or offset + size > len(commands):
            raise ValueError(f"{path.name}: invalid Mach-O load command")
        if kind == LC_SEGMENT_64:
            _, _, name, *_, flags = SEGMENT_64.unpack_from(commands, offset)
            if name.rstrip(b"\0") == b"__DATA_CONST" and not flags & SG_READ_ONLY:
                raise ValueError(f"{path.name}: __DATA_CONST is missing SG_READ_ONLY")
        offset += size
    print(f"{path.name}: Mach-O metadata verified")


if __name__ == "__main__":
    for archive_path in sys.argv[1:]:
        verify(Path(archive_path))
