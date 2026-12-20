#!/usr/bin/env python3
"""What a client does while the server it has mounted is replaced.

    takeover_load.py prepare DIR
    takeover_load.py idle|read|readwrite DIR AT LABEL OUT

AT is the time, in seconds since the epoch, at which the server is killed.

    idle       nothing until just after AT, then a file is created and read
    read       4 threads read 4 KiB at random places of files they hold open,
               without the page cache; one opens small files and closes them
    readwrite  the same, and 2 threads append 4 KiB and call fsync, and one
               creates, renames and removes files

Every operation is written to OUT with its begin and end. What was appended
and acknowledged is read back at the end.
"""
import mmap
import os
import random
import sys
import threading
import time

BLOCK = 4096
READ_FILES = 4
READ_MB = 16
SMALL = 100
AFTER = 25  # seconds the load goes on after AT
PAUSE = 0.005


def block(name, i):
    return f"{name}:{i}\n".encode().ljust(BLOCK, b".")


def prepare(root):
    os.makedirs(os.path.join(root, "small"), exist_ok=True)
    for i in range(READ_FILES):
        with open(os.path.join(root, f"read-{i}"), "wb") as f:
            for _ in range(READ_MB):
                f.write(os.urandom(1 << 20))
            f.flush()
            os.fsync(f.fileno())
    for i in range(SMALL):
        with open(os.path.join(root, "small", f"{i:03}"), "wb") as f:
            f.write(os.urandom(2048))


class Load:
    def __init__(self, root, at, label):
        self.root, self.at, self.label = root, at, label
        self.until = at + AFTER
        self.log = []
        self.lock = threading.Lock()

    def timed(self, kind, fn):
        begin = time.time()
        err = ""
        try:
            fn()
        except OSError as e:
            err = e.strerror or str(e)
        with self.lock:
            self.log.append((kind, threading.current_thread().name, begin, time.time(), err))
        return not err

    def direct_read(self, fd, buf, size):
        os.preadv(fd, [buf], random.randrange(size // BLOCK) * BLOCK)

    def reader(self, i):
        path = os.path.join(self.root, f"read-{i}")
        fd = os.open(path, os.O_RDONLY | os.O_DIRECT)
        size = os.fstat(fd).st_size
        buf = mmap.mmap(-1, BLOCK)
        while time.time() < self.until:
            self.timed("read", lambda: self.direct_read(fd, buf, size))
            time.sleep(PAUSE)
        os.close(fd)

    def opener(self):
        def once():
            fd = os.open(os.path.join(self.root, "small", f"{random.randrange(SMALL):03}"), os.O_RDONLY)
            try:
                os.read(fd, 2048)
            finally:
                os.close(fd)

        while time.time() < self.until:
            self.timed("open", once)
            time.sleep(PAUSE)

    def appender(self, i):
        name = f"append-{self.label}-{i}"
        path = os.path.join(self.root, name)
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
        n = 0

        def once():
            os.write(fd, block(name, n))
            os.fsync(fd)

        failed = False
        while time.time() < self.until:
            if self.timed("append", once):
                n += 1
            else:
                failed = True
                break
        os.close(fd)

        def verify():
            with open(path, "rb") as f:
                data = f.read()
            # After a failed write what the file holds beyond the
            # acknowledged blocks is not known.
            if not failed and len(data) != n * BLOCK:
                raise OSError(0, f"{len(data)} bytes, {n} blocks acknowledged")
            for k in range(n):
                if data[k * BLOCK : (k + 1) * BLOCK] != block(name, k):
                    raise OSError(0, f"block {k} of {n} differs")

        self.timed("verify", verify)

    def creator(self):
        k = 0
        while time.time() < self.until:
            path = os.path.join(self.root, f"new-{self.label}-{k}")
            k += 1

            def create():
                fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
                try:
                    os.write(fd, b"x" * 1024)
                    os.fsync(fd)
                finally:
                    os.close(fd)

            if not self.timed("create", create):
                continue
            if self.timed("rename", lambda: os.rename(path, path + ".done")):
                self.timed("remove", lambda: os.unlink(path + ".done"))

    def probe(self):
        time.sleep(max(0, self.at + 0.3 - time.time()))
        path = os.path.join(self.root, f"probe-{self.label}")

        def create():
            fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o644)
            try:
                os.write(fd, b"x" * 1024)
                os.fsync(fd)
            finally:
                os.close(fd)

        self.timed("create", create)
        fd = os.open(os.path.join(self.root, "read-0"), os.O_RDONLY | os.O_DIRECT)
        buf = mmap.mmap(-1, BLOCK)
        self.timed("read", lambda: self.direct_read(fd, buf, READ_MB << 20))
        os.close(fd)
        self.timed("remove", lambda: os.unlink(path))

    def run(self, mode):
        threads = []

        def start(name, fn, *args):
            threads.append(threading.Thread(target=fn, args=args, name=name))

        if mode == "idle":
            start("probe", self.probe)
        else:
            for i in range(READ_FILES):
                start(f"reader-{i}", self.reader, i)
            start("opener", self.opener)
        if mode == "readwrite":
            for i in range(2):
                start(f"appender-{i}", self.appender, i)
            start("creator", self.creator)
        for t in threads:
            t.start()
        for t in threads:
            t.join()


def main():
    if sys.argv[1] == "prepare":
        prepare(sys.argv[2])
        return
    mode, root, at, label, out = sys.argv[1], sys.argv[2], float(sys.argv[3]), sys.argv[4], sys.argv[5]
    load = Load(root, at, label)
    load.run(mode)
    with open(out, "w") as f:
        for kind, thread, begin, end, err in sorted(load.log, key=lambda r: r[2]):
            f.write(f"{kind}\t{thread}\t{begin:.6f}\t{end:.6f}\t{err}\n")
    errors = [r for r in load.log if r[4]]
    print(f"{label}: {len(load.log)} operations, {len(errors)} failed")
    for r in errors[:5]:
        print(f"  {r[0]}: {r[4]}")


if __name__ == "__main__":
    main()
