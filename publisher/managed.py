#!/usr/bin/env python3
import hashlib
import hmac
import json
import os
import re
import secrets
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path


LIMIT = 32 << 20
PROFILE = re.compile(r"[a-z0-9][a-z0-9_-]{0,39}")
TOKEN = re.compile(r"[a-f0-9]{64}")


class Conflict(ValueError):
    pass


class Catalog:
    def __init__(self, directory):
        self.directory = directory
        self.path = directory / "catalog.json"
        self.lock = threading.Lock()
        self.state = {"revision": 0, "checked_at": 0, "digest": "", "profiles": {}}
        if self.path.exists():
            self.state = json.loads(self.path.read_bytes())

    def save(self, state):
        stage = tempfile.NamedTemporaryFile(dir=self.directory, delete=False)
        try:
            with stage:
                stage.write(json.dumps(state, separators=(",", ":"), ensure_ascii=False).encode())
                stage.flush()
                os.fsync(stage.fileno())
            os.replace(stage.name, self.path)
            self.state = state
            if hasattr(os, "O_DIRECTORY"):
                fd = os.open(self.directory, os.O_RDONLY | os.O_DIRECTORY)
                try:
                    os.fsync(fd)
                finally:
                    os.close(fd)
        finally:
            Path(stage.name).unlink(missing_ok=True)

    @staticmethod
    def fresh_indexes(state, indexes, now):
        expiry = state.get("expires_at")
        if expiry is None:
            return indexes  # Backward compatible legacy generations.
        return [i for i in indexes if expiry[i] > now]

    def view(self):
        state = self.state
        now = int(time.time())
        return {"revision": state["revision"], "checked_at": state["checked_at"], "catalog_expiry": True, "profiles": [
            {"id": name, "nodes": len(self.fresh_indexes(state, item["indexes"], now)), "path": f'/subscriptions/{item["token"]}/{name}.yaml'}
            for name, item in sorted(state["profiles"].items())
        ]}

    def publish(self, body, revision):
        digest = hashlib.sha256(body).hexdigest()
        with self.lock:
            old = self.state
            if old["digest"] == digest:
                return
            if revision != old["revision"]:
                raise Conflict()
            data = json.loads(body)
            if not isinstance(data, dict) or data.get("version") != 2:
                raise ValueError()
            stamp, nodes, profiles = data["checked_at"], data["proxies"], data["profiles"]
            now = int(time.time())
            if type(stamp) is not int or not now - 86400 <= stamp <= now + 60 or stamp <= old["checked_at"]:
                raise Conflict()
            continuous = data.get("engine") == "catalog"
            if not isinstance(nodes, list) or len(nodes) > 100000 or (not nodes and not continuous):
                raise ValueError()
            expiry = data.get("expires_at")
            if continuous:
                # The authenticated continuous engine may retire confirmed
                # failures or expired nodes, including a fully empty pool.
                # Expiry is tied to the observation, never to request time.
                if (not isinstance(expiry, list) or len(expiry) != len(nodes)
                        or not all(type(x) is int and stamp < x <= stamp + 86400 for x in expiry)):
                    raise ValueError()
            elif expiry is not None or data.get("engine") is not None:
                raise ValueError()
            elif len(nodes) * 2 < len(old.get("proxies", [])):
                raise Conflict()
            names = set()
            for node in nodes:
                if (not isinstance(node, dict) or not all(isinstance(node.get(key), str) and node[key]
                                                         for key in ("name", "type", "server"))
                        or node["name"] in names):
                    raise ValueError()
                port = node.get("port")
                if isinstance(port, str) and re.fullmatch(r"[0-9]{1,5}", port):
                    port = int(port)
                if type(port) is not int or not 0 < port <= 65535:
                    raise ValueError()
                node["port"] = port
                names.add(node["name"])
            if not isinstance(profiles, dict) or not 2 <= len(profiles) <= 34:
                raise ValueError()
            if profiles.get("global") != list(range(len(nodes))) or "preferred" not in profiles:
                raise ValueError()
            current = {}
            deleted = old.get("deleted", {})
            for name, indexes in profiles.items():
                if (not PROFILE.fullmatch(name) or not isinstance(indexes, list) or len(indexes) > len(nodes)
                        or not all(type(i) is int and 0 <= i < len(nodes) for i in indexes)
                        or len(indexes) != len(set(indexes))):
                    raise ValueError()
                if name in deleted:
                    continue
                existing = old["profiles"].get(name)
                if not continuous and not indexes and existing and existing["indexes"]:
                    raise ValueError()
                current[name] = {"token": existing["token"] if existing else secrets.token_hex(32),
                                 "indexes": indexes}
            state = {"revision": revision + 1, "checked_at": stamp, "digest": digest,
                     "proxies": nodes, "profiles": current,
                     "deleted": {name: deleted[name] for name in deleted if name in profiles or stamp <= deleted[name]}}
            if continuous:
                state["expires_at"] = expiry
            self.save(state)

    def modify(self, name, revision, remove):
        with self.lock:
            old = self.state
            if revision != old["revision"] or name not in old["profiles"]:
                raise Conflict()
            profiles = old["profiles"].copy()
            deleted = old.get("deleted", {}).copy()
            if remove:
                if name in ("global", "preferred"):
                    raise ValueError()
                del profiles[name]
                deleted[name] = int(time.time())
            else:
                profiles[name] = {**profiles[name], "token": secrets.token_hex(32)}
            self.save({**old, "revision": revision + 1, "profiles": profiles, "deleted": deleted})

    def download(self, name, token):
        state = self.state
        profile = state["profiles"].get(name)
        if profile and hmac.compare_digest(token, profile["token"]):
            return {"proxies": [state["proxies"][i] for i in self.fresh_indexes(state, profile["indexes"], int(time.time()))]}
        return None


