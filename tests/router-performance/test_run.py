import pathlib
import tempfile
import unittest
from run import GuestFinished, wait_marker, smoke_failures

class Running:
    def poll(self):
        return None

class TestPhaseMarkers(unittest.TestCase):
    def test_finished_guest_is_not_a_new_phase(self):
        with tempfile.TemporaryDirectory() as tmp:
            serial=pathlib.Path(tmp)/"serial.log"
            serial.write_text("BENCH_WORK_READY configs=400 probes=47 quality=1 published=1\nBENCH_FINISH 0\n")
            with self.assertRaises(GuestFinished):
                wait_marker(serial,Running(),"BENCH_PHASE light",1)
            self.assertIn("BENCH_FINISH 0",wait_marker(serial,Running(),"BENCH_FINISH ",1))

    def test_ready_does_not_imply_finished(self):
        with tempfile.TemporaryDirectory() as tmp:
            serial=pathlib.Path(tmp)/"serial.log"
            serial.write_text("BENCH_WORK_READY configs=400 probes=47 quality=1 published=1\nBENCH_PHASE light\n")
            self.assertIn("BENCH_WORK_READY",wait_marker(serial,Running(),"BENCH_WORK_READY ",1))
            self.assertIn("BENCH_PHASE light",wait_marker(serial,Running(),"BENCH_PHASE light",1))

    def test_preflight_failure_is_infrastructure_failure(self):
        with tempfile.TemporaryDirectory() as tmp:
            serial=pathlib.Path(tmp)/"serial.log"
            serial.write_text("BENCH_ERROR fixture preflight\nBENCH_FINISH 1\n")
            with self.assertRaisesRegex(RuntimeError,"infrastructure"):
                wait_marker(serial,Running(),"BENCH_PHASE light",1)

    def test_smoke_requires_real_network(self):
        text="BENCH_NIC e1000\nBENCH_STORAGE_SMOKE_OK\nBENCH_LAUNCHER_SMOKE_OK\nBENCH_SMOKE_OK\nBENCH_FINISH 0\n"
        routes={phase:dict(udp_ok=True,ping_loss=0,udp_loss=0,mbps=rate,p95_ms=1)
                for phase,rate in (("baseline-light",1),("baseline-busy",4))}
        self.assertEqual(smoke_failures(text,routes),[])
        self.assertTrue(smoke_failures(text.replace("BENCH_STORAGE_SMOKE_OK",""),routes))
        self.assertTrue(smoke_failures(text.replace("BENCH_LAUNCHER_SMOKE_OK",""),routes))
        self.assertIn("NIC watchdog reset",smoke_failures(text+"NETDEV WATCHDOG",routes))
        routes["baseline-busy"]["mbps"]=0
        self.assertIn("baseline-busy: failed routing baseline",smoke_failures(text,routes))
        self.assertTrue(smoke_failures("BENCH_FINISH 0",{}))

    def test_error_preserves_guest_reason(self):
        with tempfile.TemporaryDirectory() as tmp:
            serial=pathlib.Path(tmp)/"serial.log"
            serial.write_text("BENCH_ERROR install pinned e1000 driver\nBENCH_FINISH 1\n")
            with self.assertRaisesRegex(RuntimeError,"install pinned e1000 driver"):
                wait_marker(serial,Running(),"BENCH_PHASE baseline-light",1)
