"""Deterministic subscription and proxy fixture; isolated WAN namespace only."""
import argparse
import base64
import http.server
import json
import selectors
import socket
import ssl
import threading
import time

IP = "198.51.100.1"


def run(nodes, cert, key):
    entries = []
    for i in range(nodes):
        kind = "good" if i % 20 == 0 else "poor" if i % 20 == 1 else "dead"
        entries.append("  - " + json.dumps(dict(
            name=f"fixture-{i}", type="http", server=IP, port=8888,
            username=f"{kind}-{i}", password="fixture")))
    # Small independently committed snapshots model many subscriptions.
    # Three preflight entries cover every ground-truth category.
    sources = {"/preflight": ("proxies:\n" + "\n".join(entries[:3]) + "\n").encode()}
    for lo in range(0, nodes, 100):
        sources[f"/sources/{lo // 100:04d}"] = (
            "proxies:\n" + "\n".join(entries[lo:lo+100]) + "\n").encode()
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(cert, key)

    class Target(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_):
            pass

        def do_GET(self):
            if self.path == "/204":
                self.send_response(204)
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            if self.path in sources:
                body = sources[self.path]
                print(f"SOURCE {self.path} {len(body)} bytes", flush=True)
            elif self.path == "/content":
                body = (b"router-fixture-content" if self.server.server_port == 8443
                        else b"wrong-fixture-content")
            elif self.path in ("/small", "/large"):
                body = b"x" * ((1 if self.path == "/small" else 2) << 20)
            else:
                self.send_error(404)
                return
            self.send_response(200)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    class Proxy(http.server.BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def log_message(self, *_):
            pass

        def do_CONNECT(self):
            # No arbitrary destination or Internet access, even if the
            # production engine attempts an egress-geography lookup.
            try:
                auth = self.headers.get("Proxy-Authorization", "")
                user, password = base64.b64decode(auth.split(" ", 1)[1]).decode().split(":", 1)
            except (ValueError, IndexError, UnicodeError):
                self.send_error(407)
                return
            if (password != "fixture" or self.path != f"{IP}:8443" or
                    not user.startswith(("good-", "poor-"))):
                time.sleep(0.015)
                self.send_error(407)
                return
            port = 8443 if user.startswith("good-") else 8444
            with socket.create_connection((IP, port), timeout=10) as upstream:
                self.send_response(200, "Connection established")
                self.end_headers()
                self.wfile.flush()
                self.close_connection = True
                # TLS is end-to-end through the tunnel. Both controlled
                # endpoints have the same certificate, different content.
                with selectors.DefaultSelector() as sel:
                    sel.register(self.connection, selectors.EVENT_READ, upstream)
                    sel.register(upstream, selectors.EVENT_READ, self.connection)
                    self.connection.settimeout(15)
                    upstream.settimeout(15)
                    while True:
                        ready = sel.select(timeout=15)
                        if not ready:
                            return
                        for event, _ in ready:
                            try:
                                data = event.fileobj.recv(65536)
                                if not data:
                                    return
                                event.data.sendall(data)
                            except OSError:
                                return

    class FixtureServer(http.server.ThreadingHTTPServer):
        request_queue_size = 64
        daemon_threads = True

    for port in (8443, 8444):
        server = FixtureServer((IP, port), Target)
        server.socket = tls.wrap_socket(server.socket, server_side=True)
        threading.Thread(target=server.serve_forever, daemon=True).start()
    print("FIXTURE_READY", flush=True)
    FixtureServer((IP, 8888), Proxy).serve_forever()


if __name__ == "__main__":
    p = argparse.ArgumentParser()
    p.add_argument("--nodes", type=int, required=True)
    p.add_argument("--cert", required=True)
    p.add_argument("--key", required=True)
    args = p.parse_args()
    run(args.nodes, args.cert, args.key)
