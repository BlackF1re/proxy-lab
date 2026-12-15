import gzip
import hashlib
import os
import pathlib
import subprocess
import tempfile
import unittest

ROOT=pathlib.Path(__file__).resolve().parents[2]
HELPER=ROOT/"packaging/openwrt/proxy-lab-storage"
PAYLOAD=ROOT/"packaging/openwrt/proxy-lab-payload"

class TestLayout(unittest.TestCase):
    def plan(self, lines, requested="auto", frees=None):
        with tempfile.TemporaryDirectory() as tmp:
            d=pathlib.Path(tmp)
            mounts=d/"mounts"
            mounts.write_text("\n".join(lines)+"\n")
            df=d/"df"
            # Fake only the free-space telemetry, not the planner logic.
            arms="\n".join(f"{p}) free={n};;" for p,n in (frees or {}).items())
            df.write_text("#!/bin/sh\ncase \"$2\" in\n"+arms+"\n*) free=1000;;\nesac\nprintf 'Filesystem 1024-blocks Used Available Capacity Mounted on\\nmock 9999999 1 %s 1%% /\\n' \"$((free*1024))\"\n")
            df.chmod(0o755)
            env=dict(os.environ,PATH=str(d)+":"+os.environ["PATH"])
            return subprocess.run(["sh",str(HELPER),requested,str(mounts)],env=env,text=True,capture_output=True)

    def test_nor_and_no_disk(self):
        for lines in ([],["/dev/mtdblock5 /overlay jffs2 rw 0 0","overlay / overlay rw 0 0"],["tmpfs /tmp tmpfs rw 0 0"]):
            self.assertEqual(self.plan(lines).stdout.strip(),"volatile - 0 8 100")

    def test_sd_usb_and_extroot(self):
        for dev,point in (("/dev/mmcblk0p1","/mnt/sd"),("/dev/sda1","/mnt/usb"),("/dev/sda1","/overlay"),("/dev/mmcblk0p2","/overlay"),("/dev/vda1","/")):
            r=self.plan([f"{dev} {point} ext4 rw 0 0"])
            self.assertEqual(r.returncode,0,r.stderr)
            self.assertEqual(r.stdout.strip(),f"block {point} 1000 128 150")

    def test_flash_and_small_or_readonly(self):
        self.assertEqual(self.plan(["ubi0:rootfs_data /overlay ubifs rw 0 0"],frees={"/overlay":300}).stdout.strip(),"flash /overlay 300 64 1000")
        for fs,flags,free in (("ext4","ro",500),("ext4","rw,noexec",500),("ext4","rw",100),("nfs","rw",10000)):
            line=f"/dev/sda1 /mnt/disk {fs} {flags} 0 0"
            self.assertEqual(self.plan([line],frees={"/mnt/disk":free}).stdout.strip(),"volatile - 0 8 100")
            self.assertNotEqual(self.plan([line],"/mnt/disk",frees={"/mnt/disk":free}).returncode,0)

    def test_explicit_missing_no_fallback(self):
        self.assertNotEqual(self.plan(["/dev/sdb1 /mnt/other ext4 rw 0 0"],"/mnt/missing").returncode,0)
        self.assertNotEqual(self.plan([],"/mnt/../etc").returncode,0)

    def test_block_preferred_to_internal_flash(self):
        r=self.plan(["ubi0:rootfs_data /overlay ubifs rw 0 0","/dev/sda1 /mnt/disk ext4 rw 0 0"],frees={"/overlay":5000,"/mnt/disk":500})
        self.assertTrue(r.stdout.startswith("block /mnt/disk "))

class TestPayload(unittest.TestCase):
    def test_stream_and_verify_before_replace(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=pathlib.Path(tmp)
            data=b"test payload"*8192
            gz=gzip.compress(data,mtime=0)
            meta=root/"payload.meta"
            meta.write_text(f"0.3.0 linux-mipsle {len(gz)} {len(data)} {hashlib.sha256(gz).hexdigest()} {hashlib.sha256(data).hexdigest()}\n")
            source=root/"source.gz"
            source.write_bytes(gz)
            dest=root/"proxy-lab"
            run=lambda path: subprocess.run(["sh",str(PAYLOAD),str(dest),str(meta),str(path)],capture_output=True,text=True)
            result=run(source)
            self.assertEqual(result.returncode,0,result.stderr)
            self.assertEqual(dest.read_bytes(),data)
            self.assertEqual(run(root/"absent").returncode,0) # verified cached executable
            dest.write_bytes(b"old")
            source.write_bytes(gz[:-1])
            self.assertNotEqual(run(source).returncode,0)
            self.assertEqual(dest.read_bytes(),b"old")
            self.assertEqual(list(root.glob(".binary.*")),[])

    def test_online_retry_uses_uclient_flags(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=pathlib.Path(tmp)
            data=b"verified network payload"*4096
            gz=gzip.compress(data,mtime=0)
            (root/"source.gz").write_bytes(gz)
            meta=root/"payload.meta"
            meta.write_text(f"0.3.0 linux-mipsle {len(gz)} {len(data)} {hashlib.sha256(gz).hexdigest()} {hashlib.sha256(data).hexdigest()}\n")
            mock=root/"uclient-fetch"
            mock.write_text('#!/bin/sh\n[ "$1 $2 $3 $4" = "-T 20 -O -" ] || exit 99\n[ "$5" = "https://github.com/BlackF1re/proxy-lab/releases/download/v0.3.0/proxy-lab-0.3.0-linux-mipsle-router.gz" ] || exit 99\nif [ ! -e "$FIXTURE/attempt" ]; then touch "$FIXTURE/attempt"; printf broken; exit 1; fi\ncat "$FIXTURE/source.gz"\n')
            mock.chmod(0o755)
            env=dict(os.environ,PATH=str(root)+":"+os.environ["PATH"],FIXTURE=str(root))
            dest=root/"proxy-lab"
            result=subprocess.run(["sh",str(PAYLOAD),str(dest),str(meta)],env=env,capture_output=True,text=True,timeout=10)
            self.assertEqual(result.returncode,0,result.stderr)
            self.assertEqual(dest.read_bytes(),data)
            self.assertTrue((root/"attempt").exists())

if __name__=="__main__":
    unittest.main()
