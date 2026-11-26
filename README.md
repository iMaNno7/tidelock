# Tidelock

[![CI](https://github.com/iMaNno7/tidelock/actions/workflows/ci.yml/badge.svg)](https://github.com/iMaNno7/tidelock/actions/workflows/ci.yml)

Tidelock is a deterministic real-time gross settlement (RTGS) engine with a
liquidity-saving gridlock resolver. The same business contract is implemented
independently in Go and C#/.NET, with shared hand-derived conformance fixtures,
a durable command journal, and an HTTP service.

## The problem

Banks exchange payments throughout a settlement day. Each payment settles
immediately when the sender has sufficient funds or credit. A payment can
remain queued when liquidity is short, even when a group of offsetting payments
could settle together. Tidelock models those constraints, payment dependencies,
per-account limits, reprioritization, cancellations, day cutoffs, and
deterministic recovery.

Amounts are integer minor units; the engine never uses floating point. Time is
logical and command ordered. Currency partitions cannot transfer value between
each other. The contract and all event codes are specified in
[`spec/SPEC.md`](spec/SPEC.md).

## Settlement and gridlock resolution

For sender account `a`, payment amount `x` is gross-affordable when
`balance(a) - x >= -creditLine(a) + reserve(a)`. Normal payments respect the
urgent reserve; urgent payments may use it. Queues order urgent payments before
normal ones and then preserve arrival order.

When a cycle run is due, the engine starts with every pending payment and
computes each participant's net balance if that set settled. It repeatedly
chooses the lowest-identifier infeasible participant, removes its last outgoing
payment in queue order, and removes dependent payments. The remaining
dependency-closed set settles atomically. This deterministic greedy heuristic
improves liquidity use; it does not claim to find the largest or most valuable
possible set. See [the architecture and algorithm notes](docs/architecture.md).

```mermaid
flowchart LR
    P[Pending gross payments] --> N[Compute candidate net balances]
    N --> F{Any account below floor or reserve?}
    F -->|Yes| R[Remove last outgoing payment]
    R --> C[Remove dependent payments]
    C --> N
    F -->|No| S[Settle surviving set atomically]
    S --> D[Drain newly affordable queues]
```

## Implementations

| | Go | C#/.NET |
| --- | --- | --- |
| Runtime | Go 1.27+ | .NET 10 |
| Parsing | Bounded line reader and parallel schema parsing, ordered sequencer | Bounded streaming batch reader and ordered sequencer |
| Settlement | Currency partitions, indexed pending payments, deterministic drain and cycle selection | Currency partitions, typed domain records, ordered indexes and deterministic drain/cycle selection |
| Recovery | CRC32C append-only command journal | Same cross-language CRC32C command journal |
| Interfaces | Batch CLI and HTTP service | Batch CLI and HTTP service |

The implementation details are idiomatic to each language; the contract,
fixtures, canonical output, and journal format are shared.

## Build and run

Requirements: Go 1.27 or newer and .NET SDK 10. A local NuGet source is pinned
in [`NuGet.Config`](NuGet.Config).

```sh
go test -race ./...
go vet ./...
dotnet test csharp/Tidelock.slnx --configuration Release
bash scripts/check-cross-language.sh
python3 scripts/check-journal-interoperability.py
```

Run the Go CLI from `go/`, or the .NET CLI from the repository root:

```sh
go run ./cmd/tidelock run -in ../conformance/cases/05-ring-gridlock/input.jsonl
dotnet run --project csharp/src/Tidelock.Cli -- run --in conformance/cases/05-ring-gridlock/input.jsonl
```

Use `run --digest` (Go: `-digest`) to emit only the canonical SHA-256 digest.
`serve` accepts a journal path and, for a new journal, a one-line config file.
Its default listener is `127.0.0.1:8080`. The API contract is summarized in
[the architecture guide](docs/architecture.md).

## Docker

Build either implementation from the repository root:

```sh
docker build --target go -t tidelock:go .
docker build --target dotnet -t tidelock:dotnet .
```

Both images run the CLI. Mount a config and persistent journal directory, then
pass `serve --addr 0.0.0.0:8080 --config /data/config.jsonl --journal /data/rtgs.journal`.
Protect the listener at the deployment boundary; the sample service does not
implement authentication or TLS.

## Validation

The 17 shared fixtures are independent expected-output files, hand-derived
from the specification. CI compares exact output from both implementations,
including Go runs with one and four parser workers. Tests also cover randomized
settlement invariants, API concurrency, line/parser boundaries, financial
limits, journal corruption and tail recovery, and bidirectional Go/.NET replay.

See [validation and benchmark methodology](docs/benchmarks.md) for the recorded
local environment, raw measurements, workload definitions, and limitations.
Results are measurements from this development host, not a production capacity
claim.

## Architectural evolution

After the baseline, the project adds the same three increasingly complex
requirements to both implementations: account-scoped queue policy, journaled
reprioritization, and multiple AND prerequisites. Each step has a separate
commit, new shared cases, and a recorded impact analysis. See
[`docs/evolution.md`](docs/evolution.md) for the comparison method and results.

## License

MIT. See [`LICENSE`](LICENSE).
