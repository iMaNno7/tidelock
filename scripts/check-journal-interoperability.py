#!/usr/bin/env python3
"""Exercise replay in both directions using one durable journal file."""

import json
import signal
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def request(url, method="GET", body=None):
    data = None if body is None else body.encode()
    req = urllib.request.Request(url, data=data, method=method)
    if data is not None:
        req.add_header("Content-Type", "application/json")
    with urllib.request.urlopen(req, timeout=5) as response:
        return json.load(response)


def wait_ready(proc, url):
    deadline = time.monotonic() + 20
    while time.monotonic() < deadline:
        if proc.poll() is not None:
            raise RuntimeError(f"server exited ({proc.returncode}): {proc.stderr.read()}")
        try:
            if request(url + "/healthz").get("status") == "ok":
                return
        except (OSError, urllib.error.URLError):
            time.sleep(0.05)
    raise TimeoutError(f"server did not become ready at {url}")


def stop(proc, graceful=False):
    if proc.poll() is not None:
        return
    if graceful:
        proc.send_signal(signal.SIGINT)
        try:
            proc.wait(timeout=10)
            return
        except subprocess.TimeoutExpired:
            pass
    proc.terminate()
    try:
        proc.wait(timeout=10)
    except subprocess.TimeoutExpired:
        proc.kill()
        proc.wait(timeout=5)


def assert_second_owner_rejected(command, journal, port):
    proc = subprocess.Popen(
        [*command, "serve", "--journal", str(journal), "--addr", f"127.0.0.1:{port}"],
        stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
    )
    try:
        code = proc.wait(timeout=5)
    except subprocess.TimeoutExpired:
        stop(proc)
        raise AssertionError("a second process opened the journal while its owner was running")
    finally:
        if proc.stderr is not None:
            proc.stderr.close()
    if code == 0:
        raise AssertionError("a second process unexpectedly accepted the owned journal")


def main():
    with tempfile.TemporaryDirectory(prefix="tidelock-interop-") as temp:
        temp = Path(temp)
        go_bin = temp / "tidelock-go"
        dotnet_out = temp / "dotnet"
        journal = temp / "shared.journal"
        config_path = temp / "config.jsonl"
        config_path.write_text(
            '{"type":"config","queuePolicy":"fifo","cycleEvery":0,"maxAmount":1000000000000,'
            '"maxPending":1000000,"currencies":["EUR"],"participants":['
            '{"id":"A","active":true,"accounts":[{"currency":"EUR","balance":0,"creditLine":20,'
            '"urgentReserve":10,"maxPayment":0,"dailyCap":0}]},'
            '{"id":"B","active":true,"accounts":[{"currency":"EUR","balance":0,"creditLine":0,'
            '"urgentReserve":0,"maxPayment":0,"dailyCap":0}]}]}\n',
            encoding="utf-8",
        )
        subprocess.run(["go", "build", "-o", str(go_bin), "./cmd/tidelock"], cwd=ROOT / "go", check=True)
        subprocess.run(
            ["dotnet", "build", str(ROOT / "csharp/src/Tidelock.Cli/Tidelock.Cli.csproj"),
             "--configuration", "Release", "--output", str(dotnet_out)], check=True
        )

        go_port = free_port()
        go_url = f"http://127.0.0.1:{go_port}"
        go_server = subprocess.Popen(
            [str(go_bin), "serve", "-journal", str(journal), "-config", str(config_path), "-addr", f"127.0.0.1:{go_port}"],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
        )
        try:
            wait_ready(go_server, go_url)
            assert_second_owner_rejected(
                ["dotnet", str(dotnet_out / "Tidelock.Cli.dll")], journal, free_port()
            )
            request(go_url + "/v1/commands", "POST",
                    '{"type":"pay","id":"p1","day":1,"currency":"EUR","from":"A","to":"B","amount":20,"priority":"normal"}')
            request(go_url + "/v1/commands", "POST",
                    '{"type":"reprioritize","target":"p1","priority":"urgent"}')
            request(go_url + "/v1/commands", "POST",
                    '{"type":"pay","id":"p2","day":1,"currency":"EUR","from":"B","to":"A","amount":30,"priority":"normal"}')
            request(go_url + "/v1/commands", "POST",
                    '{"type":"pay","id":"p3","day":1,"currency":"EUR","from":"A","to":"B","amount":5,"priority":"normal","afterAll":["p2","p1"]}')
            go_digest = request(go_url + "/v1/digest")
        finally:
            stop(go_server)

        dotnet_port = free_port()
        dotnet_url = f"http://127.0.0.1:{dotnet_port}"
        dotnet_server = subprocess.Popen(
            ["dotnet", str(dotnet_out / "Tidelock.Cli.dll"), "serve", "--journal", str(journal),
             "--addr", f"127.0.0.1:{dotnet_port}"],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
        )
        try:
            wait_ready(dotnet_server, dotnet_url)
            assert_second_owner_rejected([str(go_bin)], journal, free_port())
            replayed = request(dotnet_url + "/v1/digest")
            if replayed != go_digest:
                raise AssertionError(f".NET replay differs from Go: {replayed} != {go_digest}")
            request(dotnet_url + "/v1/commands", "POST",
                    '{"type":"pay","id":"p4","day":1,"currency":"EUR","from":"A","to":"B","amount":5,"priority":"normal"}')
            dotnet_digest = request(dotnet_url + "/v1/digest")
        finally:
            stop(dotnet_server, graceful=True)

        go_port = free_port()
        go_url = f"http://127.0.0.1:{go_port}"
        go_server = subprocess.Popen(
            [str(go_bin), "serve", "-journal", str(journal), "-addr", f"127.0.0.1:{go_port}"],
            stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
        )
        try:
            wait_ready(go_server, go_url)
            replayed = request(go_url + "/v1/digest")
            if replayed != dotnet_digest:
                raise AssertionError(f"Go replay differs from .NET: {replayed} != {dotnet_digest}")
        finally:
            stop(go_server)

        print("Go and .NET recovered each other's journals with identical digests.")


if __name__ == "__main__":
    main()
