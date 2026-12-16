"""Boot pinned OpenWrt/MIPS at several RAM sizes and validate automatic sizing."""
import argparse
import csv
import hashlib
import json
import os
import pathlib
import re
import statistics
import contextlib
import subprocess as sp
import tempfile
import time

HERE = pathlib.Path(__file__).resolve().parent
PHASES = ("baseline-light", "baseline-busy", "baseline-memory", "baseline-memory-recovery", "light", "busy", "recovery", "memory", "memory-recovery")
BASE = "https://downloads.openwrt.org/releases/25.12.6/targets/malta/le/"
PREFIX = BASE + "openwrt-25.12.6-malta-le-"
NIC_APK = "kmod-e1000-6.12.112-r1.apk"
NIC_PATH = "kmods/6.12.112-1-781222125253ddb3b248afedb2143c4c/" + NIC_APK
NIC_SHA = "d6811ba094988bcf9a72664ec0a93ab9a9402c3bec49c883daaa0b556247248d"
FILES = {
    "vmlinux.elf": "865d6e9054635ccd92c56c736f5d4fcd837988411f490060752f8cb0d106105c",
    "rootfs-ext4.img.gz": "e746fffbf4c66703011ab4dea3ddbe9485e75a9ddb4a86ad6350e3c2e88ce6fa",
}


def cmd(*args, **kw):
    return sp.run([str(a) for a in args], check=True, **kw)


def root(*args, **kw):
    return cmd("sudo", *args, **kw)


def ns(name, *args):
    return ["sudo", "ip", "netns", "exec", "plbench-" + name, *map(str, args)]


def download(work):
    for name, expected in FILES.items():
        target = work / name
        cmd("curl", "-fSL", "--retry", "4", "--max-time", "180", PREFIX + name, "-o", target)
        if hashlib.sha256(target.read_bytes()).hexdigest() != expected:
            raise RuntimeError(f"SHA256 mismatch: {name}")
    # Exact matching release kernel module, pinned like the guest image.
    target = work / NIC_APK
    cmd("curl", "-fSL", "--retry", "4", "--max-time", "180", BASE + NIC_PATH, "-o", target)
    if hashlib.sha256(target.read_bytes()).hexdigest() != NIC_SHA:
        raise RuntimeError("e1000 kernel module SHA256 mismatch")


def network(name, subnet):
    # A bridge connects a TAP NIC to an isolated Linux endpoint namespace.
    # Neither bridge has a host IP, physical NIC, or external default route.
    bridge, tap, veth = "plb" + name, "plt" + name, "plv" + name
    root("ip", "netns", "add", "plbench-" + name)
    root("ip", "link", "add", bridge, "type", "bridge")
    root("ip", "tuntap", "add", "dev", tap, "mode", "tap", "user", os.getuid())
    root("ip", "link", "add", veth, "type", "veth", "peer", "name", "endpoint")
    root("ip", "link", "set", "endpoint", "netns", "plbench-" + name)
    for dev in (tap, veth):
        root("ip", "link", "set", dev, "master", bridge)
        root("ip", "link", "set", dev, "up")
    root("ip", "link", "set", bridge, "up")
    cmd(*ns(name, "ip", "link", "set", "lo", "up"))
    cmd(*ns(name, "ip", "addr", "add", subnet + ".1/24", "dev", "endpoint"))
    cmd(*ns(name, "ip", "link", "set", "endpoint", "up"))
    other = "198.51.100" if name == "lan" else "192.0.2"
    cmd(*ns(name, "ip", "route", "add", other + ".0/24", "via", subnet + ".2"))


def cleanup_network():
    for name in ("lan", "wan"):
        out = sp.run(["sudo", "ip", "netns", "pids", "plbench-" + name], capture_output=True, text=True)
        for pid in out.stdout.split():
            sp.run(["sudo", "kill", "-TERM", pid], stdout=sp.DEVNULL, stderr=sp.DEVNULL)
        for dev in ("plv" + name, "plt" + name, "plb" + name):
            sp.run(["sudo", "ip", "link", "del", dev], stdout=sp.DEVNULL, stderr=sp.DEVNULL)
        sp.run(["sudo", "ip", "netns", "del", "plbench-" + name], stdout=sp.DEVNULL, stderr=sp.DEVNULL)


