# E1: Account-scoped queue policy

This amendment adds optional queue policy to each configured account while
leaving the v1 global `queuePolicy` required.

- Account `queuePolicy` accepts exactly `fifo` or `bypass`.
- If omitted, it inherits the configured global policy. `null`, wrong types,
  and unknown values invalidate the configuration.
- The sender account's effective policy governs arrival eligibility and dirty
  queue draining.
- Gridlock selection and cycle application are unchanged.
- Omitting all account overrides preserves every v1 fixture byte for byte.

`conformance/cases/16-account-queue-policy` is the independent expected-output
case. It uses two senders with different policies in the same currency
partition: the FIFO sender's affordable second payment stays queued behind its
blocked head, while the bypass sender's affordable second payment settles.
