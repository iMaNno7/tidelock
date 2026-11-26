# Tidelock specification

Tidelock is a real-time gross settlement (RTGS) engine with a liquidity-saving
mechanism. This document is normative. Both implementations must produce
byte-identical event streams for the same input. Requirement identifiers
(`REQ-n`) are referenced by tests and conformance cases.

## 1. Model

- **REQ-1** Amounts are signed 64-bit integers in minor currency units. No
  floating point is used anywhere in settlement logic.
- **REQ-2** Time is logical: a business day (starting at 1) and the position of
  a command in the input. The wall clock never influences results.
- **REQ-3** A *participant* holds at most one *account* per currency. An account
  has a balance, a `creditLine` (>= 0), an `urgentReserve` (>= 0), and the limits
  `maxPayment` and `dailyCap` (0 means unlimited). Its *floor* is `-creditLine`.
- **REQ-4** Each currency is an independent *partition*. No settlement crosses
  currencies.

## 2. Input

The input is UTF-8 JSON Lines, separated by `\n`. A line containing only spaces,
tabs, or carriage returns is *blank* and is ignored. The first non-blank line is
the configuration; every following non-blank line is a command. The **line
number** is the ordinal of the line among non-blank lines: the configuration is
line 1 and the first command is line 2. Blank lines are not counted.

Configuration and command lines are each limited to 65,536 bytes, excluding the
`\n` separator. The shared limit allows the exact configuration line to be
stored as the first command-journal record.

### 2.1 Configuration

```json
{"type":"config","queuePolicy":"fifo","cycleEvery":100,"maxAmount":1000000000000,
 "maxPending":1000000,"currencies":["EUR"],
 "participants":[{"id":"A","active":true,"accounts":[
   {"currency":"EUR","balance":100,"creditLine":0,"urgentReserve":0,"maxPayment":0,"dailyCap":0}]}]}
```

(Shown wrapped; it is a single line in a file.) All fields are required.
`queuePolicy` is `fifo` or `bypass`. `1 <= maxAmount <= 10^12`.
`1 <= maxPending <= 1,000,000`. `cycleEvery` lies in `[0, 10^9]`. Currencies are
distinct, participant identifiers are distinct, and each account names a
configured currency. Opening balances
lie in `[-creditLine, 10^15]`; `creditLine`, `urgentReserve`, `maxPayment`, and
`dailyCap` lie in `[0, 10^15]`. At most 4096 participants. An invalid
configuration aborts the run; it produces no events.

### 2.2 Commands

```json
{"type":"pay","id":"p1","day":1,"currency":"EUR","from":"A","to":"B","amount":50,"priority":"normal","after":"p0"}
{"type":"pay","id":"p2","day":1,"currency":"EUR","from":"B","to":"C","amount":20,"priority":"urgent","afterAll":["p0","p1"]}
{"type":"cancel","target":"p1"}
{"type":"reprioritize","target":"p1","priority":"urgent"}
{"type":"eod","day":1}
```

For `pay`, `after` and `afterAll` are optional and mutually exclusive. Every
other pay field is required. `afterAll` contains 1–16 distinct payment IDs.
The fields shown for `cancel`, `reprioritize`, and `eod` are required for those
commands.

## 3. Validation pipeline

Stages run in this order. The first failure wins.

### Stage 1: schema (**REQ-10**)

The line must be at most 65,536 bytes of valid UTF-8 without a byte order mark,
containing exactly one JSON object with no trailing content (surrounding JSON
whitespace is allowed; comments and trailing commas are not). String escapes are
decoded before any field rule is applied, including duplicate detection. `-0` is
a valid integer equal to 0. A lone surrogate escape is an error. Unknown
fields, duplicate fields, missing fields, `null`, and wrong types are errors.
Field names are case-sensitive. Integers must be written as `-?(0|[1-9][0-9]*)`
(no fraction or exponent) and fit in 64 bits; `day` may be any such integer.
`id`, `from`, `to`, `after`, and `target` match `[A-Za-z0-9._-]{1,64}`;
every item in `afterAll` follows the same rule.
`currency` matches `[A-Z]{3}`. `priority` is `urgent` or `normal`. Failure:
sequencer event `<line>,-,SCHEMA`.

### Stage 2: reference data (**REQ-11**, `pay` only)