def inject(work, binary, cpu, mem, nodes, smoke=False):
    image = work / "rootfs.img"
    with image.open("wb") as out:
        cmd("gzip", "-dc", work / "rootfs-ext4.img.gz", stdout=out)
    cmd("truncate", "-s", "512M", image)
    # e2fsck status 1 means it corrected filesystem metadata.
    result = sp.run(["e2fsck", "-fy", str(image)])
    if result.returncode not in (0, 1):
        raise RuntimeError("e2fsck failed")
    cmd("resize2fs", image)
    mount = work / "mount"
    mount.mkdir()
    root("mount", "-o", "loop", image, mount)
    try:
        settings = work / "settings"
        settings.write_text(f"CPU={cpu}\nMEM={mem}\nNODES={nodes}\nSMOKE={int(smoke)}\n")
        rc = work / "rc.local"
        rc.write_text("#!/bin/sh\n(/root/router-bench.sh >/dev/console 2>&1) &\nexit 0\n")
        for src, dest, mode in [
            (binary, "root/check-storage.test", "0755"),
            (HERE / "guest.sh", "root/router-bench.sh", "0755"),
            (HERE / "install-bench-nic.sh", "root/install-bench-nic.sh", "0755"),
            (HERE.parent.parent / "packaging/openwrt/proxy-lab-resources", "root/proxy-lab-resources", "0755"),
            (HERE.parent.parent / "packaging/openwrt/proxy-lab-storage", "root/proxy-lab-storage", "0755"),
            (HERE / "storage-smoke.sh", "root/storage-smoke.sh", "0755"),
            (settings, "root/bench-settings", "0600"),
            (work / "fixture.crt", "root/fixture.crt", "0644"),
            (work / NIC_APK, "root/" + NIC_APK, "0644"),
            (HERE / "network", "etc/config/network", "0600"),
            (HERE / "firewall", "etc/config/firewall", "0600"),
            (rc, "etc/rc.local", "0755"),
        ]:
            root("install", "-m", mode, src, mount / dest)
        if smoke:
            pkg = HERE.parent.parent / "packaging/openwrt"
            root("mkdir", "-p", mount / "usr/libexec", mount / "usr/share/proxy-lab")
            for name in ("launch", "setup", "guard", "resources", "storage", "payload"):
                root("install", "-m", "0755", pkg / ("proxy-lab-" + name),
                     mount / ("usr/libexec/proxy-lab-" + name))
            for src, dest, mode in [
                (pkg / "settings", "usr/share/proxy-lab/settings", "0644"),
                (binary.parent / "payload.meta", "usr/share/proxy-lab/payload.meta", "0644"),
                (binary.parent / "router-payload.gz", "root/router-payload.gz", "0644"),
                (binary.parent / "proxy-lab-nnp", "usr/libexec/proxy-lab-nnp", "0755"),
                (HERE / "launcher-smoke.sh", "root/launcher-smoke.sh", "0755"),
            ]:
                root("install", "-m", mode, src, mount / dest)
        root("sync")
    finally:
        root("umount", mount)
    return image


class GuestFinished(RuntimeError):
    """A completed but potentially infeasible profile, not a host crash."""


def wait_marker(serial, process, marker, timeout):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        text = serial.read_text(errors="replace")
        failure = re.search(r"BENCH_ERROR ([^\r\n]+)", text)
        if failure:
            raise RuntimeError("guest infrastructure: " + failure.group(1) + " (before " + marker + ")")
        if "BENCH_FINISH " in text and marker != "BENCH_FINISH ":
            raise GuestFinished("guest finished before " + marker)
        if marker in text:
            return text
        if process.poll() is not None:
            raise RuntimeError("QEMU exited before " + marker)
        time.sleep(.25)
    raise TimeoutError(marker)


def percentile(values, p):
    return sorted(values)[min(len(values)-1, max(0, int(p*len(values)+.999)-1))] if values else None


