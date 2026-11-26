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
python3 scripts/benchmark.py --iterations 100 --output benchmarks/results/e2-local.json
python3 scripts/benchmark.py --iterations 100 --output benchmarks/results/e3-local.json
python3 scripts/benchmark-http.py --output benchmarks/results/http-e3-local.json
python3 scripts/render-benchmark-chart.py
python3 scripts/render-benchmark-chart.py --input benchmarks/results/e1-local.json --output benchmarks/results/batch-throughput-e1.svg
python3 scripts/render-benchmark-chart.py --input benchmarks/results/e2-local.json --output benchmarks/results/batch-throughput-e2.svg
python3 scripts/render-benchmark-chart.py --input benchmarks/results/e3-local.json --output benchmarks/results/batch-throughput-e3.svg
```

The first script builds both release executables and runs the same JSONL input
bytes through each implementation. It includes gross settlement at 10,000 and
100,000 payments, an offsetting ring at 128, 4,096, and 16,384 payments, and a
4,096-payment dependency chain, a 4,096-payment account-policy workload, a
4,096-payment reprioritization workload that first queues blocked payments and
then promotes them, and a 4,096-payment conjunctive-prerequisite graph with
two parents per dependent followed by EOD cycle resolution. It reports runtime,
wall time, process CPU time, bytes allocated during each measured batch,
post-run heap size, peak RSS, gross/netted counts, and cycle time. Each
scenario includes a warm-up and checks that the final Go and .NET digests agree.
Go parser workers are fixed at one for the direct runtime comparison; separate
conformance checks compare worker counts.

The second script posts 1,000 durable commands at concurrency 1 and 16 to each
service, records client-observed P50/P95/P99 latency and throughput, asserts
the resulting balances, and times five restarts from the resulting journal.
It samples each server's CPU percentage and RSS every 50 ms. These samples are
approximate and are not allocation counters. The same command set is used by
both implementations, though concurrent arrival order is scheduler-dependent;
the commands commute and the final financial balances are checked.

The raw JSON files record the host and samples. The SVG chart is derived from
the batch JSON using only the Python standard library. The scripts intentionally
do not tune runtimes, exclude collection pauses, or draw conclusions about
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

The baseline durable HTTP run used 1,000 commands per workload and a
114,311-byte journal. Request latencies are milliseconds; CPU and RSS are
50 ms process samples:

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

After E3, the same HTTP workload and host were measured again. It used 1,000
durable commands at concurrency 1 and 16, a 114,311-byte journal, and five
replay restarts. This captures the completed parser and engine but uses the same
simple commutative pay workload, not `reprioritize` or `afterAll` commands.

| Implementation / concurrency | Throughput, commands/s | P50 / P95 / P99 latency | Mean sampled CPU | Peak sampled RSS |
| --- | ---: | ---: | ---: | ---: |
| Go / 1 | 185 | 5.03 / 7.66 / 11.11 ms | 6.0% | 17.4 MB |
| .NET / 1 | 197 | 4.98 / 6.61 / 8.95 ms | 29.7% | 86.7 MB |
| Go / 16 | 245 | 65.89 / 74.93 / 78.22 ms | 8.8% | 18.6 MB |
| .NET / 16 | 263 | 60.08 / 70.10 / 73.08 ms | 33.0% | 86.2 MB |

Replay startup to `/healthz` was 36.23/39.55/39.55 ms for Go and
156.42/162.67/162.67 ms for .NET at P50/P95/P99. This benchmark samples CPU and
RSS every 50 ms and is coarse for startup; its 1,000-request latency percentiles
are client-observed. Raw samples are in
[`http-e3-local.json`](../benchmarks/results/http-e3-local.json).

In the baseline run, Go led the batch workloads and replay startup, while .NET
was slightly faster in localhost durable writes. The small set of workloads, host,
and runtime startup behavior limit these observations; see the cross-dimension
discussion in [`language-comparison.md`](language-comparison.md).

The E1 run adds the `account-policy-4096` workload: the sender overrides global
FIFO with bypass, queues a blocked large payment, settles affordable small
payments, then resolves the remaining gridlock at EOD. Median throughput was
969,790 Go and 345,841 .NET commands/s. The E1 chart and all raw samples are in
[`batch-throughput-e1.svg`](../benchmarks/results/batch-throughput-e1.svg) and
[`e1-local.json`](../benchmarks/results/e1-local.json).

E2 adds `reprioritize-4096`: 4,096 blocked queued payments are promoted to
urgent while remaining blocked, isolating queue and pending-index updates from
settlement. The workload processes 8,192 commands; its p50 results were:

| Implementation | Throughput | Elapsed | Allocated bytes | Peak RSS |
| --- | ---: | ---: | ---: | ---: |
| Go | 1,252,312 commands/s | 6.53 ms | 8.25 MB | 22.9 MB |
| .NET | 341,359 commands/s | 23.98 ms | 22.70 MB | 78.5 MB |

These are whole-process batch measurements for this input. All 4,096 payments
remain blocked; no cycle or gross settlement runs. Against the earlier E1 raw
run, p50 throughput across the seven shared workloads moved by -1.6% to -3.1%
for Go and -1.8% to -8.1% for .NET. The runs were not paired, so this cross-run
difference does not identify a code regression. All samples and host details
are in [`e2-local.json`](../benchmarks/results/e2-local.json), with the chart at
[`batch-throughput-e2.svg`](../benchmarks/results/batch-throughput-e2.svg).

E3 adds `multi-prerequisite-4096`: a 4,096-payment DAG whose dependent payments
each name two earlier IDs in `afterAll`, followed by EOD cycle selection. The
cycle removes the one-way pending graph, after which EOD rejects the remaining
payments. The workload processes 4,097 commands; its p50 results were:

| Implementation | Throughput | Elapsed | Cycle time | Allocated bytes | Peak RSS |
| --- | ---: | ---: | ---: | ---: | ---: |
| Go | 724,791 commands/s | 5.65 ms | 0.277 ms | 7.64 MB | 23.09 MB |
| .NET | 234,579 commands/s | 17.46 ms | 0.457 ms | 20.24 MB | 78.27 MB |

These are whole-process batch measurements for this generated graph. Across
the eight workloads shared with E2, p50 throughput moved by -13.4% to +0.3%
for Go and -7.3% to -1.2% for .NET; these were separate runs and do not isolate
an E3 effect. Raw samples are in
[`e3-local.json`](../benchmarks/results/e3-local.json), and the chart is in
[`batch-throughput-e3.svg`](../benchmarks/results/batch-throughput-e3.svg).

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
