# Verify a Caller Contract

Trace the operation from admission through final release.

## Focused Checks

Run the relevant cases from the module root on [native Linux 6.18+ with Go 1.27+](../SETUP.md).

```sh
go test -count=1 -run '^(TestFileWriteRead|TestBatchedNops|TestCompletionBatchErrors)$' ./examples
go test -count=1 -run '^(TestCQPendingTracksPartialDrain|TestListenerAutomaticRetry)$' .
```

The examples check [file I/O](../examples/file_io_test.go#L30), [one completion per admitted ID](../examples/file_io_test.go#L282) and [a failed read alongside two successful NOPs](../examples/completion_test.go#L32). The package tests check that [zero-length destinations preserve queued entries](../cq_pending_linux_test.go#L19) and [each callback runs once when BIND or LISTEN needs a retry](../listener_auto_test.go#L368).

## Read Sources

Read the selected `iox` outcome contract. Trace the operation and its consumers in each [owning package](boundary/integration.md). Check kernel behavior against the applicable [ABI, implementation and capabilities](references.md).

Use published modules. Record versions or commits, local edits, compiler flags, architecture and kernel capabilities. Reuse evidence only for matching sources and assumptions.

## Design and Review

Identify input domains before narrowing, accepted prefixes, pending work, borrowed intervals, owners and release conditions. Trace positive progress, failures, request liveness and protocol state independently. [Core contracts](core.md)

Preserve the contract when simplifying state, retry or lifecycle transitions. Changes to failed-CAS retries or contention backoff require evidence about ownership, publication, lock scope and measured cost. Serialization alone is insufficient.

Test failed guards, exhausted capacity, unavailable features, partial admission, cancellation races and teardown. Use the [encoding](boundary/encoding.md), [resource](boundary/resources.md) and recipe cases.

When combining [runtime roles](runtime/INDEX.md), vary one condition at a time. Check socket bytes and peer receipt counts independently.

- Fill the SQ before a [guarded send](runtime/cove.md#guard-a-send). Expect `Permit` and `iox.ErrWouldBlock` with no send admitted. Drive the ring and retry the same part.
- When [`Backend.Poll`](runtime/takt.md#drive-a-deferred-request) returns `(0, iox.ErrWouldBlock)`, the loop keeps admitted tokens live.
- Leave one SQ slot for a [multicast](runtime/takt.md#submit-multicast-as-one-operation) to A and B. Expect one accepted target and `iox.ErrWouldBlock`. Test both retry policies. Each peer must receive exactly one datagram.
- Run the [write example](recipes/protocol.md#deliver-a-write-receipt) alone. After a reply of 2 for `PI`, check that `Loop.Poll` returns a non-nil empty slice and `Ready()` is true. The next offer is `NG`. Test the first continuation separately with a short count of 1 (next offer `IN`) and an invalid count of 3 (error, zero bytes credited).
- Queue `DATA` behind `PING` on the same stream. Revoke the grant after `PI` and check that `NG` waits for renewal. Submit `DATA` only after `PING` succeeds. Expect `PINGDATA` at the peer and `Written == 4` with `Err == nil` for both writes. Counts alone cannot detect interleaving.
- On an unframed stream with `NG` pending, revoke the grant and expect `Hold`. Replace the route with a new generation on the same fd and token. Expect `Reject`, two bytes written and no `NG` on the socket. A new write on the replacement route should still succeed.
- Run the [receipt checks](recipes/protocol.md#validate) with renewal and with shutdown before and after enqueue. Expect one `PING` per run and a receipt only for a successful enqueue.
- Close the sender with an empty queue. Check that `sess.Advance` returns the same pending receive with `iox.ErrWouldBlock`. Discard it.
- Fail a receiver before and after it dequeues an [fd list](recipes/protocol.md#hand-off-received-file-descriptors). Check that every fd closes once, after its last use.

## Evidence

| Artifact | Required checks |
|----------|-----------------|
| Go | Format, build, static checks, behavior/races and applicable escape/allocation checks |
| Example | Compile against selected APIs and exercise visible ownership and control flow |
| Guide | Check the task routes, anchors, source correspondence and assumptions under [guide checks](#guide-checks) |
| Formal claim | Reviewed specification, model, theorem, assumptions, proof build and transitive axioms |

For runtime changes, run [`make all`](../Makefile) for vet and race tests on native Linux. Cross-builds check compilation. Record commands, results, skips and unresolved claims. Distinguish source inspection, finite tests, model proofs, implementation proofs and measurements.

## Race and Waiting Rule

Check both completion orders when cancellation or timeout races with a request. Preserve observations and drain obligations. The caller owns retry and teardown. Reset [`iox.Backoff`](boundary/integration.md#waiting-and-backoff) after caller progress or a reap. Keep `spin` retries local to contention.

## Cost

Compare equivalent direct code under identical admission, results/errors, context, ownership, cancellation, backpressure and release contracts. Inspect emitted code, heap escapes, allocation, copies, retained state, dispatch, synchronization, syscalls and waits.

Measure initialization, first use, pool miss, steady state, cancellation and teardown as applicable. Repeat samples and state hardware, workload, compiler, noise and tolerances. Include CPU/completion, throughput and latency tails where relevant. Generics, static functions and pooling alone establish no zero-overhead result.

## Guide Checks

1. Record the starting revision and local edits. Compare contracts, assumptions, formal statements and source references before and after the change.
2. Follow each changed [task route](INDEX.md#choose-a-task). Check inventories, local links and existing fragments. Each destination must still answer the original question or link directly to the answer.
3. Verify claims against the owning implementation. Document check prerequisites and commands. Format and compile examples with the selected dependencies (`go test -c ./examples`). Run affected native cases. Compilation and feature skips establish no lifetime guarantee. Label pseudocode.
4. Check [theorem statements](../proofs/README.md), assumptions and source mappings. Record open implementation, kernel and environment obligations.

## Before Submitting Changes

After corrections, rerun affected checks. Confirm required checks pass within scope and state what remains unproved or unmeasured.