Each failure emits `<line>,<id>,<CODE>` on the sequencer stream, as do the
failures of stages 3 and 4. Checked in order: `UNKNOWN_CURRENCY`; then for `from` and afterwards `to`:
`UNKNOWN_PARTICIPANT`, `INACTIVE_PARTICIPANT`, `NO_ACCOUNT` (all three checks
for `from` run before any check of `to`). Failures at stages 1 and 2 leave no
trace, so a corrected command may reuse the same `id`.

### Stage 3: idempotency (**REQ-12**, `pay` only)

Payment identifiers are global and permanent. The payload is the tuple
`(day, currency, from, to, amount, priority, after, afterAll)`. `afterAll` is
canonicalized by sorting its IDs in ordinal byte order before comparison. For a
known `id`: an equal payload yields `DUPLICATE`; a different one yields
`ID_CONFLICT`. Neither changes state. Otherwise the `id` and payload are
recorded, *even if stage 4 then rejects the command*.

### Stage 4: business rules (**REQ-13**, `pay` only)

In order: `CUTOFF_PASSED` (`day` < current day), `FUTURE_DAY` (`day` > current
day), `INVALID_AMOUNT` (`amount` <= 0), `AMOUNT_TOO_LARGE` (`amount` >
`maxAmount`), `SELF_PAYMENT`. A payment that passes is *routed* to its currency
partition.

A `cancel` or `reprioritize` whose target is unknown, or was never routed,
yields sequencer event `<line>,<target>,NOOP`. An `eod` whose `day` is not the
current day yields `<line>,-,BAD_EOD`. A valid `eod` is applied to every
partition and then advances the current day by one.

All sequencer events have the form `<line>,<id or ->,<CODE>`.

### Stage 5: limits and dependencies (**REQ-14**, in the partition)

In order:

0. `PARTITION_FULL`: the partition already has `maxPending` pending payments.
1. `LIMIT_PAYMENT`: `maxPayment` > 0 and `amount` > `maxPayment`.
2. `LIMIT_DAILY`: `dailyCap` > 0 and the sender's accepted total today plus
   `amount` exceeds `dailyCap`.
3. `UNKNOWN_DEPENDENCY`: `after`, or any member of `afterAll`, names no payment
   previously routed to this partition. Check all references before checking
   whether any prerequisite failed. A payment never depends on itself or on a
   later one, so the dependency graph is acyclic by construction.
4. `DEPENDENCY_FAILED`: any prerequisite ended rejected or cancelled.

A failure emits `reject,<id>,<CODE>` and is terminal. Otherwise the payment is
*accepted*: its amount counts against the daily cap. Cancellation or later
rejection does not give the capacity back.

## 4. Settlement

- **REQ-20** A payment is pending until it reaches exactly one terminal state:
  settled, rejected, or cancelled.
- **REQ-21** A pending payment is *held* until all of its prerequisites settle.
  With no prerequisites, or after all have settled, it is *queued* in its
  sender's queue.
- **REQ-22** Queue order is: `urgent` before `normal`, then arrival order in the
  partition. A released payment keeps its original arrival position.
- **REQ-23** A queued payment is *affordable* when
  `balance(from) - amount >= floor(from) + r`, where `r` is `urgentReserve` for a
  normal payment and 0 for an urgent one.

### 4.1 Settling one payment

`settle(x)` moves the amount, removes `x` from its queue, and emits its settle
event. It then marks the receiver *dirty*. For each held payment that depends
directly on `x`, in arrival order, mark this prerequisite satisfied. Only when
all prerequisites have settled does the payment join its sender's queue, emit
`release,<id>`, and mark that sender dirty.

The dirty set is a FIFO work list without duplicates: marking a participant that
is already listed does nothing; a participant leaves the list when taken.

### 4.2 Drain (**REQ-24**)

While the dirty list is not empty, take the first participant and make one pass
over its queue:

- `fifo`: while the head is affordable, `settle` it.
- `bypass`: walk the queue in order. At each step take the first payment ordered
  strictly after the previously examined one; `settle` it if affordable.

Settlements by drain emit `settle,<id>,gross`.

### 4.3 Arrival

An accepted payment with any unsettled prerequisite emits `hold,<id>`. Otherwise
it joins its queue. If it is eligible (`fifo`: it is the head; `bypass`: always)
and affordable, it is settled and the dirty list is drained. Otherwise it emits
`queue,<id>`.

