#!/usr/bin/env python3
"""Run identical generated batch workloads in Go and .NET and save raw samples."""

import argparse
import json
import math
import os
import platform
import subprocess
import tempfile
import time
from datetime import datetime, timezone
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def config(participants, max_pending, initial_a=0, account_policy=None):
    accounts = []
    for i in range(participants):
        account = {
            "id": f"P{i:03d}", "active": True,
            "accounts": [{"currency": "EUR", "balance": initial_a if i == 0 else 0,
                          "creditLine": 0, "urgentReserve": 0, "maxPayment": 0, "dailyCap": 0}],
        }
        if i == 0 and account_policy is not None:
            account["accounts"][0]["queuePolicy"] = account_policy
        accounts.append(account)
    value = {"type": "config", "queuePolicy": "fifo", "cycleEvery": 0,
             "maxAmount": 1_000_000_000_000, "maxPending": max_pending,
             "currencies": ["EUR"], "participants": accounts}
    return json.dumps(value, separators=(",", ":"))


def write_workload(path, kind, count, participants=32):
    max_pending = min(1_000_000, max(1, count + 1))
    opening = count if kind == "gross" else 0
    if kind in ("account-policy", "reprioritize", "multi-prerequisite"):
        participants = 2
        opening = count // 2 if kind == "account-policy" else 0
    with path.open("w", encoding="utf-8", newline="\n") as stream:
        override = "bypass" if kind == "account-policy" else None
        stream.write(config(participants, max_pending, opening, override) + "\n")
        for i in range(count):
            sender = i % participants
            receiver = (sender + 1) % participants
            if kind == "gross":
                sender, receiver = 0, 1
            elif kind in ("account-policy", "reprioritize", "multi-prerequisite"):
                sender, receiver = 0, 1
            payment = {"type": "pay", "id": f"p{i}", "day": 1, "currency": "EUR",
                       "from": f"P{sender:03d}", "to": f"P{receiver:03d}",
                       "amount": count if kind == "account-policy" and i == 0 else 1,
                       "priority": "normal"}
            if kind == "dependency-chain" and i > 0:
                payment["after"] = f"p{i - 1}"
            elif kind == "multi-prerequisite" and i > 1:
                payment["afterAll"] = [f"p{i - 1}", f"p{i - 2}"]
            stream.write(json.dumps(payment, separators=(",", ":")) + "\n")
        if kind == "reprioritize":
            for i in range(count):
                command = {"type": "reprioritize", "target": f"p{i}", "priority": "urgent"}
                stream.write(json.dumps(command, separators=(",", ":")) + "\n")
        if kind not in ("gross", "reprioritize"):
            stream.write('{"type":"eod","day":1}\n')


def percentile(values, p):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(p * len(ordered)) - 1)]


def summary(samples):
    elapsed = [sample["elapsed_ns"] for sample in samples]
    throughput = [sample["commands"] * 1e9 / value for sample, value in zip(samples, elapsed)]
    return {
        "elapsed_ns": {"p50": percentile(elapsed, .50), "p95": percentile(elapsed, .95), "p99": percentile(elapsed, .99)},
        "throughput_commands_per_second": {"p50": percentile(throughput, .50), "p95": percentile(throughput, .95), "p99": percentile(throughput, .99)},
        "cpu_ns": {"p50": percentile([x["cpu_ns"] for x in samples], .50),
                   "p95": percentile([x["cpu_ns"] for x in samples], .95), "p99": percentile([x["cpu_ns"] for x in samples], .99)},
        "allocated_bytes": {"p50": percentile([x["allocated_bytes"] for x in samples], .50),
                            "p95": percentile([x["allocated_bytes"] for x in samples], .95), "p99": percentile([x["allocated_bytes"] for x in samples], .99)},
        "cycle_ns": {"p50": percentile([x["cycle_ns"] for x in samples], .50),
                     "p95": percentile([x["cycle_ns"] for x in samples], .95), "p99": percentile([x["cycle_ns"] for x in samples], .99)},
    }


def command_for_time(command):
    time_path = "/usr/bin/time"
    if not Path(time_path).exists():
        return command, None
    option = "-l" if platform.system() == "Darwin" else "-v"
    return [time_path, option, *command], option


def peak_rss_bytes(stderr, option):
    if option == "-l":
        for line in stderr.splitlines():
            if "maximum resident set size" in line.lower():
                return int(line.strip().split()[0])
    elif option == "-v":
        for line in stderr.splitlines():
            if "maximum resident set size" in line.lower() and ":" in line:
                return int(line.split(":", 1)[1].strip().split()[0]) * 1024
    return None


