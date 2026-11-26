# ADR 0006: Conjunctive payment prerequisites

- Status: Accepted
- Date: 2026-11-26

## Context

Some payments may proceed only after several upstream settlements complete.
Each prerequisite must constrain release, cancellation propagation, and the
dependency-closed candidate set for gridlock resolution.

## Decision

Add optional `afterAll` with 1–16 distinct IDs, exclusive with `after`. Sort
the IDs in ordinal order for idempotency. Resolve every reference before
checking whether any predecessor has failed. For an accepted payment, count
only unsettled prerequisites and add the dependent to each prerequisite's
existing arrival-ordered waiter list. Each settlement decrements that count;
release occurs exactly when it reaches zero. Failure traversal marks a dependent
when first discovered, then emits failures in arrival order. Cycle exclusion
continues through waiter edges and uses the existing per-cycle removal marker
to avoid revisiting shared descendants.

## Consequences

- One-parent and multi-parent payments share the same held/queued states and
  waiter structure; no graph service or reverse-edge abstraction is added.
- A dependency child and all unsettled prerequisites can settle atomically in
  one cycle.
- Cross-partition and unknown prerequisites produce `UNKNOWN_DEPENDENCY` before
  any `DEPENDENCY_FAILED` result.
- Canonical sorting makes list order irrelevant to payment identity.
- Diamond, simultaneous-cycle, and deduplicated-failure cases are independent
  shared conformance oracles.