def route_measure(phase, out):
    # Independent endpoint counters: no TCP control connection through the
    # router and no persistent iperf server to poison subsequent phases.
    # The receiver is ready before the sender; its deadline is independent.
    from udp_measure import PAYLOAD, summarize
    rate = 4_000_000 if "busy" in phase else 1_000_000
    duration = 12
    port = 5201 + PHASES.index(phase)
    receiver_log = out / f"{phase}-udp-receiver.txt"
    ping = None
    tx, rx = {}, {}
    errors = []
    with receiver_log.open("w") as log:
        receiver = sp.Popen(ns("wan", "timeout", "22s", "python3", "-u", HERE / "udp_measure.py",
                               "receive", "198.51.100.1", port, 18),
                            stdout=log, stderr=sp.STDOUT)
        try:
            wait_marker(receiver_log, receiver, "UDP_READY", 3)
            ping = sp.Popen(ns("lan", "timeout", "19s", "ping", "-n", "-i", ".2", "-w", "15", "198.51.100.1"),
                            stdout=sp.PIPE, stderr=sp.STDOUT, text=True)
            sender = sp.run(ns("lan", "timeout", "17s", "python3", HERE / "udp_measure.py",
                               "send", "198.51.100.1", port, duration, rate),
                            capture_output=True, text=True, timeout=20)
            (out / f"{phase}-udp-sender.txt").write_text(sender.stdout + sender.stderr)
            if sender.returncode:
                errors.append("sender exit " + str(sender.returncode))
            else:
                tx = json.loads(sender.stdout)
            if receiver.wait(timeout=23):
                errors.append("receiver failed")
            else:
                rx = json.loads(receiver_log.read_text().splitlines()[-1])
        except (TimeoutError, sp.TimeoutExpired, ValueError, RuntimeError) as exc:
            errors.append(str(exc))
        finally:
            # Every measurement is bounded by the in-namespace timeout even
            # if the host-side sudo wrapper cannot be signalled directly.
            if receiver.poll() is None:
                with contextlib.suppress(sp.TimeoutExpired):
                    receiver.wait(timeout=24)
            ping_text = ""
            if ping is not None:
                try:
                    ping_text, _ = ping.communicate(timeout=20)
                except sp.TimeoutExpired:
                    errors.append("ping deadline")
            (out / f"{phase}-ping.txt").write_text(ping_text)
    delays = [float(x) for x in re.findall(r"time=([0-9.]+) ms", ping_text)]
    loss = re.search(r"([0-9.]+)% packet loss", ping_text)
    metrics = summarize(tx, rx, rate, duration)
    metrics.update(p95_ms=percentile(delays, .95), p99_ms=percentile(delays, .99),
                   ping_loss=float(loss.group(1)) if loss else 100.,
                   udp_ok=metrics["udp_ok"] and not errors, errors=errors)
    (out / f"{phase}-udp.json").write_text(json.dumps(metrics, indent=2))
    return metrics


def parse_samples(text, out):
    rows = []
    for match in re.finditer(r"BENCH_SAMPLE ([a-z-]+) (\d+) (-?\d+) (-?\d+) (\d+) (\d+) (\d+) (\d+) (-?\d+)", text):
        phase, *nums = match.groups()
        rows.append(dict(zip(("phase", "time", "memory_bytes", "memory_peak_bytes",
                              "available_kib", "rss_kib", "cpu_usec", "oom_kill",
                              "cpu_target"), [phase, *map(int, nums)])))
    if not rows:
        raise RuntimeError("no guest resource samples")
    with (out / "samples.csv").open("w", newline="") as f:
        writer = csv.DictWriter(f, fieldnames=rows[0].keys())
        writer.writeheader()
        writer.writerows(rows)
    return rows


def smoke_failures(text, routes):
    errors = []
    if "BENCH_NIC e1000" not in text or "BENCH_SMOKE_OK" not in text or "BENCH_FINISH 0" not in text:
        errors.append("guest driver, parser or baseline did not finish")
    if "NETDEV WATCHDOG" in text:
        errors.append("NIC watchdog reset")
    if "BENCH_STORAGE_SMOKE_OK" not in text:
        errors.append("real OpenWrt storage smoke missing")
    if "BENCH_LAUNCHER_SMOKE_OK" not in text:
        errors.append("real OpenWrt volatile launcher smoke missing")
    for phase, rate in (("baseline-light", 1.), ("baseline-busy", 4.)):
        r = routes.get(phase, {})
        if (not r.get("udp_ok") or r.get("ping_loss", 100)>2 or
                r.get("udp_loss", 100)>5 or r.get("mbps", 0)<.9*rate or
                r.get("p95_ms") is None):
            errors.append(phase + ": failed routing baseline")
    return errors


