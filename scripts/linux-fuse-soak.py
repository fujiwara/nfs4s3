"""The workload of the long-running test of a FUSE mount, run in the virtual
machine by linux-fuse-soak.sh.

Usage: linux-fuse-soak.py MOUNT SECONDS CRASH-SECONDS SERVER-PID META-DIR LOG SERVER ARGS...

Several workers create, overwrite, truncate, rename, link, remove and read
files in directories of their own, and compare everything they read with
what they wrote. Every CRASH-SECONDS the server is killed while they work,
as a crash would, and SERVER ARGS... starts it again; every second time
without what it kept on its disk (META-DIR), as on another host.

A FUSE mount does not outlive its server: the workers get an error for what
they were doing, and stop. On the new mount everything that had completed
before must be there: a change of a name when the call returned, what was
written when the file was closed. Of what a worker was doing when the server
was killed, either all, nothing, or of a write a part may be there. Then the
workers go on.

At the end everything is compared once more, and again after the server was
stopped and started, so that nothing comes from the cache of the kernel.
"""

import collections
import os
import random
import shutil
import signal
import subprocess
import sys
import threading
import time
import traceback

mnt, seconds, crash_every, first_pid, meta_dir, log = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), int(sys.argv[4]), sys.argv[5], sys.argv[6]
server_command = sys.argv[7:]
deadline = time.time() + seconds
failures = []
counts = collections.Counter()
count_lock = threading.Lock()
crashing = threading.Event()  # set before the server is killed, until the workers have stopped
stopping = threading.Event()  # the time is over


def count(what, n=1):
    with count_lock:
        counts[what] += n


def mixed(got, old, new):
    """Whether got is what a write that changes old into new can leave when
    it is cut off: every byte that of old or that of new, a hole where one
    of them ends."""
    lo, hi = sorted((len(old), len(new)))
    if not lo <= len(got) <= hi:
        return False
    if got == new or got == old:
        return True
    old, new = old.ljust(len(got), b"\0"), new.ljust(len(got), b"\0")
    return all(g == o or g == n for g, o, n in zip(got, old, new))


