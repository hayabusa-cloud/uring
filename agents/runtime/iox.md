# Counts and Control with iox

## Use When

Use `iox` when a caller needs to decide what to retry or deliver. A count of 1 can mean one accepted target, one reaped completion or one byte written.

## Owns

`iox.Classify(err)` gives one outcome. `uring` defines what the call admitted or observed. The caller keeps the count, original error and unfinished work.

## Inputs and Preconditions

For `Wait`, use a nonempty destination and account for every entry in `cqes[:n]` before reusing it. On a mixed ring, match `cqe.Context().Raw()` to its source first. Use `cqe.Err()` for an operation result. A `MsgRing` target can carry a signed message and a `SEND_ZC` notification can carry usage flags. [Completion origin](../boundary/sqe-cqe.md#completion-origin)

## Outputs and Ownership

### What WouldBlock Leaves Pending

| Observation | What to do next |
|-------------|-----------------|
| `SendFD` finds the submission queue full | The ring accepted nothing. Drive it, [recheck permission](cove.md#guard-a-send) and offer the send again. |
| `Multicast` returns `(k, iox.ErrWouldBlock)` | Offer only the remaining targets. If byte counts matter, request success CQEs. Track results and payload lifetimes for the first `k` sends. |
| `Wait` returns `(0, iox.ErrWouldBlock)` | The call may have flushed submissions. Poll again for the outstanding requests. |
| A matched one-shot CQE reports `-EAGAIN` | `cqe.Err()` yields `iox.ErrWouldBlock`. This attempt completed. Check the operation's effects before deciding whether to submit another request. |
| [`ListenerOp.HandleCQE`](../recipes/listener.md#retry-a-prepared-submission) returns `(true, iox.ErrWouldBlock)` | The callback ran. Retry only the prepared BIND or LISTEN submission after driving the ring. |
| [`ZCRXBuffer.Release`](../../zcrx_receiver_linux.go#L106-L126) finds the refill ring full | Keep the wrapper and retry `Release` when space opens. A nil result ends the borrow and returns the wrapper to the pool. |
| `sess.Advance` cannot enqueue a [write receipt](../recipes/protocol.md#deliver-a-write-receipt) | Keep the returned suspension. Wake on peer progress or a policy change. Recheck permission before enqueueing. |

A [takt backend](takt.md#submit-multicast-as-one-operation) can report submission refusal only when it accepted no work. After partial admission, retry the remaining targets under the same token or return the count and refusal in the reply. A would-block `Completion.Err` retries the whole group.

### What More Keeps Live

For a multishot request, `cqe.HasMore()` reports whether more CQEs may follow. `cqe.Err()` decodes the result independently. It never synthesizes `iox.ErrMore` from `F_MORE`. Carry both facts into `takt.StreamCompletion`. With `More: true`, `RouteOutcome()` is `iox.OutcomeMore` even when `EventErr` is set. Handle the event and keep the route. A final event can still carry a value or error. [Stream dispatch](../recipes/stream.md#dispatch-each-observation)

The [execution path](takt.md#choose-the-execution-surface) determines what `iox.ErrMore` means. Manual `takt.Advance` resumes once. A one-shot `takt.Loop` rejects a More completion. Use a subscription for repeated events and resume each [kont suspension](kont.md) at most once. Check [buffer release](../recipes/buffers.md) separately, including `F_BUF_MORE` and zero-copy notifications.

### Combining Outcomes

The [strict outcome lattice](../../AGENTS.md#outcome-discipline) orders independently classified results. To combine two outcomes, find the lowest point at or above both.

```text
        Failure
         /   \
 WouldBlock   More
         \   /
           OK
```

Treat `iox.Outcome` constants as labels in a switch. For a single error such as `errors.Join(iox.ErrWouldBlock, iox.ErrMore)`, both sentinel checks succeed and `Classify` selects WouldBlock. The strict join of the two independent outcomes is Failure. `iox.IsProgress` selects OK and More even when the byte count is zero.

## Cost Obligations

Service ready work before waiting. Use `iox.Backoff.Wait()` on a turn with no caller progress and no CQEs. Reset on either kind of progress. Keep contention retries local to the shared operation. [Waiting and backoff](../boundary/integration.md#waiting-and-backoff)

## Sources

[iox outcomes](https://github.com/hayabusa-cloud/iox/blob/v0.4.2/semantics.go#L11-L81) · [Multicast](../../multicast_unix.go#L32-L43) · [Wait](../../cqe_view_unix.go#L256-L289) · [CompletionError](../../errors.go#L206-L221) · [Stream outcomes](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription_backend.go#L61-L88)
