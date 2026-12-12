"""#135 #136 #137: the Loki request never follows a redirect (the token must not reach another host),
never runs past its total time budget however slowly the server sends, and leaves no worker thread or
socket behind once it gives up. Local servers only."""

import http.client
import os
import shutil
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))

import evidence  # noqa: E402

AUTH = "Basic dGVzdDp0b2tlbg=="


def fetch(request, budget, max_bytes=2_000_000):
    # Before #135/#136 the Loki call was a plain urlopen with a per-read timeout; use that path
    # when the dedicated transport does not exist yet, so the regression shows as a failed assertion.
    if hasattr(evidence, "loki_get"):
        return evidence.loki_get(request, budget=budget, max_bytes=max_bytes)
    with urllib.request.urlopen(request, timeout=budget) as response:
        return response.read()


def serve(handler_class):
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler_class)
    server.daemon_threads = True
    threading.Thread(target=server.serve_forever, daemon=True).start()
    return server, f"http://127.0.0.1:{server.server_address[1]}"


class Quiet(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass


class LokiTransportTest(unittest.TestCase):
    def start(self, handler_class):
        server, url = serve(handler_class)
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return url

    def test_135_a_redirect_is_not_followed_and_the_token_stays_put(self):
        seen = []

        class Target(Quiet):
            def do_GET(self):
                seen.append(self.headers.get("Authorization"))
                body = b'{"status":"success","data":{"result":[]}}'
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        target = self.start(Target)

        class Redirect(Quiet):
            def do_GET(self):
                self.send_response(302)
                self.send_header("Location", target + "/steal")
                self.send_header("Content-Length", "0")
                self.end_headers()

        origin = self.start(Redirect)
        request = urllib.request.Request(origin + "/loki/api/v1/query_range", headers={"Authorization": AUTH})
        try:
            fetch(request, budget=2.0)
            followed = True
        except urllib.error.HTTPError as error:
            followed = False
            self.assertEqual(error.code, 302)
        self.assertEqual(seen, [], "the redirect target must never be contacted with the Grafana token")
        self.assertFalse(followed)

    def test_136_a_slow_drip_response_stops_at_the_total_deadline(self):
        class Drip(Quiet):
            def do_GET(self):
                self.send_response(200)
                self.send_header("Content-Length", "40")
                self.end_headers()
                try:
                    for _ in range(40):
                        self.wfile.write(b" ")
                        self.wfile.flush()
                        time.sleep(0.1)
                except OSError:
                    pass

        url = self.start(Drip)
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            fetch(urllib.request.Request(url), budget=1.0)
        self.assertLess(time.monotonic() - started, 1.5)

    def test_136_slowly_dripped_status_line_and_headers_stop_at_the_total_deadline(self):
        class DripHeaders(Quiet):
            def do_GET(self):
                head = b"HTTP/1.1 200 OK\r\n" + b"".join(b"X-Pad-%d: y\r\n" % i for i in range(20)) + b"\r\n"
                try:
                    for byte in head:  # every read gets a byte well within any per-read timeout
                        self.wfile.write(bytes([byte]))
                        self.wfile.flush()
                        time.sleep(0.02)
                except OSError:
                    pass

        url = self.start(DripHeaders)
        started = time.monotonic()
        with self.assertRaises(TimeoutError):
            fetch(urllib.request.Request(url), budget=1.0)
        self.assertLess(time.monotonic() - started, 1.5)

    def test_137_a_timed_out_call_leaves_no_worker_thread_or_socket_behind(self):
        stop = threading.Event()
        self.addCleanup(stop.set)

        class DripForever(Quiet):
            def do_GET(self):
                try:  # one header byte every 50 ms: each read restarts any per-read timeout
                    self.wfile.write(b"HTTP/1.1 200 OK\r\nX-Pad: ")
                    while not stop.is_set():
                        self.wfile.write(b"y")
                        self.wfile.flush()
                        time.sleep(0.05)
                except OSError:
                    pass

        url = self.start(DripForever)
        fds = Path("/proc/self/fd")

        def open_fds():
            return len(os.listdir(fds)) if fds.is_dir() else 0

        def workers():
            return [t for t in threading.enumerate() if t.name == "loki-get" and t.is_alive() and t not in before]

        before = set(threading.enumerate())
        baseline_fds = open_fds()
        for _ in range(3):  # a reused Lambda container: no thread or socket may pile up across calls
            with self.assertRaises(TimeoutError):
                fetch(urllib.request.Request(url), budget=0.3)
        settle = time.monotonic() + 1.5
        while (workers() or open_fds() > baseline_fds) and time.monotonic() < settle:
            time.sleep(0.05)
        self.assertEqual(workers(), [], "the loki-get worker must exit soon after the deadline")
        self.assertLessEqual(open_fds(), baseline_fds, "the timed-out connection's socket must be closed")

    @unittest.skipUnless(shutil.which("openssl"), "needs openssl to make a throwaway certificate")
    def test_137_over_tls_dripped_headers_leave_no_worker_behind(self):
        # The production URL is https: the socket must be tracked through the HTTPS handler as well.
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        cert, key = Path(tmp.name, "cert.pem"), Path(tmp.name, "key.pem")
        subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "1", "-subj",
                        "/CN=127.0.0.1", "-addext", "subjectAltName=IP:127.0.0.1", "-keyout", str(key),
                        "-out", str(cert)], check=True, capture_output=True)
        server_tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        server_tls.load_cert_chain(cert, key)
        listener = server_tls.wrap_socket(socket.create_server(("127.0.0.1", 0)), server_side=True)
        self.addCleanup(listener.close)
        stop = threading.Event()
        self.addCleanup(stop.set)

        def drip():
            try:
                with listener.accept()[0] as conn:
                    conn.sendall(b"HTTP/1.1 200 OK\r\nX-Pad: ")
                    while not stop.is_set():
                        conn.sendall(b"y")
                        time.sleep(0.05)
            except OSError:
                pass

        threading.Thread(target=drip, daemon=True).start()
        client_tls = ssl.create_default_context(cafile=str(cert))
        before = set(threading.enumerate())
        url = f"https://127.0.0.1:{listener.getsockname()[1]}/loki/api/v1/query_range"
        with mock.patch.object(http.client, "_create_https_context", lambda *_: client_tls):
            with self.assertRaises(TimeoutError):
                evidence.loki_get(urllib.request.Request(url), budget=0.5)

        def workers():
            return [t for t in threading.enumerate() if t.name == "loki-get" and t.is_alive() and t not in before]

        settle = time.monotonic() + 1.5
        while workers() and time.monotonic() < settle:
            time.sleep(0.05)
        self.assertEqual(workers(), [], "the loki-get worker must exit soon after the deadline")

    def test_136_an_oversized_response_is_refused(self):
        class Big(Quiet):
            def do_GET(self):
                body = b"x" * 5000
                self.send_response(200)
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)

        url = self.start(Big)
        with self.assertRaises(evidence.LogsUnavailable):
            fetch(urllib.request.Request(url), budget=2.0, max_bytes=1000)


if __name__ == "__main__":
    unittest.main()