def run_benchmark(command, cwd, workload, iterations, extra_args=()):
    measured, option = command_for_time([*command, "bench", "--in", str(workload), "--iterations", str(iterations), *extra_args])
    started = time.perf_counter()
    process = subprocess.run(measured, cwd=cwd, text=True, capture_output=True)
    external_wall_ns = int((time.perf_counter() - started) * 1e9)
    if process.returncode:
        raise RuntimeError(f"benchmark failed: {' '.join(command)}\n{process.stderr}")
    report = json.loads(process.stdout)
    return {
        "implementation": report["implementation"],
        "runtime_version": report["runtime_version"],
        "workers": report["workers"],
        "warmup_runs": report["warmup_runs"],
        "external_wall_ns": external_wall_ns,
        "peak_rss_bytes": peak_rss_bytes(process.stderr, option),
        "summary": summary(report["samples"]),
        "samples": report["samples"],
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--iterations", type=int, default=10)
    parser.add_argument("--output", type=Path, default=ROOT / "benchmarks/results/raw-local.json")
    args = parser.parse_args()
    if args.iterations < 3:
        parser.error("use at least three measured iterations")

    scenarios = [
        ("gross-10000", "gross", 10_000, 2),
        ("gross-100000", "gross", 100_000, 2),
        ("ring-128", "ring", 128, 32),
        ("ring-4096", "ring", 4_096, 32),
        ("ring-16384", "ring", 16_384, 32),
        ("dependency-chain-4096", "dependency-chain", 4_096, 32),
        ("account-policy-4096", "account-policy", 4_096, 2),
        ("reprioritize-4096", "reprioritize", 4_096, 2),
        ("multi-prerequisite-4096", "multi-prerequisite", 4_096, 2),
    ]
    with tempfile.TemporaryDirectory(prefix="tidelock-bench-") as directory:
        temp = Path(directory)
        go_bin = temp / "tidelock-go"
        dotnet_out = temp / "dotnet"
        subprocess.run(["go", "build", "-o", str(go_bin), "./cmd/tidelock"], cwd=ROOT / "go", check=True)
        subprocess.run(["dotnet", "build", str(ROOT / "csharp/src/Tidelock.Cli/Tidelock.Cli.csproj"),
                        "--configuration", "Release", "--output", str(dotnet_out)], check=True)
        results = []
        for name, kind, count, participant_count in scenarios:
            workload = temp / f"{name}.jsonl"
            write_workload(workload, kind, count, participant_count)
            go_command = [str(go_bin)]
            dotnet_command = ["dotnet", str(dotnet_out / "Tidelock.Cli.dll")]
            measured = {}
            order = [("go", go_command, ROOT / "go"), ("dotnet", dotnet_command, ROOT)]
            if len(results) % 2:
                order.reverse()
            for implementation, command, cwd in order:
                measured[implementation] = run_benchmark(command, cwd, workload, args.iterations,
                                                         ["-workers", "1"] if implementation == "go" else [])
            if measured["go"]["samples"][-1]["digest"] != measured["dotnet"]["samples"][-1]["digest"]:
                raise AssertionError(f"digest mismatch in {name}")
            results.append({
                "name": name,
                "kind": kind,
                "payment_count": count,
                "participant_count": participant_count,
                "input_bytes": workload.stat().st_size,
                "implementations": measured,
            })

    output = {
        "measured_at_utc": datetime.now(timezone.utc).isoformat(),
        "host": {"platform": platform.platform(), "processor": platform.processor(),
                 "logical_cpus": os.cpu_count(), "python": platform.python_version()},
        "method": {"iterations": args.iterations, "warmups": 1, "go_workers": 1,
                   "clock": "monotonic wall time inside each process; CPU time from process resource counters",
                   "rss": "peak resident set size reported by /usr/bin/time; absent when unsupported",
                   "allocations": "Go TotalAlloc delta and .NET GC allocated-byte delta for each measured batch"},
        "scenarios": results,
    }
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(json.dumps(output, indent=2) + "\n", encoding="utf-8")
    print(f"Wrote raw measurements to {args.output}")
    for scenario in results:
        print(f"{scenario['name']}: Go {scenario['implementations']['go']['summary']['throughput_commands_per_second']['p50']:.0f} cmd/s, "
              f".NET {scenario['implementations']['dotnet']['summary']['throughput_commands_per_second']['p50']:.0f} cmd/s")


if __name__ == "__main__":
    main()
