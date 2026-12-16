import pathlib
import subprocess
import tempfile
import unittest

HELPER = pathlib.Path(__file__).resolve().parents[2] / "packaging/openwrt/proxy-lab-resources"


class TestResourceSizing(unittest.TestCase):
    def calculate(self, total, available, mem="auto", cpu="auto", initial="auto", cores="1"):
        with tempfile.TemporaryDirectory() as tmp:
            info = pathlib.Path(tmp) / "meminfo"
            info.write_text(f"MemTotal: {total * 1024} kB\nMemAvailable: {available * 1024} kB\n")
            return subprocess.run(
                ["sh", str(HELPER), mem, cpu, initial, str(info), cores],
                capture_output=True,
                text=True,
            )

    def test_different_devices(self):
        # total, available, expected mem ceiling (with 48 MiB reserve on ≤256,
        # 96 MiB auto cap on ≤256, half-of-total and 2048 hard caps).
        for total, avail, expected in (
            (192, 140, 92),   # 140-48=92, half=96 → 92
            (256, 180, 96),   # 180-48=132, half=128 → 128, then ≤256 auto cap → 96
            (512, 400, 256),  # 400-64=336, half=256 → 256
            (4096, 3000, 2048),  # half=2048, hard cap 2048
            (256, 110, 62),   # 110-48=62
        ):
            r = self.calculate(total, avail, cores="4")
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(r.stdout.strip(), f"{expected} 100 20 4")

    def test_manual_caps_are_not_unsafe(self):
        # Manual 96 is clamped to safe=110-48=62 on a 256/110 device.
        r = self.calculate(256, 110, "96", "15", "35")
        self.assertEqual(r.stdout.strip(), "62 15 15 1")
        self.assertNotEqual(self.calculate(128, 80).returncode, 0)
        self.assertNotEqual(self.calculate(256, 180, cpu="broken").returncode, 0)
