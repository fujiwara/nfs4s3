"""The workload of the long-running test, run in the virtual machine by
linux-client-soak.sh.

Usage: linux-client-soak.py MOUNT SECONDS RESTART-SECONDS NFS-PORT HTTP-PORT

Several workers create, overwrite, truncate, rename, link, remove and read
files in directories of their own, and compare everything they read with
what they wrote. Meanwhile the server is killed and started again every
RESTART-SECONDS. At the end everything is compared once more, and again
after mounting anew, so that nothing comes from the cache of the client.

The server forgets its replies when it is killed. A client that did not get
the reply to a rename, a link or a remove sends the request again to the new
server, which finds the work done and answers with an error. The workers
accept that error, when the server was restarted during the call and the
directory is as the operation leaves it, and make the client forget what it
has cached, which is wrong after an error for something that happened.
"""

import collections
import os
import random
import subprocess
import sys
import threading
import time
import traceback
import urllib.request

mnt, seconds, restart_every, nfs_port, http_port = sys.argv[1], int(sys.argv[2]), int(sys.argv[3]), sys.argv[4], sys.argv[5]
deadline = time.time() + seconds
failures = []
counts = collections.Counter()
count_lock = threading.Lock()
restarts = 0  # counts the beginning and the end of every restart: odd during one


def repeated(op, error, done):
    """Runs op. If it fails with the error that a second execution gives, the
    server was restarted meanwhile and done() says the first one happened,
    that is no failure."""
    before = restarts
    try:
        op()
    except error:
        if restarts == before and before % 2 == 0:
            raise
        if not done():
            raise RuntimeError("an operation that was repeated after a restart failed, and it was not done before")
        count("repeated after a restart")
        # The client believes the error. After a rename that it takes for
        # failed, it goes on using what it had cached for the names: the
        # target still is the file that the rename replaced, for as long
        # as that file has another link. Make it look again.
        with open("/proc/sys/vm/drop_caches", "w") as f:
            f.write("2\n")


def count(what, n=1):
    with count_lock:
        counts[what] += n


class Worker(threading.Thread):
    def __init__(self, i):
        super().__init__()
        self.i = i
        self.dir = f"{mnt}/w{i}"
        os.mkdir(self.dir)
        self.rng = random.Random(i)
        self.files = {}  # name -> bytearray; hard links share one
        self.seq = 0
        self.journal = collections.deque(maxlen=60)  # the last operations, for a failure

    def note(self, *what):
        self.journal.append(f"{time.strftime('%H:%M:%S')} restarts={restarts} " + " ".join(str(w) for w in what))

    def path(self, name):
        return f"{self.dir}/{name}"

    def new_name(self):
        self.seq += 1
        return f"f{self.seq}"

    def run(self):
        try:
            while time.time() < deadline and not failures:
                self.step()
        except Exception:
            failures.append(f"worker {self.i}: {traceback.format_exc()}the last operations of worker {self.i}:\n  " + "\n  ".join(self.journal))

    def write(self, name, off, data, sync):
        content = self.files[name]
        with open(self.path(name), "r+b") as f:
            f.seek(off)
            f.write(data)
            if sync:
                f.flush()
                os.fsync(f.fileno())
        if off > len(content):
            content.extend(bytes(off - len(content)))
        content[off:off + len(data)] = data
        count("bytes written", len(data))

    def check(self, name):
        with open(self.path(name), "rb") as f:
            got = f.read()
        want = bytes(self.files[name])
        if got != want:
            where = next((i for i, (a, b) in enumerate(zip(got, want)) if a != b), min(len(got), len(want)))
            raise RuntimeError(f"{self.path(name)}: read {len(got)} bytes, want {len(want)}; they differ at {where}")
        count("bytes verified", len(got))

    def step(self):
        rng = self.rng
        names = sorted(self.files)
        op = rng.randrange(100)
        if not names or (op < 8 and len(names) < 12):
            name = self.new_name()
            data = rng.randbytes(rng.randrange(0, 200_000))
            self.note("create", name, len(data))
            with open(self.path(name), "xb") as f:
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
            os.truncate(self.path(name), size)
            if size <= len(content):
                content[size:] = b""
            else:
                content.extend(bytes(size - len(content)))
            count("truncate")
        elif op < 64:
            to = self.new_name()
            if len(names) > 1 and rng.randrange(2) == 0:
                to = rng.choice(names)
            if self.files.get(to) is not content:
                src, dst = self.path(name), self.path(to)
                self.note("rename", name, len(content), "to", to, len(self.files[to]) if to in self.files else "(new)")
                repeated(lambda: os.rename(src, dst), FileNotFoundError,
                         lambda: os.path.exists(dst) and not os.path.exists(src))
                self.files[to] = content
                self.files.pop(name)
                count("rename")
        elif op < 69:
            to = self.new_name()
            src, dst = self.path(name), self.path(to)
            self.note("link", name, len(content), "as", to)
            repeated(lambda: os.link(src, dst), FileExistsError, lambda: os.path.samefile(src, dst))
            self.files[to] = content
            count("link")
        elif op < 78:
            src = self.path(name)
            self.note("remove", name, len(content))
            repeated(lambda: os.unlink(src), FileNotFoundError, lambda: not os.path.exists(src))
            self.files.pop(name)
            count("remove")
        else:
            self.note("read", name, len(content))
            self.check(name)
            count("read")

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


def restarter():
    """Kills the server and starts it again, as a crash would."""
    while time.time() + restart_every < deadline and not failures:
        time.sleep(restart_every)
        global restarts
        restarts += 1
        try:
            urllib.request.urlopen(f"http://10.0.2.2:{http_port}/restart", timeout=300).read()
            restarts += 1
            count("server restarts")
            print(f"{int(deadline - time.time())}s left: the server was restarted; {dict(counts)}", flush=True)
        except Exception as e:
            failures.append(f"restart: {e!r}")


def verify_all(workers, when):
    for w in workers:
        try:
            w.verify()
        except Exception as e:
            failures.append(f"{when}: {e}")


def main():
    workers = [Worker(i) for i in range(4)]
    threads = workers + [threading.Thread(target=restarter)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    if not failures:
        verify_all(workers, "at the end")
    if not failures:
        os.sync()
        subprocess.run(["umount", mnt], check=True)
        subprocess.run(["mount", "-t", "nfs4", "-o", f"vers=4.1,port={nfs_port},hard,timeo=600", "10.0.2.2:/", mnt], check=True)
        verify_all(workers, "after mounting again")
    print(dict(counts))
    print(sum(len(w.files) for w in workers), "names at the end")
    for f in failures:
        print("FAILURE:", f)
    sys.exit(1 if failures else 0)


main()
