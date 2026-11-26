# Architectural evolution experiment

The baseline stays isolated in its own Git commit. Three cumulative business
requirements are then applied to both language implementations, with one
commit per stage. The baseline conformance cases remain byte-for-byte unchanged;
each extension adds independent expected-output cases before implementation.

## Chosen requirements

The sequence was reviewed independently for realism, semantic clarity, and
comparable implementation impact.

### E1: Account-scoped queue policy

Each configured account may optionally set `queuePolicy` to `fifo` or `bypass`.
If absent, the account inherits the existing global policy. The sender account's
effective policy governs both arrival eligibility and dirty-queue draining.
Cycle selection and its removal heuristic do not change. This isolates the cost
of propagating policy configuration through admission and drain behavior.

### E2: Reprioritize a pending payment

Add `{"type":"reprioritize","target":"p1","priority":"urgent"}`.
Unknown or never-routed identifiers produce the same sequencer `NOOP` as an
unknown cancellation target. A terminal target or unchanged priority produces
the partition `noop,<id>` event. For a pending target, preserve its original
arrival sequence, update its effective queue priority, emit
`reprioritize,<id>,<priority>`, then drain its sender if it is queued. A held
payment remains held; its new priority changes ordering and cycle reserve
classification but never releases it. Reprioritization does not refund daily
capacity or increment the cycle trigger. The original `pay` payload remains
immutable for idempotency checks.

### E3: Conjunctive payment prerequisites

Keep the existing optional `after` and add optional `afterAll`, a list of 1–16
distinct payment identifiers. The two fields are mutually exclusive. Duplicate
entries are schema errors; identifier order is canonicalized ordinally for
idempotency. Every predecessor must already be routed to the same currency
partition. Validate all references before checking failed predecessors, so
`UNKNOWN_DEPENDENCY` precedes `DEPENDENCY_FAILED`. A payment is released only
after all prerequisites settle. Any rejected or cancelled prerequisite fails
the payment and its descendants once, even when a descendant is reachable from
several parents. Cycle membership remains dependency-closed: a selected child
requires every unsettled prerequisite in the selected set.

## Comparison method

For each commit, record production files/components touched, test and fixture
changes, and added/deleted lines from `git diff --numstat`. Describe structural
replacement separately rather than assigning misleading semantic line counts.
Record unchanged-workload throughput regression against the preceding stage
and a workload for the new feature. Compare type/state changes, index and
coordination changes, duplication, failure paths, and test surface. Do not rank
maintainability by LOC alone or compare cross-language cognitive-complexity
scores directly.

The benchmark host, raw samples, and limitations remain available under
[`benchmarks/results`](../benchmarks/results) and in
[`benchmarks.md`](benchmarks.md). Stage outcomes are recorded below.

## E1 results: account-scoped queue policy

The E1 commit adds an optional policy to the configured account and resolves
the effective value once during configuration parsing. Arrival eligibility and
drain dispatch consult the sender's account; gridlock selection did not change.
Omitted overrides pass every original fixture unchanged.

- Production diff: 4 files, 58 added and 27 removed lines (`git diff --numstat`).
- Test diff: 3 files, 56 added and 3 removed lines; added independent fixture
  16, and made both fixture runners discover cases instead of asserting a
  hard-coded count.
- Components changed: Go config DTO and partition; C# configuration model/parser
  and partition engine. No queue index or journal format changed.
- The account-policy stress case measured 969,790 Go and 345,841 .NET commands/s
  at p50. Its final Go and .NET digests matched.
- Across the six unchanged batch workloads, p50 throughput moved between
  -0.86% and +1.07% relative to baseline; this is within local run variation,
  with no measurable broad regression.
- Validation after E1: 46 Go tests including race, 24 .NET tests, all 16 shared
  fixtures across Go/.NET and Go worker counts, Go vet, and bidirectional journal
  recovery passed.

This extension adds no policy interface or runtime reconfiguration layer. Both
engines store one effective enum per account. The result is modest in both
languages; it illustrates configuration propagation rather than a language
advantage. See the raw [`E1 samples`](../benchmarks/results/e1-local.json) and
[`E1 throughput chart`](../benchmarks/results/batch-throughput-e1.svg).

## E2 results: reprioritize a pending payment

The command parser and sequencer now route reprioritization to the payment's
currency partition. Each implementation removes a pending payment from its
ordered indexes, changes its effective urgency, reinserts it, updates the
sender's pending-normal count, and drains only when the payment is queued. The
original pay payload stays immutable for duplicate checks, and held payments
remain held. No new strategy abstraction was needed.

- Production diff: 7 files, 87 added and 9 removed lines (`git diff --numstat`).
- Test source diff: 2 files, 76 added lines; fixture 17 adds 30 hand-derived
  input and expected-output lines.
- Components changed: Go command parsing, routing, and partition operations;
  C# command parsing, command model, payment state, and partition operations.
- Validation: 50 Go tests with race detection, Go vet, 30 .NET tests, all 17
  shared fixtures across Go workers 1 and 4 and .NET, and bidirectional journal
  recovery with identical digests.
- The 8,192-command reprioritization workload measured p50 throughput of
  1,252,312 commands/s in Go and 341,359 in .NET. P50 elapsed time was 6.53 ms
  and 23.98 ms; measured allocations were 8.25 MB and 22.70 MB. These include
  parsing, admission, and ordered-index updates for 4,096 payments and 4,096
  reprioritize commands; all remain blocked, so no cycle or gross settlement
  runs.
- Across the seven workloads shared with E1, this run's p50 throughput was
  1.6–3.1% lower for Go and 1.8–8.1% lower for .NET than the earlier E1 run.
  These are independent runs rather than a paired before/after experiment, so
  they do not isolate a code regression from host variation. The figures are
  preserved as measured and are not used to claim an E2 performance effect.

The new mutable priority updates existing ordered indexes in both codebases.
Go carries the value on its mutable payment struct; C# makes the payment's
urgency property settable. The implementation shape is close, with no new
public extension point or broad refactor. See the raw
[`E2 samples`](../benchmarks/results/e2-local.json) and
[`E2 throughput chart`](../benchmarks/results/batch-throughput-e2.svg).