class Worker:
    def __init__(self, i):
        self.i = i
        self.dir = f"{mnt}/w{i}"
        os.mkdir(self.dir)
        self.rng = random.Random(i)
        self.files = {}  # name -> bytearray; hard links share one
        self.seq = 0
        self.journal = collections.deque(maxlen=60)  # the last operations, for a failure
        # What was under way when the server was killed: settle() looks
        # which way it went. None when the last operation completed.
        self.pending = None

    def note(self, *what):
        self.journal.append(f"{time.strftime('%H:%M:%S')} " + " ".join(str(w) for w in what))

    def fail(self, what):
        failures.append(f"worker {self.i}: {what}\nthe last operations of worker {self.i}:\n  " + "\n  ".join(self.journal))

    def path(self, name):
        return f"{self.dir}/{name}"

    def new_name(self):
        self.seq += 1
        return f"f{self.seq}"

    def run(self):
        """Works until the time is over or the server is killed."""
        try:
            while not stopping.is_set() and not crashing.is_set() and not failures:
                self.step()
                self.pending = None
        except OSError:
            # The server was killed: what was under way stays pending.
            if not crashing.is_set():
                self.fail(traceback.format_exc())
        except Exception:
            self.fail(traceback.format_exc())

    def read(self, name):
        with open(self.path(name), "rb") as f:
            return f.read()

    def check(self, name):
        got, want = self.read(name), bytes(self.files[name])
        if got != want:
            where = next((i for i, (a, b) in enumerate(zip(got, want)) if a != b), min(len(got), len(want)))
            raise RuntimeError(f"{self.path(name)}: read {len(got)} bytes, want {len(want)}; they differ at {where}")
        count("bytes verified", len(got))

    def write(self, name, off, data, sync):
        content = self.files[name]
        new = bytearray(content)
        if off > len(new):
            new.extend(bytes(off - len(new)))
        new[off:off + len(data)] = data
        self.pending = ("content", name, bytes(content), bytes(new))
        with open(self.path(name), "r+b", buffering=0) as f:
            f.seek(off)
            f.write(data)
            if sync:
                os.fsync(f.fileno())
        content[:] = new
        count("bytes written", len(data))

    def step(self):
        rng = self.rng
        names = sorted(self.files)
        op = rng.randrange(100)
        if not names or (op < 8 and len(names) < 12):
            name = self.new_name()
            data = rng.randbytes(rng.randrange(0, 200_000))
            self.note("create", name, len(data))
            self.pending = ("create", name, data)
            with open(self.path(name), "xb", buffering=0) as f:
                f.write(data)
            self.files[name] = bytearray(data)
            count("create")
            count("bytes written", len(data))
            return
        name = rng.choice(names)
        content = self.files[name]
        if op < 40:
            # Overwrite somewhere, or past the end, which leaves a hole.
            off = rng.randrange(0, len(content) + 50_000)
            data, sync = rng.randbytes(rng.randrange(1, 100_000)), rng.randrange(4) == 0
            self.note("write", name, "at", off, "bytes", len(data), "size before", len(content), "sync" if sync else "")
            self.write(name, off, data, sync)
            count("overwrite")
        elif op < 48:
            # A large write, of a few megabytes.
            if len(content) < 1_000_000:
                self.note("append large to", name, "size before", len(content))
                self.write(name, len(content), rng.randbytes(rng.randrange(1_000_000, 3_000_000)), False)
                count("append large")
        elif op < 56:
            size = rng.randrange(0, len(content) + 20_000)
            self.note("truncate", name, "from", len(content), "to", size)
            new = bytes(content[:size]).ljust(size, b"\0")
            self.pending = ("content", name, bytes(content), new)
            os.truncate(self.path(name), size)
            content[:] = new
            count("truncate")
        elif op < 64:
            to = self.new_name()
            if len(names) > 1 and rng.randrange(2) == 0:
                to = rng.choice(names)
            if self.files.get(to) is not content:
                self.note("rename", name, len(content), "to", to, len(self.files[to]) if to in self.files else "(new)")
                self.pending = ("rename", name, to)
                os.rename(self.path(name), self.path(to))
                self.files[to] = self.files.pop(name)
                count("rename")
        elif op < 69:
            to = self.new_name()
            self.note("link", name, len(content), "as", to)
            self.pending = ("link", name, to)
            os.link(self.path(name), self.path(to))
            self.files[to] = content
            count("link")
        elif op < 78:
            self.note("remove", name, len(content))
            self.pending = ("remove", name)
            os.unlink(self.path(name))
            self.files.pop(name)
            count("remove")
        else:
            self.note("read", name, len(content))
            self.check(name)
            count("read")

    def settle(self):
        """Looks on the new mount which way the operation went that was
        under way when the server was killed."""
        pending, self.pending = self.pending, None
        if pending is None:
            return
        kind, name = pending[0], pending[1]
        self.note("settle", *[p if isinstance(p, str) else len(p) for p in pending])
        if kind == "content":
            got, old, new = self.read(name), pending[2], pending[3]
            if not mixed(got, old, new):
                raise RuntimeError(f"{self.path(name)} has {len(got)} bytes that are neither the {len(old)} of before the change that the crash cut off nor the {len(new)} of after it")
            self.files[name][:] = got
            count("cut off: " + ("done" if got == new else "not done" if got == old else "in part"))
        elif kind == "create":
            if os.path.exists(self.path(name)):
                got = self.read(name)
                if not mixed(got, b"", pending[2]):
                    raise RuntimeError(f"{self.path(name)} has {len(got)} bytes that are not of the {len(pending[2])} it was created with")
                self.files[name] = bytearray(got)
            count("cut off: create")
        elif kind == "rename":
            if not os.path.exists(self.path(name)):
                self.files[pending[2]] = self.files.pop(name)
            count("cut off: rename")
        elif kind == "link":
            if os.path.exists(self.path(pending[2])):
                self.files[pending[2]] = self.files[name]
            count("cut off: link")
        elif kind == "remove":
            if not os.path.exists(self.path(name)):
                self.files.pop(name)
            count("cut off: remove")

    def verify(self):
        got = sorted(os.listdir(self.dir))
        if got != sorted(self.files):
            raise RuntimeError(f"{self.dir} holds {got}, want {sorted(self.files)}")
        links = collections.Counter(id(c) for c in self.files.values())
        for name, content in self.files.items():
            self.check(name)
            nlink = os.stat(self.path(name)).st_nlink
            if nlink != links[id(content)]:
                raise RuntimeError(f"{self.path(name)}: link count {nlink}, want {links[id(content)]}")


