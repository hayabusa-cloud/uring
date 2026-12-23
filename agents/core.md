# Core Contracts

In the [batch example](../examples/completion_test.go#L32), `Read` and two independent `Nop` calls return `nil`. The read completes with `-EBADF` and both NOPs succeed. Handle all three results, even if they arrive out of order or in separate batches.

## Boundary

Linux executes requests. `uring` handles setup, registration, SQE publication and CQE copying. The caller drives the ring, routes CQEs and sets retry, cancellation and protocol policy. Managed helpers advance on dispatch. [Package ownership](boundary/integration.md)

## Capabilities and Domains

Check [field widths and reserved bits](boundary/encoding.md#input-domains) before encoding. Select the [layout](boundary/encoding.md#setup-and-capabilities) at creation. After `Start`, `SupportsOpcode` checks only the opcode. Verify flags, registrations, target and wrapper support separately.

## Ownership

By default, lock one owner goroutine to its OS thread before `Start` and keep it locked through `Stop`. Shared submission or migration requires `MultiIssuers=true`. Assign each descriptor, context and byte range an [owner](boundary/resources.md). Keep Go storage reachable and address-stable during kernel access.

## Identity

Use the smallest [context](boundary/sqe-cqe.md#request-identity) that distinguishes requests needing different actions. On mixed rings, match raw `user_data` before decoding local fields. Preserve the binding through deferred dispatch, notifications and [cancellation lookups](boundary/resources.md#managed-cancellation).

## Admission

[Publishing an SQE](boundary/sqe-cqe.md#submission) admits the request. A full SQ refuses new work. Preserve accepted prefixes even on error. Retry independent items from the first refusal. [Linked SQEs](recipes/lifecycle.md#timers-and-linked-deadlines) must reach Linux in one submission.

Check effects before retrying. `MsgRingFD` can install a file before reporting notification failure. Synchronous `RegisterFilesUpdate` can return a short count with a nil error. [File updates and transfers](boundary/files.md)

## Observations

Choose [success reporting](boundary/sqe-cqe.md#suppressed-completions) before submission. An empty poll gives no new result. Account for each count before [classifying the error](runtime/iox.md).

| Observation | Caller action |
|-------------|---------------|
| `Wait` reaps `n` CQEs | All `n` entries have left the CQ. Preserve unfinished work and [unvisited entries](boundary/sqe-cqe.md#batch-and-hot-path-obligations) before reusing the destination. |
| A matched CQE reports `Res` | Check [origin and opcode](boundary/sqe-cqe.md#completion-origin). A negative `MsgRing` value can be application data. |
| A stream send reports two bytes for `PING` | Advance past `PI`. Only `NG` remains to send. |
| A UDP receive fills the buffer | Check for [truncation](boundary/protocols.md#datagram-receives). An exact fit is possible. |

## Context

Use `tempo` for decisions based on [event history](recipes/lifecycle.md#request-and-observe) and [`cove`](runtime/cove.md) to check route, ownership and permission at each [guarded attempt](recipes/protocol.md#deliver-a-write-receipt). Keep the condition valid through the effect. Account for earlier admissions and returned resources even after revocation.

## Execution

Resume a one-shot continuation at most once and drive any successor. Repeated CQEs need a live route. Retry only the unfinished action, such as a [prepared listener SQE](recipes/listener.md#retry-a-prepared-submission) or a [pending receipt](recipes/protocol.md#deliver-a-write-receipt) after a completed write. [Runtime roles](runtime/INDEX.md)

## Release

`Wait` copies CQE fields before freeing the slot. Indirect and Extended contexts still [borrow their targets](boundary/sqe-cqe.md#completion-retention). Retire each request, cancellation and buffer loan on [its own evidence](boundary/resources.md). Keep servicing I/O after continuation disposal or session close. Drain requests, dispatch outstanding CQEs and quiesce subscriptions before [serialized `Stop`](recipes/lifecycle.md).

### One Observation, Several Obligations

`F_MORE` means another CQE may follow. A [`SEND_ZC`](recipes/buffers.md#zero-copy) data CQE with `F_MORE` reports the send result and promises a notification. Account for both before payload reuse. On incremental receive, `F_BUF_MORE` keeps the [selected buffer](boundary/resources.md#provided-buffers) in use independently of request liveness.

## Cost

Compare [allocations, CPU and tail latency](verify.md#cost) with direct code under the same contract. Measure first use, pool misses and steady state. Preserve ordering, contention backoff and caller waits.
