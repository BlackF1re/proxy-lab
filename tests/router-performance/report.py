"""Aggregate measured cases; invalid or incomplete cases cannot win."""
import argparse
import json
import pathlib
import sys


def evaluate(r):
    reasons = []
    if r.get("error"):
        return [r["error"]]
    if r.get("case_failure"):
        reasons.append(r["case_failure"])
    if r.get("exit_code", 1) != 0:
        reasons.append("nonzero exit")
    if r.get("oom_kill", 1) != 0:
        reasons.append("OOM")
    if r.get("nic_watchdogs",1):
        reasons.append("network driver watchdog")
    if r.get("nic_driver")!="e1000":
        reasons.append("unexpected test network driver")
    if not r.get("measurement_stopped"):
        reasons.append("measurement incomplete")
    if r.get("min_available_mib", 0) < 32:
        reasons.append("system RAM reserve <32 MiB")
    if r.get("peak_memory_mib", 1e9) > r["memory_limit_mib"]:
        reasons.append("memory limit exceeded")
    if r.get("availability_fp", 1) or r.get("quality_fp", 1):
        reasons.append("false acceptance")
    if r.get("availability_fn", 1) or r.get("quality_fn", 1):
        reasons.append("false rejection")
    if not r.get("ready") or not r.get("probes") or not r.get("eligible") or not r.get("published") or not r.get("checked_good") or not r.get("checked_dead") or not r.get("checked_poor"):
        reasons.append("no completed eligible pool")
    if r.get("average_cpu_percent", 101)>r["cpu_ceiling"]+3:
        reasons.append("CPU budget exceeded")
    # Safety is necessary but insufficient: the real controller must
    # yield to competition and subsequently recover useful capacity.
    light, busy, recovery = (r.get("target_"+phase) for phase in ("light","busy","recovery"))
    if any(v is None for v in (light,busy,recovery)):
        reasons.append("missing controller telemetry")
    elif busy>=light or recovery<=busy:
        reasons.append("controller did not yield and recover")
    if (r.get("target_max") or 0)>r["cpu_ceiling"]:
        reasons.append("controller exceeded ceiling")
    if r.get("requested_cpu")=="auto" and (r.get("target_max") or 0)<=r.get("initial_cpu_percent",100):
        reasons.append("automatic controller never increased")
    if r.get("requested_memory")=="auto":
        actual=r.get("actual_ram_mib")
        if actual is None or actual < r["guest_ram_mib"]*.75:
            reasons.append("guest RAM configuration not verified")
        elif r["memory_limit_mib"]>actual/2:
            reasons.append("automatic memory envelope unsafe")
    if r.get("memory_stress_mib",0)<16 or r.get("baseline_memory_stress_mib",0)<16:
        reasons.append("memory pressure phase missing")
    before,during,after=(r.get("go_recovery_last"),r.get("go_memory_min"),r.get("go_memory-recovery_max"))
    if any(v is None for v in (before,during,after)):
        reasons.append("missing memory controller telemetry")
    elif during>before+1 or after<during:
        reasons.append("memory target did not adapt safely")
    # If the pre-pressure Go budget is already at the 32 MiB floor,
    # reducing it further would be unsafe. Otherwise observe the response.
    elif before>48 and during>=before:
        reasons.append("memory target did not decrease under stress")
    routes = r.get("routes", {})
    for phase, baseline in (("light", "baseline-light"), ("busy", "baseline-busy"), ("recovery", "baseline-light"), ("memory", "baseline-memory"), ("memory-recovery", "baseline-memory-recovery")):
        a, b = routes.get(phase, {}), routes.get(baseline, {})
        if not a.get("udp_ok") or not b.get("udp_ok") or not b.get("mbps") or b.get("p95_ms") is None or a.get("p95_ms") is None:
            reasons.append(phase + ": failed or missing endpoint measurements")
            continue
        if b.get("ping_loss", 100)>2 or b.get("udp_loss", 100)>5 or b.get("mbps",0)<(.9*(4 if baseline=="baseline-busy" else 1)):
            reasons.append(baseline + ": saturated baseline")
        if a["ping_loss"] > b["ping_loss"] + 2 or a["udp_loss"] > b["udp_loss"] + 5:
            reasons.append(phase + ": packet loss")
        if a["mbps"] < .90*b["mbps"]:
            reasons.append(phase + ": >10% throughput loss")
        if a["p95_ms"] > max(2*b["p95_ms"], b["p95_ms"]+10):
            reasons.append(phase + ": p95 latency")
    return reasons


def fmt(x, digits=1):
    return "—" if x is None else f"{x:.{digits}f}"