class Handler(BaseHTTPRequestHandler):
    def setup(self):
        super().setup()
        self.connection.settimeout(20)

    def log_message(self, *_args):
        pass

    def reply(self, status, data=None, etag=""):
        body = b"" if data is None else json.dumps(data, ensure_ascii=False).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.send_header("Cache-Control", "private, no-cache" if etag else "no-store")
        self.send_header("Content-Length", str(len(body)))
        if etag:
            self.send_header("ETag", etag)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def authorized(self, token):
        header = self.headers.get("Authorization", "").encode("utf-8")
        return hmac.compare_digest(header, b"Bearer " + token)

    def do_GET(self):
        if self.path == "/health":
            return self.reply(200, {"status": "ready", "installation": os.environ.get("PUBLISH_INSTALLATION_ID", "")})
        if self.path == "/manage/catalog":
            if not self.authorized(self.server.admin):
                return self.reply(401)
            return self.reply(200, self.server.catalog.view())
        match = re.fullmatch(r"/subscriptions/([a-f0-9]{64})/([a-z0-9_-]{1,40})\.yaml", self.path)
        if match:
            result = self.server.catalog.download(match[2], match[1])
            if result is not None:
                etag = '"' + hashlib.sha256(json.dumps(result).encode()).hexdigest() + '"'
                if self.headers.get("If-None-Match") == etag:
                    return self.reply(304, etag=etag)
                return self.reply(200, result, etag)
        self.reply(404)

    do_HEAD = do_GET

    def do_PUT(self):
        if self.path != "/manage/publication":
            return self.reply(404)
        if not self.authorized(self.server.upload):
            return self.reply(401)
        length = self.headers.get("Content-Length", "")
        if self.headers.get("Transfer-Encoding") or not re.fullmatch(r"[0-9]{1,9}", length):
            return self.reply(411)
        size = int(length)
        if not 0 < size <= LIMIT:
            return self.reply(413)
        try:
            body = self.rfile.read(size)
            if len(body) != size:
                return self.reply(400)
            self.server.catalog.publish(body, int(self.headers["If-Match"]))
        except Conflict:
            return self.reply(409)
        except (TypeError, KeyError, ValueError, RecursionError):
            return self.reply(422)
        except OSError:
            return self.reply(503)
        self.reply(204)

    def modify(self, remove):
        match = re.fullmatch(r"/manage/profile/([a-z0-9_-]{1,40})", self.path)
        if not match:
            return self.reply(404)
        if not self.authorized(self.server.admin):
            return self.reply(401)
        try:
            self.server.catalog.modify(match[1], int(self.headers["If-Match"]), remove)
        except Conflict:
            return self.reply(409)
        except (TypeError, ValueError):
            return self.reply(422)
        except OSError:
            return self.reply(503)
        self.reply(204)

    def do_DELETE(self):
        self.modify(True)

    def do_POST(self):
        self.modify(False)


def main():
    directory = Path(os.environ.get("PUBLISH_STATE", "/state"))
    credentials = Path(os.environ.get("PUBLISH_CREDENTIALS", "/credentials"))
    server = ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PUBLISH_PORT", "8080"))), Handler)
    server.admin = (credentials / "admin").read_bytes().strip()
    server.upload = (credentials / "upload").read_bytes().strip()
    if not all(TOKEN.fullmatch(value.decode()) for value in (server.admin, server.upload)):
        raise RuntimeError("invalid publisher credentials")
    server.catalog = Catalog(directory)
    server.serve_forever()


if __name__ == "__main__":
    main()
