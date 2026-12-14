import json
import tempfile
import threading
import time
import unittest
from http.client import HTTPConnection
from pathlib import Path

from managed import Catalog, Conflict, Handler, ThreadingHTTPServer


def publication(stamp, nodes=2, include_top=True):
    proxies = [{"name": f"Node {i}", "server": "vpn.example.org", "port": 443, "type": "socks5"}
               for i in range(nodes)]
    profiles = {"global": list(range(nodes)), "preferred": [0]}
    if include_top:
        profiles["top"] = list(reversed(range(nodes)))
    return json.dumps({"version": 2, "checked_at": stamp, "proxies": proxies, "profiles": profiles}).encode()


class PublisherTest(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.catalog = Catalog(self.root)
        self.stamp = int(time.time()) - 20

    def test_restart_replay_and_bad_generation(self):
        body = publication(self.stamp)
        self.catalog.publish(body, 0)
        first = self.catalog.view()
        self.catalog = Catalog(self.root)
        self.catalog.publish(body, 0)
        self.assertEqual(self.catalog.view(), first)
        with self.assertRaises(Conflict):
            self.catalog.publish(publication(self.stamp + 1), 0)
        invalid = json.loads(publication(self.stamp + 1))
        invalid["profiles"]["top"] = [0, 0]
        with self.assertRaises(ValueError):
            self.catalog.publish(json.dumps(invalid).encode(), 1)
        self.assertEqual(self.catalog.view(), first)

    def test_rotation_and_delete(self):
        self.catalog.publish(publication(self.stamp), 0)
        old = self.catalog.state["profiles"]["top"]["token"]
        self.catalog.modify("top", 1, False)
        new = self.catalog.state["profiles"]["top"]["token"]
        self.assertIsNone(self.catalog.download("top", old))
        self.assertEqual([p["name"] for p in self.catalog.download("top", new)["proxies"]], ["Node 1", "Node 0"])
        self.catalog.modify("top", 2, True)
        self.catalog.publish(publication(self.stamp + 1), 3)
        self.assertNotIn("top", self.catalog.state["profiles"])
        self.assertIsNone(self.catalog.download("top", new))

    def test_catalog_expiry_and_authoritative_empty(self):
        from unittest.mock import patch
        stamp = self.stamp
        data = json.loads(publication(stamp))
        data.update(engine="catalog", expires_at=[stamp + 30, stamp + 120])
        self.catalog.publish(json.dumps(data).encode(), 0)
        token = self.catalog.state["profiles"]["global"]["token"]
        with patch("managed.time.time", return_value=stamp + 31):
            self.assertEqual([p["name"] for p in self.catalog.download("global", token)["proxies"]], ["Node 1"])
            self.assertEqual(next(x["nodes"] for x in self.catalog.view()["profiles"] if x["id"] == "global"), 1)
            self.catalog = Catalog(self.root)
            self.assertEqual(len(self.catalog.download("global", token)["proxies"]), 1)
        empty = {"version": 2, "checked_at": stamp + 1, "engine": "catalog",
                 "proxies": [], "profiles": {"global": [], "preferred": []}, "expires_at": []}
        self.catalog.publish(json.dumps(empty).encode(), 1)
        self.assertEqual(self.catalog.download("global", token), {"proxies": []})
        invalid = dict(data, checked_at=stamp + 2, expires_at=[stamp + 1, stamp + 120])
        with self.assertRaises(ValueError):
            self.catalog.publish(json.dumps(invalid).encode(), 2)

    def test_http_contract(self):
        server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        server.admin, server.upload, server.catalog = b"admin-test", b"upload-test", self.catalog
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        conn = HTTPConnection(*server.server_address)
        self.addCleanup(conn.close)

        def request(method, path, body=None, token="", **headers):
            conn.request(method, path, body, {"Authorization": "Bearer " + token, **headers})
            reply = conn.getresponse()
            return reply.status, dict(reply.headers), reply.read()

        self.assertEqual(request("GET", "/manage/catalog")[0], 401)
        self.assertEqual(request("PUT", "/manage/publication", publication(self.stamp), "admin-test")[0], 401)
        self.assertEqual(request("PUT", "/manage/publication", publication(self.stamp),
                                 "upload-test", **{"If-Match": "0"})[0], 204)
        code, _, body = request("GET", "/manage/catalog", token="admin-test")
        self.assertEqual(code, 200)
        path = json.loads(body)["profiles"][0]["path"]
        code, headers, body = request("GET", path)
        self.assertEqual(code, 200)
        self.assertEqual(len(json.loads(body)["proxies"]), 2)
        self.assertEqual(request("HEAD", path)[2], b"")
        self.assertEqual(request("GET", path, **{"If-None-Match": headers["ETag"]})[0], 304)


if __name__ == "__main__":
    unittest.main()