def run(args, work, out, summary):
    download(work)
    cmd("openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "2",
        "-subj", "/CN=router-fixture", "-addext", "subjectAltName=IP:198.51.100.1",
        "-keyout", work / "fixture.key", "-out", work / "fixture.crt")
    image = inject(work, args.binary, args.cpu, args.mem, args.nodes, args.smoke)
    network("lan", "192.0.2")
    network("wan", "198.51.100")
    serial = out / "serial.log"
    serial.touch()
    with (out / "fixture.log").open("w") as fixture_log, (out / "qemu.log").open("w") as qemu_log:
        fixture = sp.Popen(ns("wan", "python3", HERE / "fixture.py", "--nodes", args.nodes,
                             "--cert", work / "fixture.crt", "--key", work / "fixture.key"),
                           stdout=fixture_log, stderr=sp.STDOUT)
        qemu = None
        try:
            wait_marker(out / "fixture.log", fixture, "FIXTURE_READY", 20)
            qemu = sp.Popen(["qemu-system-mipsel", "-M", "malta", "-cpu", "24Kc",
                            "-m", str(args.ram), "-smp", "1", "-kernel", str(work / "vmlinux.elf"),
                            "-drive", f"file={image},format=raw,if=ide",
                            "-append", "root=/dev/sda rootwait rw console=ttyS0",
                            "-vga", "none", "-display", "none", "-monitor", "none", "-serial", f"file:{serial}",
                            "-no-reboot", "-netdev", "tap,id=wan,ifname=pltwan,script=no,downscript=no",
                            "-device", "e1000,netdev=wan,mac=52:54:00:10:00:02,romfile=",
                            "-netdev", "tap,id=lan,ifname=pltlan,script=no,downscript=no",
                            "-device", "e1000,netdev=lan,mac=52:54:00:10:00:01,romfile="],
                           stdout=qemu_log, stderr=sp.STDOUT)
            routes = {}
            try:
                for phase in (PHASES[:2] if args.smoke else PHASES):
                    if phase == "light":
                        wait_marker(serial, qemu, "BENCH_WORK_READY ", 340)
                    wait_marker(serial, qemu, "BENCH_PHASE " + phase, 340)
                    routes[phase] = route_measure(phase, out)
                    summary["routes"] = routes
                    print("ROUTE_RESULT " + phase + " " + json.dumps(routes[phase],sort_keys=True),flush=True)
            except GuestFinished as exc:
                # Keep real partial measurements; a slow or OOM-killed
                # profile is a legitimate rejection, not a missing report.
                summary["case_failure"] = str(exc)
            text = wait_marker(serial, qemu, "BENCH_FINISH ", 240)
            if args.smoke:
                summary["smoke"] = True
                failures = smoke_failures(text, routes)
                summary["smoke_failures"] = failures
                if failures:
                    raise RuntimeError("infrastructure smoke: " + "; ".join(failures))
                print("INFRASTRUCTURE_SMOKE_PASS", flush=True)
                return
            limits = re.findall(r"BENCH_LIMITS (\d+) (\d+) (\d+) (\d+)", text)
            if not limits:
                raise RuntimeError("missing automatic sizing result")
            cap, cpu, initial, cores = map(int, limits[-1])
            summary.update(memory_limit_mib=cap, cpu_ceiling=cpu, initial_cpu_percent=initial, cores=cores)
            result = re.findall(r"BENCH_RESULT (\{[^\r\n]+\})", text)
            finish = re.findall(r"BENCH_FINISH (\d+)", text)
            rows = parse_samples(text, out)
            if not finish:
                raise RuntimeError("missing engine exit status")
            if result:
                summary.update(json.loads(result[-1]))
            active = [r for r in rows if not r["phase"].startswith("baseline-")]
            if not active:
                raise RuntimeError("missing active resource samples")
            intervals = [(b["cpu_usec"]-a["cpu_usec"])/1e4/(b["time"]-a["time"])
                         for a,b in zip(active,active[1:]) if b["time"]>a["time"] and b["cpu_usec"]>=a["cpu_usec"]]
            elapsed=max(1,summary.get("seconds",active[-1]["time"]-active[0]["time"]))
            system=re.findall(r"BENCH_SYSTEM [^\r\n]+",text)
            actual_ram=re.findall(r"BENCH_SYSTEM [^\r\n]* mem=(\d+)",text)
            summary["actual_ram_mib"]=int(actual_ram[-1])/1024 if actual_ram else None
            summary["nic_watchdogs"]=len(re.findall(r"NETDEV WATCHDOG",text))
            summary["nic_driver"]="e1000" if "BENCH_NIC e1000" in text else "unknown"
            warm = [r for r in active if r["phase"]=="warmup"]
            summary.update(exit_code=int(finish[-1]),
                           warmup_seconds=(warm[-1]["time"]-warm[0]["time"] if warm else None),
                           system=system[-1] if system else "",
                           average_memory_mib=statistics.mean(r["memory_bytes"] for r in active)/2**20,
                           average_cpu_percent=max(r["cpu_usec"] for r in active)/1e4/elapsed,
                           peak_cpu_percent=max(intervals,default=0),
                           peak_memory_mib=max(max(r["memory_bytes"], r["memory_peak_bytes"]) for r in active)/2**20,
                           peak_rss_mib=max(r["rss_kib"] for r in active)/1024,
                           min_available_mib=min(r["available_kib"] for r in active)/1024,
                           oom_kill=max(r["oom_kill"] for r in active),
                           cpu_seconds=max(r["cpu_usec"] for r in active)/1e6,
                           target_min=min((r["cpu_target"] for r in active if r["cpu_target"]>=0),default=None),
                           target_max=max((r["cpu_target"] for r in active if r["cpu_target"]>=0),default=None))
            for phase in ("light", "busy", "recovery"):
                selected = [r["cpu_target"] for r in active if r["phase"]==phase and r["cpu_target"]>=0]
                summary["target_" + phase] = statistics.median(selected) if selected else None
                summary["target_"+phase+"_max"] = max(selected,default=None)
                summary["target_"+phase+"_min"] = min(selected,default=None)
            telemetry = [list(map(int,m.groups())) for m in re.finditer(
                r"BENCH_GOVERNOR (\d+) (\d+) (-?\d+) (\d+) (\d+) (-?\d+)",text)]
            with (out/"governor.csv").open("w",newline="") as f:
                writer=csv.writer(f)
                writer.writerow(("time","cpu_target","go_memory_target","probe_workers","quality_workers","available"))
                writer.writerows(telemetry)
            for phase in ("recovery","memory","memory-recovery"):
                timestamps=[r["time"] for r in active if r["phase"]==phase]
                selected=[t[2]/2**20 for t in telemetry if timestamps and min(timestamps)<=t[0]<=max(timestamps) and t[2]>0]
                summary["go_"+phase+"_first"]=selected[0] if selected else None
                summary["go_"+phase+"_min"]=min(selected,default=None)
                summary["go_"+phase+"_max"]=max(selected,default=None)
                summary["go_"+phase+"_last"]=selected[-1] if selected else None
            stress=dict(re.findall(r"BENCH_MEMORY_STRESS ([a-z-]+) (\d+)",text))
            summary["memory_stress_mib"]=int(stress.get("memory",0))
            summary["baseline_memory_stress_mib"]=int(stress.get("baseline-memory",0))
            failure = re.findall(r"BENCH_CASE_FAILED ([^\r\n]+)", text)
            if failure:
                summary["case_failure"] = ", ".join(failure)
            if not result and summary["exit_code"]==0:
                raise RuntimeError("successful exit without an engine result")
            if set(routes) != set(PHASES):
                summary.setdefault("case_failure", "missing measurement phases")
            print("CASE_RESULT " + json.dumps(summary, sort_keys=True), flush=True)
        finally:
            if qemu and qemu.poll() is None:
                qemu.terminate()
                try:
                    qemu.wait(timeout=10)
                except sp.TimeoutExpired:
                    qemu.kill()
                    qemu.wait()
            for proc in (fixture,):
                try:
                    proc.terminate()
                except PermissionError:
                    pass


