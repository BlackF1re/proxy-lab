import unittest
from report import evaluate

class TestSelection(unittest.TestCase):
    def fixture(self):
        metrics=dict(udp_ok=True, mbps=4., p95_ms=2., ping_loss=0., udp_loss=0.)
        return dict(cpu_ceiling=35,memory_limit_mib=96,exit_code=0,oom_kill=0,
                    nic_watchdogs=0,nic_driver="e1000",min_available_mib=50,peak_memory_mib=78,average_cpu_percent=30,
                    availability_fp=0,quality_fp=0,availability_fn=0,quality_fn=0,
                    ready=True,measurement_stopped=True,target_light=35,target_busy=5,target_recovery=20,target_max=35,probes=100,eligible=5,published=4,checked_good=5,checked_poor=4,checked_dead=91,
                    memory_stress_mib=64,baseline_memory_stress_mib=64,go_recovery_last=64,go_memory_min=42,
                    routes={name:dict(metrics) for name in ("baseline-light","baseline-busy","baseline-memory","baseline-memory-recovery","light","busy","recovery","memory","memory-recovery")},
                    **{"go_memory-recovery_max":56})

    def test_feasible(self):
        self.assertEqual(evaluate(self.fixture()),[])

    def test_oom_and_regression(self):
        r=self.fixture()
        r["oom_kill"]=1
        r["routes"]["busy"]["mbps"]=2
        self.assertIn("OOM",evaluate(r))
        self.assertIn("busy: >10% throughput loss",evaluate(r))

    def test_no_incomplete_or_false_acceptance(self):
        r=self.fixture()
        r["published"]=0
        r["quality_fp"]=1
        self.assertIn("no completed eligible pool",evaluate(r))
        self.assertIn("false acceptance",evaluate(r))

    def test_measured_failure_cannot_win(self):
        r=self.fixture()
        r["case_failure"]="warmup"
        r["measurement_stopped"]=False
        self.assertIn("warmup",evaluate(r))
        self.assertIn("measurement incomplete",evaluate(r))

    def test_rejects_nonadaptive_controller(self):
        r=self.fixture()
        r["target_busy"]=35
        self.assertIn("controller did not yield and recover",evaluate(r))
        r=self.fixture()
        r.update(requested_cpu="auto",initial_cpu_percent=35)
        self.assertIn("automatic controller never increased",evaluate(r))

    def test_memory_regression(self):
        r=self.fixture()
        # No reduction, but recovery is otherwise valid. Isolate the
        # failure so the preceding recovery-safety check cannot mask it.
        r["go_memory_min"]=64
        r["go_memory-recovery_max"]=64
        self.assertIn("memory target did not decrease under stress",evaluate(r))

    def test_memory_recovery_regression(self):
        r=self.fixture()
        r["go_memory-recovery_max"]=32
        self.assertIn("memory target did not adapt safely",evaluate(r))

    def test_missing_memory_telemetry(self):
        r=self.fixture()
        del r["go_memory_min"]
        self.assertIn("missing memory controller telemetry",evaluate(r))

    def test_failed_network_measurement(self):
        r=self.fixture()
        r["routes"]["busy"]["udp_ok"]=False
        self.assertIn("busy: failed or missing endpoint measurements",evaluate(r))

    def test_driver_watchdog_is_not_ignored(self):
        r=self.fixture()
        r["nic_watchdogs"]=1
        self.assertIn("network driver watchdog",evaluate(r))

    def test_failed_memory_baseline_cannot_win(self):
        r=self.fixture()
        r["routes"]["baseline-memory"]["mbps"]=0.5
        self.assertIn("baseline-memory: saturated baseline",evaluate(r))
        r=self.fixture()
        del r["routes"]["baseline-memory-recovery"]
        self.assertIn("memory-recovery: failed or missing endpoint measurements",evaluate(r))
