# Validation and benchmarks

## Validation

The required CI checks build and test both implementations, run Go with the
race detector, vet the Go packages, compare every shared expected-output file
with Go worker counts of one and four and with .NET, and exchange a journal
between the two HTTP services.

The tests include fixed boundary cases, seeded randomized command sequences,
concurrent engine/API calls, integer and day limits, cycle invariants, and
journal replay, corruption, and write-failure recovery. The checked-in
conformance outputs are hand-derived from `spec/SPEC.md`; validation scripts
compare them without regenerating expected output.

## Reproduce local measurements

From the repository root:

```sh
python3 scripts/benchmark.py --iterations 100 --output benchmarks/results/baseline-local.json
python3 scripts/benchmark.py --iterations 100 --output benchmarks/results/e1-local.json
python3 scripts/benchmark-http.py
python3 scripts/render-benchmark-chart.py
python3 scripts/render-benchmark-chart.py --input benchmarks/results/e1-local.json --output benchmarks/results/batch-throughput-e1.svg
```

The first script builds both release executables and runs the same JSONL input
bytes through each implementation. It includes gross settlement at 10,000 and
100,000 payments, an offsetting ring at 128, 4,096, and 16,384 payments, and a
4,096-payment dependency chain. After E1 it also runs a 4,096-payment
account-policy workload. It reports runtime, wall time, process CPU
time, bytes allocated during each measured batch, post-run heap size, peak RSS,
gross/netted counts, and cycle time. Each scenario includes a warm-up and
checks that the final Go and .NET digests agree. Go parser workers are fixed at
one for the direct runtime comparison; separate conformance checks compare
worker counts.

The second script posts 1,000 durable commands at concurrency 1 and 16 to each
service, records client-observed P50/P95/P99 latency and throughput, asserts
the resulting balances, and times five restarts from the resulting journal.
It samples each server's CPU percentage and RSS every 50 ms. These samples are
approximate and are not allocation counters. The same command set is used by
both implementations, though concurrent arrival order is scheduler-dependent;
the commands commute and the final financial balances are checked.

Both raw JSON files record the host and samples. The SVG chart is derived from
the batch JSON using only the Python standard library. The scripts intentionally do
not tune runtimes, exclude collection pauses, or draw conclusions about
production deployment. Use them on the same otherwise-idle machine for a
repeatable comparison. `P95` and `P99` in the batch report use 100 full-run
repetitions; `P99` is the highest observed sample, not a claim about a stable
production tail. Per-request HTTP percentiles use 1,000 observations per
workload.

## Baseline results

Measured on 2026-11-26 on macOS 27.2.1, ARM64, 10 logical CPUs, Go 1.27.1,
.NET SDK 10.0.403, and Docker 29.9.2. The host was not a controlled benchmark
machine; results describe this run only.

![Median batch throughput on the local host](../benchmarks/results/batch-throughput.svg)

Median batch throughput, in commands per second (the raw file contains P50,
P95, and P99 for every implementation and workload):

| Workload | Go | .NET | Cycle time Go / .NET, p50 |
| --- | ---: | ---: | ---: |
| Gross, 10,000 payments | 1,207,979 | 369,797 | — |
| Gross, 100,000 payments | 1,291,564 | 321,493 | — |
| Offsetting ring, 128 payments | 552,955 | 78,410 | 0.007 / 0.062 ms |
| Offsetting ring, 4,096 payments | 924,179 | 309,100 | 0.413 / 0.962 ms |
| Offsetting ring, 16,384 payments | 1,014,742 | 262,074 | 1.862 / 5.931 ms |
| Dependency chain, 4,096 payments | 854,098 | 306,829 | 0.329 / 0.756 ms |

For the 100,000-payment gross workload, Go's median was 77.4 ms versus 311.1
ms for .NET. Measured allocation deltas were 105.2 MB and 383.2 MB, peak RSS
was 92.1 MB and 134.8 MB, and process CPU time was 192.2 ms and 311.1 ms,
respectively. These are whole-process/runtime observations for this exact input;
they do not establish an inherent language limit.

The durable HTTP run used 1,000 commands per workload and a 114,311-byte
journal. Request latencies are milliseconds; CPU and RSS are 50 ms process
samples:

| Implementation / concurrency | Throughput, commands/s | P50 / P95 / P99 latency | Mean sampled CPU | Peak sampled RSS |
| --- | ---: | ---: | ---: | ---: |
| Go / 1 | 173 | 5.37 / 8.78 / 12.46 ms | 6.1% | 18.1 MB |
| .NET / 1 | 193 | 4.98 / 7.08 / 10.12 ms | 27.8% | 87.0 MB |
| Go / 16 | 240 | 66.03 / 77.94 / 91.83 ms | 7.5% | 18.8 MB |
| .NET / 16 | 249 | 64.01 / 75.09 / 82.60 ms | 29.6% | 87.1 MB |

Journal replay startup to `/healthz` was 41.95/46.43/46.43 ms for Go and
157.74/164.78/164.78 ms for .NET at P50/P95/P99 across five restarts. The
short replay interval gives coarse CPU samples. The full CPU, memory, and
replay samples are in
[`http-local.json`](../benchmarks/results/http-local.json).

In this run Go led the batch workloads and replay startup, while .NET was
slightly faster in localhost durable writes. The small set of workloads, host,
and runtime startup behavior limit these observations; see the cross-dimension
discussion in [`language-comparison.md`](language-comparison.md).

The E1 run adds the `account-policy-4096` workload: the sender overrides global
FIFO with bypass, queues a blocked large payment, settles affordable small
payments, then resolves the remaining gridlock at EOD. Median throughput was
969,790 Go and 345,841 .NET commands/s. The E1 chart and all raw samples are in
[`batch-throughput-e1.svg`](../benchmarks/results/batch-throughput-e1.svg) and
[`e1-local.json`](../benchmarks/results/e1-local.json).

## Limits of interpretation

- The batch CLI keeps parsing and settlement behavior comparable, but Go uses
  parallel schema parsing while .NET's batch reader is synchronous. Worker
  count is one in the direct benchmark to reduce this difference; throughput
  numbers still include each implementation's parser and runtime.
- A single local host, filesystem, and runtime configuration cannot predict
  another machine or production service. Journal latency depends on filesystem
  flush behavior.
- RSS and allocation counters cover different runtime internals and should be
  read alongside, not substituted for, throughput and latency.
- The HTTP test uses localhost and a small commutative payment workload. It is
  not a network, failure-domain, or high availability test.
- No result is evidence of real-money production readiness. Authentication,
  TLS termination, replicated storage, operational controls, and external
  financial-system certification are out of scope.
