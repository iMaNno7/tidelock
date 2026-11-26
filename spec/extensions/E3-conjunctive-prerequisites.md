# E3: Conjunctive payment prerequisites

Add an optional `afterAll` field to `pay`, containing 1–16 distinct valid
payment IDs. `after` and `afterAll` are mutually exclusive. Repeated IDs,
empty/oversized arrays, wrong types, and invalid IDs are schema errors. Before
idempotency comparison, sort `afterAll` in ordinal byte order so order-only
retries are duplicates.

- Every prerequisite must already be routed to the payment's currency
  partition. Check all prerequisite references before checking terminal
  failures; any unknown or cross-partition reference yields
  `UNKNOWN_DEPENDENCY`, even if another prerequisite has failed.
- A payment is held while any prerequisite is pending. It is released exactly
  once when all prerequisites settle. A prerequisite that is already settled
  is satisfied at admission.
- If any prerequisite is rejected or cancelled, reject the dependent and every
  transitive dependent once, in arrival order. A shared descendant in a diamond
  graph must not be retired or emitted more than once.
- The cycle selection is dependency-closed: every unsettled prerequisite of a
  selected payment must also be selected. A child and all its prerequisites
  may settle in the same cycle.

Cases 18–20 in `conformance/cases` independently check staggered branch
settlement and canonical payload identity, same-cycle settlement of a
conjunctive child, and single rejection of a shared descendant.
