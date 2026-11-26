#!/usr/bin/env python3
"""Measure durable HTTP command latency and journal replay for both servers."""

import argparse
import concurrent.futures
import json
import math
import platform
import signal
import socket
import subprocess
import tempfile
import threading
import time
import urllib.request
from datetime import datetime, timezone
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def percentile(values, p):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(p * len(ordered)) - 1)]


def summarize(latencies):
    return {f"p{int(p * 100)}_ns": percentile(latencies, p) for p in (.50, .95, .99)}


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def request(url, method="GET", body=None):
    encoded = None if body is None else body.encode()
    request = urllib.request.Request(url, data=encoded, method=method)
    if encoded is not None:
        request.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(request, timeout=20) as response:
        return json.load(response)


class ProcessSampler:
    def __init__(self, pid):
        self.pid = pid
        self.values = []
        self.stop = threading.Event()
        self.thread = threading.Thread(target=self._sample, daemon=True)

    def _sample(self):
        while not self.stop.is_set():
            self.capture()
            self.stop.wait(.05)

    def capture(self):
        result = subprocess.run(["ps", "-o", "%cpu=", "-o", "rss=", "-p", str(self.pid)],
                                capture_output=True, text=True, check=False)
        parts = result.stdout.split()
        if len(parts) >= 2:
            try:
                self.values.append((float(parts[0]), int(parts[1]) * 1024))
            except ValueError:
                pass

    def start(self):
        self.thread.start()

    def finish(self):
        self.capture()
        self.stop.set()
        self.thread.join()
        return {
            "samples": len(self.values),
            "mean_cpu_percent": sum(x[0] for x in self.values) / len(self.values) if self.values else None,
            "peak_sampled_rss_bytes": max((x[1] for x in self.values), default=None),
            "sampling_interval_ms": 50,
        }


def wait_ready(process, url):
    deadline = time.monotonic() + 30
    while time.monotonic() < deadline:
        if process.poll() is not None:
            raise RuntimeError(f"server exited ({process.returncode}): {process.stderr.read()}")
        try:
            if request(url + "/healthz").get("status") == "ok":
                return
        except OSError:
            pass
        time.sleep(.025)
    raise TimeoutError(f"server did not start at {url}")


def stop_server(process):
    if process.poll() is not None:
        return
    process.send_signal(signal.SIGINT)
    try:
        process.wait(timeout=10)
    except subprocess.TimeoutExpired:
        process.terminate()
        process.wait(timeout=5)


def start_server(command, journal, config, port):
    args = [*command, "serve", "--journal", str(journal), "--addr", f"127.0.0.1:{port}"]
    if config is not None:
        args.extend(["--config", str(config)])
    process = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True)
    sampler = ProcessSampler(process.pid)
    sampler.start()
    url = f"http://127.0.0.1:{port}"
    started = time.perf_counter_ns()
    try:
        wait_ready(process, url)
        sampler.capture()
        return process, url, time.perf_counter_ns() - started, sampler
    except Exception:
        sampler.finish()
        stop_server(process)
        raise


def measure_writes(command, config_path, directory, concurrency, count):
    journal = directory / f"{Path(command[0]).name}-{concurrency}.journal"
    port = free_port()
    process, url, startup_ns, sampler = start_server(command, journal, config_path, port)
    bodies = [json.dumps({"type": "pay", "id": f"h{i}", "day": 1, "currency": "EUR",
                          "from": "A", "to": "B", "amount": 1, "priority": "normal"},
                         separators=(",", ":")) for i in range(count)]

    def post(body):
        started = time.perf_counter_ns()
        response = request(url + "/v1/commands", "POST", body)
        if response.get("line") is None:
            raise AssertionError(f"unexpected command response {response}")
        return time.perf_counter_ns() - started

    try:
        whole_start = time.perf_counter_ns()
        with concurrent.futures.ThreadPoolExecutor(max_workers=concurrency) as executor:
            latencies = list(executor.map(post, bodies))
        elapsed_ns = time.perf_counter_ns() - whole_start
        account_a = request(url + "/v1/accounts/EUR/A")
        account_b = request(url + "/v1/accounts/EUR/B")
        digest = request(url + "/v1/digest")
        if account_a.get("balance") != 0 or account_b.get("balance") != count:
            raise AssertionError(f"settlement balances differ: A={account_a} B={account_b}")
        resources = sampler.finish()
    finally:
        stop_server(process)
    return {
        "concurrency": concurrency,
        "commands": count,
        "startup_to_healthz_ns": startup_ns,
        "elapsed_ns": elapsed_ns,
        "throughput_commands_per_second": count * 1e9 / elapsed_ns,
        "latency": summarize(latencies),
        "resources": resources,
        "journal_bytes": journal.stat().st_size,
        "digest": digest["digest"],
    }, journal


