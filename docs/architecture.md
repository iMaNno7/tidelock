# Architecture

Tidelock has two independent implementations of the same line-oriented
settlement contract. Both process commands in input order and keep each
currency's state isolated. Parsers may work concurrently; state changes remain
deterministic.

## Batch execution

```mermaid
flowchart LR
    I[UTF-8 JSONL input] --> R[Bounded line reader]
    R --> P[Parallel schema parsing]
    P --> S[Ordered sequencer]
    S -->|reference checks, IDs, logical day| S
    S -->|routed payments| C[Currency partitions]
    C -->|events and balances| O[Canonical output streams]
    O --> D[SHA-256 digest]
```

The Go pipeline dispatches parsing work to workers and returns parsed results
in command order to one sequencer. Currency partitions are independently
owned, so the sequencer can route to distinct partitions without shared account
mutations. The .NET batch runner reads a command at a time into the same
sequencing model. It is intentionally synchronous: the workload and benchmark
compare settlement implementations, not two parser schedulers.

Each partition owns account balances and limits, payment state, dependency
edges, ordered sender queues, pending totals, and cycle resolution. The shared
observable output remains byte-identical across implementations and worker
counts.

## Settlement flow

```mermaid
flowchart TD
    A[Validate payment and route] --> B{All prerequisites settled?}
    B -->|No| H[Hold payment]
    B -->|Yes| Q[Insert into sender queue]
    Q --> C{Eligible and affordable?}
    C -->|Yes| G[Gross settle]
    C -->|No| W[Remain queued]
    G --> R[Release dependents]
    R --> D[Drain dirty senders]
    D --> E{Periodic trigger or EOD?}
    E -->|Yes| X[Resolve offsetting cycle]
    E -->|No| O[Emit deterministic results]
    X --> O
```

For a payment of amount `x` sent by account `a`, gross eligibility is
`balance(a) - x >= -creditLine(a) + reserve(a)`. A normal payment uses the
account's urgent reserve; an urgent payment does not. Accepted amounts count
toward a sender's daily cap even if later cancelled or rejected.

`afterAll` adds conjunctive prerequisites to the existing single `after` form.
A dependent stays held until every prerequisite settles. Gridlock selection can
include a held dependent in a cycle only when all its unsettled prerequisites
remain selected.

A `reprioritize` command changes only the effective priority of a pending
payment. Queued payments are removed and reinserted into the queue and pending
indexes while retaining their arrival sequence; held payments stay held. A
queued payment's sender is drained after the change. The original pay payload
remains unchanged for idempotency checks.

At a cycle, the candidate set initially contains every pending payment. For
each account `p`, compute `net(p) = balance(p) + incoming(p) - outgoing(p)`.
Repeatedly choose the lexicographically smallest infeasible account, remove its
last outgoing payment in queue order, and cascade removal to dependents. The
remaining dependency-closed set is applied atomically. This is a deterministic
greedy liquidity-saving heuristic; it is not a maximum-value optimizer.

## Service and recovery

The HTTP service accepts one command per `POST /v1/commands`. Under a single
service lock it appends and flushes the command to the journal before applying
it. The journal has a versioned file header and one exclusive process owner.
Each record has little-endian length, payload CRC32C, and header CRC32C. On
restart, the process validates framing and checksums, replays commands in
order, and reproduces the deterministic state. A torn final record may be
truncated; a corrupt complete header or interior record fails closed without
modifying the journal. Go and .NET use the same format and can recover each
other's files.

The service exposes `/healthz`, `/v1/digest`, `/v1/payments/{id}`, and
`/v1/accounts/{currency}/{participant}`. It does not provide authentication,
TLS termination, replication, distributed consensus, or multi-node failover.

## Code organization

| Concern | Go | C# |
| --- | --- | --- |
| Batch parsing and execution | `go/internal/pipeline`, `go/internal/engine` | `csharp/src/Tidelock.Core/BatchRunner.cs`, `SettlementEngine.cs` |
| Durable records | `go/internal/journal` | `csharp/src/Tidelock.Core/CommandJournal.cs` |
| HTTP application | `go/internal/service` | `csharp/src/Tidelock.Core/HttpApp.cs` |
| CLI | `go/cmd/tidelock` | `csharp/src/Tidelock.Cli` |
| Contract tests | `conformance/cases` | `csharp/tests/Tidelock.Tests`, Go package tests |

The algorithms and wire contracts match. Internal data structures follow each
language's existing style; the project does not require one implementation to
mirror the other's abstractions.
