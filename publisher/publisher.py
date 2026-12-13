#!/usr/bin/env python3
import base64
import hmac
import json
import logging
import os
import re
import shutil
import tempfile
import threading
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.request import Request, urlopen

import yaml

ROOT = Path(os.environ.get("STATE_DIRECTORY", "/var/lib/subs-check-publisher"))
SUBSTORE = "http://127.0.0.1:18343"
MAX_INPUT = 16 * 1024 * 1024
UPLOAD_PATH = "/aggregate/upload/publication.yaml"
DOWNLOAD_PATH = re.compile(r"/aggregate/([0-9a-f]{64})/(global|preferred)(\.yaml)?")
LOCK = threading.Lock()


def read_manifest(body):
    # Router emits plain YAML. Reject references before constructing Python objects.
    try:
        text = body.decode("utf-8")
        for event in yaml.parse(text, Loader=yaml.SafeLoader):
            if getattr(event, "anchor", None) is not None or getattr(event, "tag", None):
                raise ValueError("YAML aliases and explicit tags are forbidden")
        document = yaml.safe_load(text)
        if not isinstance(document, dict) or document.get("version") != 1:
            raise ValueError("invalid publication version")
        stamp = document["checked-at"]
        if isinstance(stamp, str):
            stamp = datetime.fromisoformat(stamp.replace("Z", "+00:00"))
        if not isinstance(stamp, datetime) or stamp.utcoffset() is None:
            raise ValueError("invalid timestamp")
        if (stamp - datetime.now(timezone.utc)).total_seconds() > 600:
            raise ValueError("timestamp in the future")
        proxies = document["proxies"]
        selected = document["preferred"]
        if not isinstance(proxies, list) or not all(
            isinstance(node, dict) and isinstance(node.get("type"), str)
            and isinstance(node.get("name"), str) for node in proxies
        ):
            raise ValueError("invalid proxies")
        if not isinstance(selected, list) or not all(
            type(index) is int and 0 <= index < len(proxies) for index in selected
        ) or len(set(selected)) != len(selected):
            raise ValueError("invalid preferred indexes")
        return stamp, proxies, [proxies[index] for index in selected]
    except (KeyError, TypeError, UnicodeError, yaml.YAMLError, RecursionError) as exc:
        raise ValueError("invalid publication") from exc


def substore_request(path, method="GET", payload=None):
    request = Request(SUBSTORE + path, data=payload, method=method)
    if payload is not None:
        request.add_header("Content-Type", "application/json")
    with urlopen(request, timeout=45) as response:
        output = response.read(MAX_INPUT + 1)
    if len(output) > MAX_INPUT:
        raise RuntimeError("Sub-Store response too large")
    return output


def convert(name, source):
    payload = json.dumps({"name": name, "source": "local", "content": source}).encode()
    if json.loads(substore_request("/api/subs", "POST", payload)).get("status") != "success":
        raise RuntimeError("Sub-Store did not create the conversion input")
    try:
        output = substore_request("/download/" + name + "?target=URI").decode("utf-8")
        links = [line for line in output.splitlines()
                 if re.match(r"^[a-zA-Z][a-zA-Z0-9+.-]*://", line)]
        return base64.b64encode("\n".join(links).encode()), len(links)
    finally:
        try:
            substore_request("/api/sub/" + name, "DELETE")
        except OSError:
            logging.warning("could not clean up a temporary Sub-Store conversion input")


