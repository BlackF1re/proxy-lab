import pathlib
import tempfile
import unittest
from run import GuestFinished, wait_marker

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
