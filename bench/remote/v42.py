#!/usr/bin/env python3
"""What NFSv4.2 adds, on a mount with vers=4.2, one step per call.

    v42.py copy SRC DST       copy_file_range of the whole file (COPY)
    v42.py holes FILE         punch a hole into the second quarter of the file
                              (DEALLOCATE) and look for it (SEEK)

A step that does not do what it should ends with a message and status 1.
"""
import os
import sys

FALLOC_FL_KEEP_SIZE = 1
FALLOC_FL_PUNCH_HOLE = 2


def copy(src, dst):
    with open(src, "rb") as s, open(dst, "wb") as d:
        left = os.fstat(s.fileno()).st_size
        while left:
            # A request of the client is at most what the server allows.
            n = os.copy_file_range(s.fileno(), d.fileno(), min(left, 1 << 30))
            if n == 0:
                sys.exit(f"copy_file_range stopped with {left} bytes left")
            left -= n
        os.fsync(d.fileno())


def holes(path):
    import ctypes

    libc = ctypes.CDLL(None, use_errno=True)
    libc.fallocate.argtypes = [ctypes.c_int, ctypes.c_int, ctypes.c_int64, ctypes.c_int64]
    fd = os.open(path, os.O_RDWR)
    size = os.fstat(fd).st_size
    quarter = size // 4 // (1 << 20) * (1 << 20)
    if quarter == 0:
        sys.exit(f"{path} is too small for a hole: {size} bytes")
    before = os.fstat(fd).st_blocks
    if libc.fallocate(fd, FALLOC_FL_PUNCH_HOLE | FALLOC_FL_KEEP_SIZE, quarter, quarter) != 0:
        sys.exit(f"fallocate: {os.strerror(ctypes.get_errno())}")
    os.fsync(fd)
    hole = os.lseek(fd, 0, os.SEEK_HOLE)
    data = os.lseek(fd, quarter, os.SEEK_DATA)
    if (hole, data) != (quarter, 2 * quarter):
        sys.exit(f"the hole is at {quarter} to {2 * quarter}; SEEK_HOLE from 0 says {hole}, SEEK_DATA from its begin says {data}")
    os.lseek(fd, quarter, os.SEEK_SET)
    if os.read(fd, 1 << 20).strip(b"\0"):
        sys.exit("the hole does not read as zeros")
    os.close(fd)
    # The attributes of the client may be from before the hole.
    after = os.stat(path).st_blocks
    print(f"blocks of 512 bytes: {before} before the hole, {after} after it; the hole has {quarter // 512}")


if __name__ == "__main__":
    if len(sys.argv) == 4 and sys.argv[1] == "copy":
        copy(sys.argv[2], sys.argv[3])
    elif len(sys.argv) == 3 and sys.argv[1] == "holes":
        holes(sys.argv[2])
    else:
        sys.exit(__doc__)