def main():
    p = argparse.ArgumentParser()
    p.add_argument("--binary", type=pathlib.Path, required=True)
    p.add_argument("--smoke", action="store_true", help="validate guest boot, driver, real fixture and both routing baselines only")
    p.add_argument("--cpu", default="auto")
    p.add_argument("--mem", default="auto")
    p.add_argument("--ram", type=int, choices=(192, 256, 512), default=256)
    p.add_argument("--nodes", type=int, choices=(2000, 10000), default=10000)
    p.add_argument("--out", type=pathlib.Path, required=True)
    args = p.parse_args()
    for value, lo, hi in ((args.cpu, 5, 100), (args.mem, 64, 2048)):
        if value != "auto" and (not value.isdecimal() or not lo <= int(value) <= hi):
            p.error("invalid optional resource ceiling")
    args.out.mkdir(parents=True, exist_ok=True)
    summary = dict(requested_cpu=args.cpu, requested_memory=args.mem, guest_ram_mib=args.ram,
                   cpu_ceiling=int(args.cpu) if args.cpu!="auto" else 100,
                   memory_limit_mib=int(args.mem) if args.mem!="auto" else args.ram//2,
                   fixture_nodes=args.nodes,
                   platform=f"OpenWrt 25.12.6 Malta MIPS32 LE / {args.ram} MiB / 1 vCPU")
    try:
        with tempfile.TemporaryDirectory(prefix="router-perf-") as tmp:
            run(args, pathlib.Path(tmp), args.out, summary)
    except Exception as e:
        summary["error"] = str(e)
        for name in ("qemu.log", "serial.log", "fixture.log"):
            path = args.out / name
            if path.exists():
                print(f"--- {name} (tail) ---", flush=True)
                print("\n".join(path.read_text(errors="replace").splitlines()[-80:]), flush=True)
        raise
    finally:
        cleanup_network()
        (args.out / "result.json").write_text(json.dumps(summary, indent=2))


if __name__ == "__main__":
    main()