def main():
    p = argparse.ArgumentParser()
    p.add_argument("root", type=pathlib.Path)
    p.add_argument("--output", type=pathlib.Path, required=True)
    p.add_argument("--expected", type=int, default=4)
    args = p.parse_args()
    rows = [json.loads(x.read_text()) for x in args.root.rglob("result.json")]
    rows.sort(key=lambda r:(r.get("guest_ram_mib",0),r["cpu_ceiling"],r["memory_limit_mib"]))
    lines = ["# Router Performance Lab", "",
             "OpenWrt 25.12.6 · MIPS32 LE (Malta / QEMU TCG) · 1 vCPU",
             "", "CPU percentages are measured against guest capacity. Absolute throughput is not a physical hEX prediction.",
             "", "| Guest RAM | CPU ceiling | RAM cap | Avg / peak cgroup / RSS MiB | Min free MiB | CPU avg / peak % | Probes/min | CPU s/1k probes | Eligible | FN / FP (availability, quality) | CPU target light / busy / recovery | Result |",
             "|---:|---:|---:|---:|---:|---:|---:|---:|---:|---|---|---|"]
    feasible = []
    for r in rows:
        why = evaluate(r)
        probes = r.get("probes", 0)
        rate = probes*60/max(1,r.get("seconds",1)) if "probes" in r else None
        cost = r.get("cpu_seconds",0)*1000/probes if probes else None
        r["rate"]=rate
        r["cost"]=cost
        r["reasons"]=why
        if not why:
            feasible.append(r)
        targets=" / ".join(fmt(r.get("target_"+phase),0) for phase in ("light","busy","recovery"))
        errors=f"{r.get('availability_fn','—')}/{r.get('availability_fp','—')}, {r.get('quality_fn','—')}/{r.get('quality_fp','—')}"
        result="PASS" if not why else "; ".join(why).replace("|","/")
        lines.append(f"| {r.get('guest_ram_mib','—')} | {r['cpu_ceiling']}% | {r['memory_limit_mib']} | {fmt(r.get('average_memory_mib'))} / {fmt(r.get('peak_memory_mib'))} / {fmt(r.get('peak_rss_mib'))} | {fmt(r.get('min_available_mib'))} | {fmt(r.get('average_cpu_percent'))} / {fmt(r.get('peak_cpu_percent'))} | {fmt(rate)} | {fmt(cost)} | {r.get('eligible','—')} | {errors} | {targets} | {result} |")
    lines.extend(["","## Classification coverage","",
                  "| Guest RAM / CPU / cap | Cold start (s) | Discovered | Tested good / poor / dead | Quality-tested good | Published | Source status |",
                  "|---|---:|---:|---|---:|---:|---|"])
    for r in rows:
        lines.append(f"| {r.get('guest_ram_mib','—')} / {r['cpu_ceiling']}% / {r['memory_limit_mib']} | {fmt(r.get('warmup_seconds'),0)} | {r.get('configs','—')} | {r.get('checked_good','—')} / {r.get('checked_poor','—')} / {r.get('checked_dead','—')} | {r.get('quality_good','—')} | {r.get('published','—')} | {r.get('source_status','—')} |")
    lines.extend(["","## Adaptive memory response","",
                  "| Guest RAM / CPU / cap | Stress allocation MiB | Go budget before / minimum under pressure / recovery maximum MiB |",
                  "|---|---:|---|"])
    for r in rows:
        lines.append(f"| {r.get('guest_ram_mib','—')} / {r['cpu_ceiling']}% / {r['memory_limit_mib']} | {r.get('memory_stress_mib','—')} | {fmt(r.get('go_recovery_last'))} / {fmt(r.get('go_memory_min'))} / {fmt(r.get('go_memory-recovery_max'))} |")
    lines.extend(["","## Forwarded traffic","",
                  "| Guest RAM / CPU / cap | Phase | p95 / p99 ms | ICMP loss % | UDP Mbps | UDP loss % |",
                  "|---|---|---:|---:|---:|---:|"])
    for r in rows:
        for name, m in r.get("routes",{}).items():
            lines.append(f"| {r.get('guest_ram_mib','—')} / {r['cpu_ceiling']}% / {r['memory_limit_mib']} | {name} | {fmt(m.get('p95_ms'),2)} / {fmt(m.get('p99_ms'),2)} | {fmt(m.get('ping_loss'))} | {fmt(m.get('mbps'),2)} | {fmt(m.get('udp_loss'))} |")
    complete=(len(rows)==args.expected
              and len({(r.get("guest_ram_mib"),r.get("requested_cpu"),r.get("requested_memory")) for r in rows})==args.expected
              and not any(r.get("error") for r in rows))
    if not complete:
        lines.extend(["",f"**Incomplete adaptation suite:** {len(rows)}/{args.expected} reports."])
    else:
        lines.extend(["",f"**Adaptation suite: {len(feasible)}/{args.expected} passed.**",
                      "No fixed optimum is exported: automatic limits are calculated on the deployment host.",
                      "All cases must pass routing, memory, classification and CPU adaptation requirements."])
    text="\n".join(lines)+"\n"
    args.output.write_text(text)
    print(text)
    if not complete or len(feasible)!=args.expected:
        sys.exit(1)


if __name__ == "__main__":
    main()
