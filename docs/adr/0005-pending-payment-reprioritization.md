# ADR 0005: Reprioritize pending payments in place

- Status: Accepted
- Date: 2026-11-26

## Context

Settlement operations need to react to changing urgency without changing the
identity or original arrival order of a payment. Priority affects ordered
queues, pending-set cycle selection, and the sender's reserve classification.

## Decision

Add an explicit `reprioritize` command for routed payments. A pending payment's
effective priority may change while its original arrival sequence and pay
payload remain fixed. Remove and reinsert the payment in every priority-keyed
index, update the sender's pending-normal count, and drain the sender only when
the payment is queued. Held payments remain held. Terminal or unchanged targets
produce a partition no-op. Unknown and never-routed targets produce a sequencer
no-op.

## Consequences

- Existing ordered indexes serve the new operation; no strategy interface or
  runtime reconfiguration layer is introduced.
- Duplicate and ID-conflict checks continue to compare the original pay payload
  even after one or more reprioritization commands.
- Because the journal stores commands before applying them, replay reproduces
  reprioritization without a new journal record type.
- The same behavior is specified by a shared hand-derived fixture and tested
  in both implementations.
