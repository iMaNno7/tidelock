# E2: Reprioritize a pending payment

Add the command `{"type":"reprioritize","target":"p1","priority":"urgent"}`.
`priority` is required and accepts `urgent` or `normal`; unknown fields and
wrong types are schema errors.

- An unknown or never-routed target produces the sequencer `NOOP`, as with
  cancellation.
- A routed terminal target, or a pending target already at that priority,
  produces `noop,<id>` in its currency partition.
- Reprioritizing a pending payment updates its effective queue priority while
  preserving its original arrival sequence. Emit
  `reprioritize,<id>,<priority>` before any resulting drain events.
- A queued payment is reindexed and its sender is drained. A held payment stays
  held; its priority still affects later queue order and reserve classification.
- Reprioritization does not refund daily capacity and does not increment the
  accepted-payment cycle trigger.
- The original `pay` payload is immutable for idempotency: retries compare
  against the priority on the original command, not the current effective
  priority.

`conformance/cases/17-reprioritize-pending-payment` covers a blocked payment,
a held dependent, promotion, unchanged and terminal no-ops, an unknown target,
and a retry of the original pay command.
