# Go and C# comparison

This comparison separates local measurements from engineering observations.
It does not treat one language as the expected winner. The later evolution
stages measure how the two codebases respond to the same requirements.

## Measured on the baseline

On the recorded macOS ARM64 host, Go led all six batch workloads: its median
throughput ranged from roughly 1.5× to 7× the .NET result in these particular
inputs. For 100,000 gross payments, Go used fewer measured allocation bytes and
lower peak RSS. The localhost durable-write test went the other way by a small
margin: .NET processed 193 versus 173 commands/s at concurrency 1 and 249
versus 240 at concurrency 16. Go's measured replay startup was faster for this
1,000-command journal.

These are host- and workload-specific observations. The raw samples and their
limitations are in [`benchmarks.md`](benchmarks.md). Batch numbers include
parsing and settlement; the HTTP numbers also include local filesystem flushes,
HTTP handling, process startup, and runtime behavior.

## Engineering observations

| Dimension | Go implementation | C# implementation | What the experiment can support |
| --- | --- | --- | --- |
| Domain model | Explicit structs and enums, dense account indexes, package-local state | Records and enums for configuration/commands, classes for mutable engine state | Both provide compile-time domain types; syntax and mutability choices differ. |
| Validation errors | Returns concrete errors through parser/config boundaries | Throws typed exceptions inside parsing and converts them at the CLI/API boundary | Go makes error propagation visible at call sites; C# centralizes exceptional invalid-input flow. Both need precise boundary mapping. |
| Generic/data structure support | Standard library generics and explicit treap/index types | Generic collections plus object-oriented domain records | The required ordered index exists in project code in both; no benchmark isolates generic expressiveness. |
| Concurrency | Parallel parsing with ordered results; one owner per currency; `net/http` handlers | Synchronous batch parsing; task-based HTTP handlers and a lock-protected engine | Both serialize state changes. Go exposes worker scheduling directly; .NET's task model fits asynchronous I/O naturally. |
| Runtime efficiency | Lower batch allocation and RSS in this run; higher batch throughput | Slightly better localhost write throughput in this run; higher measured process baseline memory | Workload-specific only; runtime GC, JIT, parsing, system calls, and host all contribute. |
| Codebase evolution | E1 propagates account policy; E2 reindexes mutable priority; E3 tracks multi-parent prerequisites | The same stages update configuration records, payment state, and the existing waiter graph | Compare files, components, and diff lines stage by stage; do not infer maintainability from line count alone. |
| Extensibility and maintenance | Explicit structs and package functions keep state transitions visible; new branches must be threaded through parser, sequencer, and partition | Records, arrays, and encapsulated partition methods make state changes explicit; command behavior still crosses the same layers | All three stages reuse existing structures. No extension needed a new public strategy or graph abstraction. |
| Team and toolchain fit | Strong fit for small, explicit services and deployment with a compact runtime | Strong fit where .NET libraries, IDE/refactoring support, and existing C# teams are available | Organizational experience, integration ecosystem, and operational standards can outweigh these local results. |

## Evidence from E1

The first extension added an optional account-level enum and used the existing
queue indexes in both implementations. Four production files changed in total
across Go and C#, adding 58 lines and removing 27 by `git diff --numstat`; the
new configuration affected arrival eligibility and queue draining. No new
strategy interface, generic abstraction, or mutable shared configuration was
needed. Both implementations preserved the global fallback and rejected
invalid/null override values.

The 4,096-payment override workload ran at 969,790 Go and 345,841 .NET commands/s
at p50 on this host. The six unchanged workloads stayed within about 1.1% of
their baseline p50 throughput in either direction. This small configuration
extension did not expose a clear maintainability or extensibility difference;
the later stateful changes provide a stronger comparison.

## Evidence from E2

Reprioritization required seven production files and 87 added / 9 removed
lines across the two implementations. Both reuse their ordered queue and
pending indexes; both temporarily remove and reinsert the payment when its
effective priority changes. Go stores the mutable urgency flag on its payment
struct. C# exposes a settable property on its payment class. Neither needed a
new public policy abstraction. The conformance fixture exercises the same
queue promotion, held dependency, immutable idempotency payload, and no-op
rules in both.

On this host, the blocked 4,096-payment promotion workload ran at p50 of
1,252,312 commands/s in Go and 341,359 in .NET. This includes parser and runtime
cost and does not represent settlement throughput. Across the seven workloads
shared with the prior E1 artifact, p50 was lower by 1.6–3.1% in Go and 1.8–8.1%
in .NET. Because the two sets of samples were recorded in separate runs, this
does not isolate a reprioritization-related regression. The raw data and
methodology are in [`benchmarks.md`](benchmarks.md).

The design impact is comparable: both languages update existing state and
indexes without extending a public interface. This case shows no decisive
type-system or maintainability advantage. The next stage adds multi-parent
dependency coordination, where graph ownership and failure propagation have
more room to differ.

## Evidence from E3

Conjunctive prerequisites changed seven production files across both
implementations, adding 144 and removing 44 lines. Both reuse forward
waiter edges and add a remaining-prerequisite counter. Both mark each dependent
on first failure discovery, then emit the unique failures in arrival order.
The three shared oracles cover staggered branch completion, a child and both
parents settling in one cycle, and a diamond failure that must reject its
shared descendant exactly once.

The `afterAll` command field is a typed string array/slice in both parsers. The
Go payload struct cannot contain a slice and remain directly comparable; C#
record equality on arrays would use their object identity. Both therefore
normalize the sorted ID list to a scalar payload key. This is a concrete
language-level constraint handled with the same small representation in both
implementations; it did not require a custom equality framework.

On this host, the 4,096-payment graph with two prerequisites per dependent and
EOD cycle selection ran at p50 of 724,791 commands/s in Go and 234,579 in .NET.
P50 cycle time was 0.277 ms and 0.457 ms. Across eight workloads shared with
E2, Go throughput moved from -13.4% to +0.3%, and .NET from -7.3% to -1.2%.
The largest Go change was the 128-payment ring; these are separate runs and do
not isolate a code effect. See the raw samples and limits in
[`benchmarks.md`](benchmarks.md).

In the final durable HTTP run, .NET processed 197 commands/s at concurrency 1
and 263 at concurrency 16, versus 185 and 245 for Go, with lower observed
request latency. Go used 17–19 MB sampled RSS versus 86–87 MB for .NET and
replayed the 1,000-command journal to health in 36 ms versus 156 ms at p50.
This measures the local HTTP stack and synchronous filesystem flushes; it does
not establish production throughput or a general runtime ranking.

E3 adds similar coordination and failure-path work to both languages. Its
measured feature workload favors Go on this machine, while the modest and
unpaired codebase diff does not establish that Go or C# is easier to extend
over time. C#'s record and IDE/refactoring ecosystem can help teams with larger
domain models and established .NET practices; Go's simpler value flow and
compact runtime can fit small services and teams already fluent in Go. Which
scales better depends on whether the constraint is runtime/resource use,
business-model complexity, or the organization's existing tools and expertise.

## Interpretation rules

- Throughput, latency, CPU, memory, and allocations are measured data. The
  table's language and team-fit statements are engineering judgments.
- A “modified file” is counted from the Git diff; code additions/removals use
  `git diff --numstat`. A replacement is reported as a file/component change,
  not disguised as an exact count of semantically changed lines.
- Cognitive complexity scores are not compared directly across languages.
  Control-flow and state changes are described alongside the metrics.
- The baseline results are not a verdict about scalability. Extension results
  must include regressions on unchanged workloads and a workload that exercises
  each new requirement.
