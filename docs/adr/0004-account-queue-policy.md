# ADR 0004: Resolve queue policy per sender account

- Status: Accepted
- Date: 2026-11-26

## Context

Participants may need different liquidity queue behavior in the same currency
partition. A single global policy makes that configuration impossible, while
adding another settlement strategy would change cycle semantics unnecessarily.

## Decision

Allow an account to override the required global `queuePolicy`. When omitted,
the parsed account stores the inherited effective policy. Arrival eligibility
and dirty-queue draining consult the sender account's effective policy. Cycle
selection is unchanged.

## Consequences

- Existing v1 inputs keep their previous output.
- Runtime queue processing reads one resolved enum without repeatedly applying
  fallback logic.
- Policy is fixed for a run; dynamic configuration is not introduced.
- The same partition can contain FIFO and bypass senders.
