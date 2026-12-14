import json
import pathlib
import socket
import subprocess
import sys
import unittest
from udp_measure import packet_count,summarize

class TestEndpointMeasurement(unittest.TestCase):
    def test_counts_and_loss(self):
        n=packet_count(1_000_000,12)
        self.assertTrue(summarize(dict(sent=n,planned=n),dict(received=n),1_000_000,12)["udp_ok"])
        self.assertEqual(summarize(dict(sent=n,planned=n),dict(received=0),1_000_000,12)["udp_loss"],100.)
        self.assertFalse(summarize(dict(sent=n//2,planned=n),dict(received=n//2),1_000_000,12)["udp_ok"])
        self.assertFalse(summarize(dict(sent=n,planned=n),{},1_000_000,12)["udp_ok"])

    def test_actual_loopback_endpoints(self):
        with socket.socket(socket.AF_INET,socket.SOCK_DGRAM) as s:
            s.bind(("127.0.0.1",0))
            port=s.getsockname()[1]
        script=str(pathlib.Path(__file__).with_name("udp_measure.py"))
        with subprocess.Popen([sys.executable,"-u",script,"receive","127.0.0.1",str(port),"3"],stdout=subprocess.PIPE,text=True) as rx:
            self.assertEqual(rx.stdout.readline().strip(),"UDP_READY")
            tx=subprocess.run([sys.executable,script,"send","127.0.0.1",str(port),"1","1000000"],check=True,capture_output=True,text=True,timeout=5)
            result=json.loads(rx.communicate(timeout=5)[0])
            m=summarize(json.loads(tx.stdout),result,1_000_000,1)
            self.assertTrue(m["udp_ok"],m)
            self.assertLess(m["udp_loss"],5)