### 4.4 Cancellation (**REQ-25**)

If the routed target is pending it is removed and emits `cancel,<id>`. All its
direct and indirect dependents emit `reject,<id>,DEPENDENCY_FAILED` once in
arrival order, even when reachable through multiple prerequisite paths. The
target's sender is marked dirty and the list is drained. If the target is
terminal, the partition emits `noop,<id>`.

### 4.5 Reprioritization

`{"type":"reprioritize","target":"p1","priority":"urgent"}` requires a
valid `target` and a `priority` of `urgent` or `normal`. Unknown fields, missing
fields, and wrong types are schema errors. For a routed target, a terminal
payment or an unchanged priority emits `noop,<id>`. Otherwise update its
effective priority, preserve its original arrival sequence, and emit
`reprioritize,<id>,<priority>`. Reindex it in the pending set and, if queued, its
sender queue; then drain that sender. A held payment remains held. Reprioritizing
does not change its accepted daily-cap amount and does not increment the cycle
trigger. The original pay payload is unchanged for duplicate and ID-conflict
checks.

## 5. Liquidity-saving mechanism (gridlock resolution)

Pending payments may be unable to settle one at a time although a set of them
could settle simultaneously. An *offsetting cycle* searches for such a set.

- **REQ-30** A cycle runs after processing each `cycleEvery`-th accepted payment
  of a partition since the last count reset (`cycleEvery` = 0 disables this), and
  once at end of day. The count resets when it triggers and at end of day. Every
  run, productive or not, increments the partition's cycle number, which starts
  at 1 and never resets.

### 5.1 Selection (**REQ-31**)

Start with `S` = all pending payments, queued and held. For participant `p` let
`net(p) = balance(p) + incoming(S, p) - outgoing(S, p)`. `p` is *infeasible*
when `net(p) < floor(p) + r`, where `r` is `urgentReserve(p)` if `S` contains a
normal payment from `p` and `net(p) < balance(p)`, otherwise 0.

While any participant is infeasible: take the infeasible participant with the
smallest identifier (ordinal byte order); remove from `S` its last outgoing
payment in queue order (REQ-22, held payments included); then remove every
payment in `S` that directly or indirectly depends on a removed one. A payment
can remain in the selected set only if every one of its unsettled prerequisites
also remains in the set.

The result is closed under dependencies and leaves every account feasible.
Under `fifo`, direct tail removals preserve queue prefixes, but dependency
cascades can remove payments out of queue order, so the surviving set is not
guaranteed to be a prefix. It is a deterministic greedy heuristic, related to
the removal algorithms in the gridlock-resolution literature; it does **not**
guarantee a maximum-count or maximum-value set. Finding the maximum-value
feasible subset is NP-hard (it contains the knapsack problem).

An account may already violate its reserve (an urgent payment may consume it).
Such an account is feasible while it has no net outflow, so the empty set is
always feasible and the loop terminates.

### 5.2 Application (**REQ-32**)

If `S` is empty, nothing is emitted. Otherwise emit
`cycle,<n>,<count>,<total value>`, then `settle,<id>,cycle,<n>` for each member in
arrival order. All balances change atomically to `net`, and the members leave
their queues or the held state. Then every participant that sent or received a
member is marked dirty, in ascending identifier order. Then, for each member in
arrival order, its held dependents (necessarily outside `S`) are released as in
4.1. Finally the list is drained.

### 5.3 Cost

A conforming implementation maintains each account's pending incoming and
outgoing totals incrementally. A cycle must not rebuild them from the pending
payments or sort the surviving set. Its work is bounded by
expected `O(A + R log(A + N + 1) + S log(N + 1))`, where `A` is the number of
accounts, `N` is the number of pending payments at cycle start, `R` is the
number removed from the candidate set (including dependency cascades), and
`S` is the number settled. The `S` term includes removing survivors from the
ordered queue and pending-payment indexes. The bound is expected because the
ordered indexes are treaps.

## 6. End of day (**REQ-40**)

For each partition: run a cycle; then emit `reject,<id>,EOD_UNSETTLED` for every
pending payment in arrival order; reset daily totals and the cycle trigger count;
emit `eod,<day>`.

