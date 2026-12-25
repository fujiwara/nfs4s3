"""The HTTP server of linux-client-test.sh: serves the cloud-init seed to the
virtual machine, and lets the guest ask for a restart of the NFS server.

Usage: test-httpd.py PORT SEED-DIRECTORY WORK-DIRECTORY

GET /restart creates WORK-DIRECTORY/restart-request and answers when
WORK-DIRECTORY/restart-done appears; see serve_restarts in
lib-test-server.sh. GET /restart?args=... puts the value into the file: more
arguments of serve for the server that starts.
"""

import functools
import http.server
import os
import sys
import time
import urllib.parse


class Handler(http.server.SimpleHTTPRequestHandler):
    work = None

    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        if url.path != "/restart":
            return super().do_GET()
        args = urllib.parse.parse_qs(url.query).get("args", [""])[0]
        done = os.path.join(self.work, "restart-done")
        if os.path.exists(done):
            os.remove(done)
        # The file appears with what it holds.
        request = os.path.join(self.work, "restart-request")
        with open(request + ".tmp", "w") as f:
            f.write(args + "\n")
        os.replace(request + ".tmp", request)
        deadline = time.time() + 120
        while not os.path.exists(done) and time.time() < deadline:
            time.sleep(0.1)
        ok = os.path.exists(done)
        if ok:
            os.remove(done)
        self.send_response(200 if ok else 500)
        self.send_header("Content-Length", "0")
        self.end_headers()


def main():
    port, seed, work = int(sys.argv[1]), sys.argv[2], sys.argv[3]
    Handler.work = work
    handler = functools.partial(Handler, directory=seed)
    http.server.ThreadingHTTPServer(("127.0.0.1", port), handler).serve_forever()


main()