def measure_replay(command, journal, repeats):
    samples = []
    resource_samples = []
    for _ in range(repeats):
        process, url, elapsed_ns, sampler = start_server(command, journal, None, free_port())
        try:
            digest = request(url + "/v1/digest")
            samples.append(elapsed_ns)
            resource_samples.append(sampler.finish())
        finally:
            stop_server(process)
    return {
        "restarts": repeats,
        "journal_bytes": journal.stat().st_size,
        "startup_to_healthz_ns": summarize(samples),
        "resources": resource_samples,
        "digest": digest["digest"],
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--output", type=Path, default=ROOT / "benchmarks/results/http-local.json")
    args = parser.parse_args()
    count = 1000
    concurrency_levels = (1, 16)
    replay_repeats = 5
    with tempfile.TemporaryDirectory(prefix="tidelock-http-bench-") as temp:
        directory = Path(temp)
        config_path = directory / "config.jsonl"
        config_path.write_text(
            '{"type":"config","queuePolicy":"fifo","cycleEvery":0,"maxAmount":1000000000000,'
            '"maxPending":1000000,"currencies":["EUR"],"participants":['
            '{"id":"A","active":true,"accounts":[{"currency":"EUR","balance":1000,"creditLine":0,'
            '"urgentReserve":0,"maxPayment":0,"dailyCap":0}]},'
            '{"id":"B","active":true,"accounts":[{"currency":"EUR","balance":0,"creditLine":0,'
            '"urgentReserve":0,"maxPayment":0,"dailyCap":0}]}]}\n', encoding="utf-8")
        go_bin = directory / "tidelock-go"
        dotnet_out = directory / "dotnet"
        subprocess.run(["go", "build", "-o", str(go_bin), "./cmd/tidelock"], cwd=ROOT / "go", check=True)
        subprocess.run(["dotnet", "build", str(ROOT / "csharp/src/Tidelock.Cli/Tidelock.Cli.csproj"),
                        "--configuration", "Release", "--output", str(dotnet_out)], check=True)
        commands = {
            "go": [str(go_bin)],
            "dotnet": ["dotnet", str(dotnet_out / "Tidelock.Cli.dll")],
        }
        output = {
            "measured_at_utc": datetime.now(timezone.utc).isoformat(),
            "host": {"platform": platform.platform(), "processor": platform.processor()},
            "method": {
                "commands_per_write_scenario": count,
                "concurrency_levels": concurrency_levels,
                "replay_restarts": replay_repeats,
                "request": "one durable POST /v1/commands per payment; each implementation gets the same command set",
                "latency": "client-observed wall-clock request duration; nearest-rank P50/P95/P99",
                "cpu_memory": "ps process snapshots every 50 ms; mean sampled CPU and peak sampled RSS, not allocation counters",
                "replay": "process start until /healthz succeeds with the existing journal; five restarts",
                "limitation": "Concurrent arrival order is scheduler-dependent; the workload is commutative and final balances are asserted.",
            },
            "implementations": {},
        }
        for name, command in commands.items():
            measurements = []
            journals = []
            for concurrency in concurrency_levels:
                result, journal = measure_writes(command, config_path, directory, concurrency, count)
                measurements.append(result)
                journals.append(journal)
            replay = measure_replay(command, journals[-1], replay_repeats)
            if replay["digest"] != measurements[-1]["digest"]:
                raise AssertionError(f"{name} digest changed after journal replay")
            output["implementations"][name] = {"writes": measurements, "replay": replay}

    out_path = args.output
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps(output, indent=2) + "\n", encoding="utf-8")
    print(f"Wrote raw measurements to {out_path}")
    for name, report in output["implementations"].items():
        for write in report["writes"]:
            print(f"{name} concurrency={write['concurrency']}: {write['throughput_commands_per_second']:.0f} commands/s, "
                  f"P50/P95/P99={write['latency']['p50_ns']}/{write['latency']['p95_ns']}/{write['latency']['p99_ns']} ns")
        print(f"{name} replay P50/P95/P99: {report['replay']['startup_to_healthz_ns']['p50_ns']}/"
              f"{report['replay']['startup_to_healthz_ns']['p95_ns']}/"
              f"{report['replay']['startup_to_healthz_ns']['p99_ns']} ns")


if __name__ == "__main__":
    main()
