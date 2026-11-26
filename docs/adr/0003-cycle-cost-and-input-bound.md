# ADR 0003: Bound input records and cycle work

- Status: Accepted
- Date: 2026-11-26

## Context

The specification requires bounded command parsing and an output-sensitive
cycle-resolution cost. Review of the inherited text found that configuration is
also journaled, and that dependency cascades can remove FIFO queue members out
of order.

## Decision

Limit both the configuration and command lines to 65,536 bytes so the initial
configuration fits the same journal record format. Cycle resolution maintains
pending incoming and outgoing totals, removes infeasible payments with
incremental updates, and does not sort the surviving set. Its stated bound is
`O(A + R log(A + N + 1) + S log(N + 1))` expected work. FIFO tail removal
preserves a queue prefix only for direct removals; cascaded dependency removals
can create gaps.

The final ordered-index removals for the `S` survivors are also included in
the cost. Since each removal is expected `O(log N)` in the treap indexes, the
bound is expected `O(A + R log(A + N + 1) + S log(N + 1))`.

## Consequences

- A shared hand-derived conformance case exercises a dependency cascade that
  leaves a gap in an otherwise FIFO queue.
- Both language implementations enforce the same record limit and cycle
  semantics.
- Cycle selection remains a greedy heuristic rather than a globally optimal
  subset solver.
