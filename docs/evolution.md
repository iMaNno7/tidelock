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
[`benchmarks.md`](benchmarks.md). Stage outcomes will be added as each
implementation and its independent fixture checks pass.