class Server:
    """The server of the mount: at first the one that the script started."""

    def __init__(self, pid):
        self.pid, self.process = pid, None

    def mounted(self):
        with open("/proc/mounts") as f:
            return any(line.split()[1] == mnt and line.split()[2].startswith("fuse") for line in f)

    def gone(self):
        if self.process is not None:
            return self.process.poll() is not None
        try:
            # Not a child of this process: it stays, dead, until the
            # script asks for it.
            with open(f"/proc/{self.pid}/stat") as f:
                return f.read().rsplit(")", 1)[1].split()[0] == "Z"
        except FileNotFoundError:
            return True

    def wait(self, what, done):
        for _ in range(3000):
            if done():
                return
            time.sleep(0.1)
        raise RuntimeError(f"waited five minutes for {what}")

    def kill(self):
        os.kill(self.pid, signal.SIGKILL)
        self.wait("the server to die", self.gone)

    def stop(self):
        """Stops the server as an operator does; it takes its mount away."""
        os.kill(self.pid, signal.SIGTERM)
        self.wait("the server to stop", self.gone)
        if self.process is not None and self.process.returncode != 0:
            raise RuntimeError(f"the server ended with {self.process.returncode}")
        self.wait("the mount to go", lambda: not self.mounted())

    def start(self, why):
        with open(log, "ab") as f:
            f.write(f"--- {why} ---\n".encode())
            f.flush()
            self.process = subprocess.Popen(server_command, stdout=f, stderr=subprocess.STDOUT)
        self.pid = self.process.pid
        self.wait("the mount", lambda: self.mounted() or self.gone())
        if not self.mounted():
            raise RuntimeError("the server ended instead of mounting")


def work(workers, server, crash):
    """Lets the workers work for CRASH-SECONDS or until the time is over.
    With crash the server is killed under them, and started again."""
    threads = [threading.Thread(target=w.run) for w in workers]
    for t in threads:
        t.start()
    wait = min(crash_every, deadline - time.time())
    if not crash:
        wait = deadline - time.time()
    end = time.time() + max(wait, 0)
    while time.time() < end and not failures:
        time.sleep(0.2)
    if crash:
        crashing.set()
        server.kill()
    else:
        stopping.set()
    for t in threads:
        t.join()
    if not crash or failures:
        return
    subprocess.run(["fusermount3", "-u", "-z", mnt], check=True)
    lost = counts["server kills"] % 2 == 1
    if lost:
        shutil.rmtree(meta_dir)
        count("server kills with the disk lost")
    count("server kills")
    server.start("the server was killed and starts again" + (" without its disk" if lost else ""))
    crashing.clear()
    for w in workers:
        try:
            w.settle()
            w.verify()
        except Exception as e:
            w.fail(f"after a kill: {e}")
    print(f"{int(deadline - time.time())}s left: the server was killed; {dict(counts)}", flush=True)


def verify_all(workers, when):
    for w in workers:
        try:
            w.verify()
        except Exception as e:
            w.fail(f"{when}: {e}")


def main():
    server = Server(first_pid)
    workers = [Worker(i) for i in range(4)]
    try:
        while not failures and time.time() + crash_every < deadline:
            work(workers, server, True)
        if not failures:
            work(workers, server, False)
        if not failures:
            verify_all(workers, "at the end")
        if not failures:
            server.stop()
            server.start("the server was stopped and starts again")
            verify_all(workers, "after mounting again")
        if not failures:
            server.stop()
    except Exception:
        failures.append(traceback.format_exc())
    print(dict(counts))
    print(sum(len(w.files) for w in workers), "names at the end")
    for f in failures:
        print("FAILURE:", f)
    if not failures and counts["server kills"] == 0:
        print("FAILURE: the server was never killed")
        sys.exit(1)
    sys.exit(1 if failures else 0)


main()