def publish(body):
    stamp, global_nodes, preferred = read_manifest(body)
    if not LOCK.acquire(blocking=False):
        return 503
    try:
        current = ROOT / "current"
        old = current.resolve() if current.is_symlink() else None
        if old:
            previous = datetime.fromisoformat((old / "checked-at").read_text())
            if stamp < previous:
                return 409
            if stamp == previous:
                return 204 if body == (old / "publication.yaml").read_bytes() else 409
        stage = Path(tempfile.mkdtemp(prefix="generation-", dir=ROOT))
        link = ROOT / "next"
        try:
            (stage / "checked-at").write_text(stamp.isoformat())
            (stage / "publication.yaml").write_bytes(body)
            for label, nodes in (("global", global_nodes), ("preferred", preferred)):
                source = yaml.safe_dump({"proxies": nodes}, allow_unicode=True)
                (stage / (label + ".yaml")).write_text(source, encoding="utf-8")
                encoded, exported = convert(stage.name + "-" + label, source) if nodes else (b"", 0)
                if exported != len(nodes):
                    logging.warning("%s export has %d of %d nodes", label, exported, len(nodes))
                (stage / label).write_bytes(encoded)
            for file in stage.iterdir():
                with file.open("rb") as handle:
                    os.fsync(handle.fileno())
            fd = os.open(stage, os.O_RDONLY | os.O_DIRECTORY)
            try:
                os.fsync(fd)
            finally:
                os.close(fd)
            link.unlink(missing_ok=True)
            link.symlink_to(stage.name, target_is_directory=True)
            os.replace(link, current)
        except Exception:
            link.unlink(missing_ok=True)
            shutil.rmtree(stage)
            raise
        fd = os.open(ROOT, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(fd)
        finally:
            os.close(fd)
        for generation in ROOT.glob("generation-*"):
            if generation not in (stage, old):
                shutil.rmtree(generation)
        logging.info("published %d Global and %d Preferred nodes", len(global_nodes), len(preferred))
        return 204
    finally:
        LOCK.release()


class Publisher(BaseHTTPRequestHandler):
    def setup(self):
        super().setup()
        self.connection.settimeout(15)

    def log_message(self, *_args):
        # Paths may contain read tokens, and the client controls request headers.
        pass

    def reply(self, status, body=b"", kind="text/plain; charset=utf-8", headers=()):
        self.send_response(status)
        self.send_header("Cache-Control", "private, no-store")
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        for name, value in headers:
            self.send_header(name, value)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def do_PUT(self):
        if self.path != UPLOAD_PATH:
            return self.reply(404)
        auth = self.headers.get("Authorization", "").encode("utf-8")
        if not hmac.compare_digest(auth, self.server.upload_auth):
            return self.reply(401, headers=(("WWW-Authenticate", 'Basic realm="subs-check"'),))
        length = self.headers.get("Content-Length", "")
        if self.headers.get("Transfer-Encoding") or not re.fullmatch(r"[0-9]{1,9}", length):
            return self.reply(411)
        size = int(length)
        if not 0 < size <= MAX_INPUT:
            return self.reply(413)
        body = self.rfile.read(size)
        if len(body) != size:
            return self.reply(400)
        try:
            status = publish(body)
        except ValueError:
            return self.reply(400)
        except (OSError, RuntimeError):
            logging.error("publication failed")
            return self.reply(502)
        return self.reply(status)

    def do_GET(self):
        match = DOWNLOAD_PATH.fullmatch(self.path)
        if not match or not hmac.compare_digest(match[1], self.server.read_token):
            return self.reply(404)
        label = match[2] + (match[3] or "")
        try:
            generation = (ROOT / "current").resolve(strict=True)
            stamp = (generation / "checked-at").read_text()
            body = (generation / label).read_bytes()
        except FileNotFoundError:
            return self.reply(404)
        headers = [("X-Subs-Check-Checked-At", stamp)]
        if match[3] is None:
            headers.append(("profile-update-interval", "1"))
        return self.reply(200, body, headers=headers)

    do_HEAD = do_GET


def main():
    logging.basicConfig(level=logging.INFO, format="%(levelname)s %(message)s")
    credentials = Path(os.environ["CREDENTIALS_DIRECTORY"])
    server = ThreadingHTTPServer(("127.0.0.1", 18341), Publisher)
    upload_password = (credentials / "upload").read_bytes().strip()
    server.upload_auth = b"Basic " + base64.b64encode(b"subscheck:" + upload_password)
    server.read_token = (credentials / "read").read_text().strip()
    if not re.fullmatch(r"[0-9a-f]{64}", server.read_token) or len(upload_password) != 64:
        raise RuntimeError("invalid credentials")
    server.serve_forever()


if __name__ == "__main__":
    main()
