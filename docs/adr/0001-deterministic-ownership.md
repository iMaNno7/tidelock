# ADR 0001: Deterministic sequencing and partition ownership

- Status: Accepted
- Date: 2026-11-26

## Context

Settlement depends on command order, global payment identifiers, logical day,
and currency-local balances. Unordered processing can change which command sees
which state and therefore change event output.

## Decision

Parse independent command lines concurrently where the runtime supports it,
but deliver parsed commands to a single ordered sequencer. The sequencer owns
global reference checks, idempotency, and logical time. It routes accepted
payments to independently owned currency partitions. A partition serializes
its own state transitions and emits deterministic streams.

## Consequences

- Worker count does not affect event bytes or digests.
- Currency partitions can process independently without sharing account state.
- A partition remains the unit for balances, dependency state, and cycle work.
- Cross-currency atomic settlement is outside the v1 model.
- C# keeps a synchronous batch runner; its concurrency responsibility is the
  thread-safe live engine and HTTP service, not parallel parsing.
