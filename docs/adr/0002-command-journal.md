# ADR 0002: Append-before-apply command journal

- Status: Accepted
- Date: 2026-11-26

## Context

The service must recover the exact deterministic state after a process failure.
Persisting individual settlement effects would require multi-record atomic
transactions, especially for cycle settlement. A second process must not open
the same journal and overwrite records after an acknowledged command.

## Decision

Persist accepted HTTP command bodies as framed records in a versioned journal
with an exclusive OS lock, little-endian length, payload CRC32C, and header
CRC32C. Flush each record before applying it. On startup, validate and replay
records in order. A torn trailing record is truncated; a complete corrupt
header or interior record fails closed without changing the file.

## Consequences

- Replay reconstructs gross settlement, cancellations, reprioritization,
  dependency releases, and cycle effects from their commands.
- Go and .NET share the framing and checksum format and can replay each other's
  journals.
- Only one service process can own a journal at a time. Linux and macOS use a
  cross-language advisory lock; Windows uses a file lock in Go and exclusive
  file sharing in .NET.
- Each command incurs synchronous durable-write latency.
- The journal is a single-writer local file, not a replicated log or a backup
  strategy.