## 7. Canonical output and digest (**REQ-50**)

There is one *stream* of sequencer events, one per currency, and one `balances`
stream with a line `<currency>,<participant>,<balance>` for every account,
ordered by currency and participant identifier. Every line ends with `\n`.

The **dump** is, for each stream in the order `sequencer`, currencies ascending,
`balances`: a header line `# <name>` followed by the stream. The **digest** is the
lowercase hex SHA-256 of the dump with each stream's body replaced by the
lowercase hex SHA-256 of that body plus `\n`. This lets partitions hash
independently and in parallel.

- **REQ-51** The digest does not depend on the degree of parallelism.

### 7.1 Arithmetic bounds

All arithmetic is exact in signed 64 bits. With at most 4096 accounts per
currency, opening balances and credit lines of at most `10^15`, no balance can
exceed `8.192 * 10^18`. At most `10^6` pending payments of at most `10^12` bound
every pending total, cycle total, and intermediate net by a further `10^18`,
which keeps all values below `2^63 - 1`.

## 8. Journal and recovery (**REQ-60**)

The service journals commands, not effects. Because processing is deterministic,
replaying the journal reproduces the state, so a multi-payment cycle is atomic
without any additional protocol: its effects are never persisted separately.

- The service journals every non-blank command it receives, *before* validating
  it, so that replaying a journal gives the same digest as running the same lines
  as a batch.
- The journal has one exclusive process owner. A second service opening the
  same journal fails before replay or modification. Closing the owning process
  releases the operating-system lock.
- File format: the eight-byte magic `TIDEJNL1`, followed by records of
  `u32 LE length`, `u32 LE CRC-32C of payload`, `u32 LE CRC-32C of the preceding
  eight header bytes`, and `payload`. CRC-32C is Castagnoli, reflected, with
  initial value and final XOR `0xFFFFFFFF`; the check value of `123456789` is
  `0xE3069283`. The first record is the configuration line; each later record
  is one command line without its terminating newline. Record ordinals are line
  numbers.
- A command is applied and acknowledged only after its record is durable
  (`fsync`). Several records may share one `fsync` (group commit).
- On recovery, a partial final record header, an incomplete final payload, a
  final payload with a bad checksum, or a tail consisting only of zero bytes is
  truncated. A full record header with a bad header checksum, or any bad record
  followed by further data, is corruption: recovery fails and changes nothing.
- A payload is between 1 byte and 65,536 bytes.
- **REQ-61** The journal format is identical in both implementations: either one
  can recover a journal written by the other.
- **REQ-62** If a journal write or flush fails, the service stops accepting
  commands and exits (fail-stop).

An `ack` can be lost after a command became durable. The client resubmits, and
stage 3 reports `DUPLICATE`.

## 9. HTTP API

Both services expose the same contract. Bodies are JSON.

| Method and path | Success response |
|---|---|
| `POST /v1/commands` (body: one command object) | `200 {"line":n,"events":[{"stream":"sequencer","event":"..."}]}` |
| `GET /v1/payments/{id}` | `200 {"id":"...","status":"...","reason":"..."}` |
| `GET /v1/accounts/{currency}/{participant}` | `200 {"balance":n}` |
| `GET /v1/digest` | `200 {"digest":"...","lines":n}` |
| `GET /healthz` | `200 {"status":"ok"}` |

- A command that is processed returns 200 even when it is rejected: rejections
  are events. `events` lists the events the command caused, in per-stream order,
  with currencies ascending when a command (`eod`) affects several.
- A blank body or a body containing `\n` (other than one trailing newline) is
  `400`; a body over 65,536 bytes is `413`. Neither is journaled.
- `status` is `queued`, `held`, `settled`, `rejected`, or `cancelled`. `reason`
  is the rejection code and is an empty string otherwise. An identifier that
  never passed stage 2 is `404`, as is an unknown account.
- After a journal failure the service answers `503` and exits.

## 10. Invariants

- **INV-1** The sum of balances per currency never changes.
- **INV-2** No balance is ever below its floor.
- **INV-3** Every routed payment reaches at most one terminal state, and after an
  end of day, exactly one.
- **INV-4** A payment never settles before its predecessor, except within the
  same atomic cycle.
- **INV-5** After any command, no queued payment that the queue policy makes
  eligible is affordable.
