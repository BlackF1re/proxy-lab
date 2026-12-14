import pathlib
import subprocess
import tempfile
import unittest

HELPER=pathlib.Path(__file__).resolve().parents[2]/"packaging/openwrt/proxy-lab-resources"

class TestResourceSizing(unittest.TestCase):
    def calculate(self,total,available,mem="auto",cpu="auto",initial="auto",cores="1"):
        with tempfile.TemporaryDirectory() as tmp:
            info=pathlib.Path(tmp)/"meminfo"
            info.write_text(f"MemTotal: {total*1024} kB\nMemAvailable: {available*1024} kB\n")
            return subprocess.run(["sh",str(HELPER),mem,cpu,initial,str(info),cores],capture_output=True,text=True)

    def test_different_devices(self):
        for total,avail,expected in ((192,140,96),(256,180,128),(512,400,256),(4096,3000,2048),(256,110,78)):
            r=self.calculate(total,avail,cores="4")
            self.assertEqual(r.returncode,0,r.stderr)
            self.assertEqual(r.stdout.strip(),f"{expected} 100 20 4")

    def test_manual_caps_are_not_unsafe(self):
        r=self.calculate(256,110,"96","15","35")
        self.assertEqual(r.stdout.strip(),"78 15 15 1")
        self.assertNotEqual(self.calculate(128,80).returncode,0)
        self.assertNotEqual(self.calculate(256,180,cpu="broken").returncode,0)
