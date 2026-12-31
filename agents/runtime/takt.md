# Execution and Routing with takt

## Use When

Use `takt` for dispatch, asynchronous one-shot execution or repeated stream routing. This card follows v0.3.2.

## Owns

`takt` advances suspended computations, tracks pending requests and active routes, and stores completions. The backend assigns their identities. Kernel `user_data` can serve as a one-shot token when it meets the [request identity contract](../boundary/sqe-cqe.md#request-identity).

## Inputs and Preconditions

Serialize all loop access. Never copy an initialized loop or reenter a state-changing method from a callback. Give each live one-shot submission a unique token. Copy borrowed context fields needed by the reply before recycling their target. Retain referenced payloads through their last use.

## Choose the Execution Surface

| Surface | Contract |
|---------|----------|
| `Step` | Evaluate a `kont.Expr` to a result or the first suspension |
| `Advance`, `AdvanceSuspension` | A nil dispatch error or `ErrMore` resumes the suspension. Would-block or failure returns it unchanged. The dispatcher accounts for any partial progress. [Manual dispatch](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/step.go#L21-L53) |
| `Exec` / `ExecExpr` | Drive one computation synchronously. Would-block retries with backoff. |
| `Loop` | Reserve a slot before evaluating the computation. Return a completed result or queue the reached suspension for `Poll` |
| `SubscriptionLoop` | Each event carries the original route's `RouteID`, including its token and generation |

## Outputs and Ownership

### Drive a Deferred Request

A `Backend.Submit` error means the backend accepted no work for that offer.

| Where the offer stopped | Who retries |
|-------------------------|-------------|
| A full loop refuses `Submit` or `SubmitExpr` with `iox.ErrWouldBlock` | The caller can resubmit when a slot opens. The loop ran no part of the computation. |
| `Loop.SubmitSuspension` returns an error | The caller keeps the original suspension. On would-block, retry that handle when a slot opens. A nil error transfers it to the loop. |
| `Backend.Submit` returns `iox.ErrWouldBlock` during `Loop.Poll` | The loop keeps the reached suspension. Its driver calls `Poll` again to retry the offer. |
| `Backend.Poll` returns `(0, iox.ErrWouldBlock)` | The loop keeps admitted tokens live. Poll again for their replies. |
| A matched `Completion.Err` is `iox.ErrWouldBlock` | The loop retires the token and reoffers the suspension on a later poll. Use this only for a retired request with no reply or hidden progress. [Loop dispatch](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L218-L250) |

On a healthy loop, `Poll` returns `(nil, nil)` when no suspension resumed. This can follow either an empty backend poll or a matched would-block completion. Only the matched completion retires a token. Track CQEs reaped by the backend so the [idle driver](../boundary/integration.md#waiting-and-backoff) can account for that progress. A non-nil empty slice means work resumed and no computation finished, as with the [first two bytes of `PING`](../recipes/protocol.md#deliver-a-write-receipt). [Poll results](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L161-L173)

Poll again when `Ready()` reports fresh offers or retained replies. Deferred retries alone leave `Ready()` false. If work remains pending, arrange a backend wake or retry deadline before parking. [Local admission](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L80-L131) · [Readiness](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L141-L154)

### Submit Multicast as One Operation

Use one operation per target when each send needs its own reply. For a group reply, reserve a token and tracking state before submitting any sends. If `Multicast` returns `(1, iox.ErrWouldBlock)` for A and B, return the token and `nil` from `Backend.Submit`. Track A’s result.

| What the reply covers | Who retries B |
|-----------------------|---------------|
| All targets | The backend keeps the token live, offers only B when SQ space opens and reports each target’s result or failure in one reply. |
| One `Multicast` call | The caller offers only B. Put the accepted count, admission error and A’s result in `Completion.Value` with `Completion.Err == nil`. |

The loop retries the whole group if `Backend.Submit` returns `iox.ErrWouldBlock`. The same error in `Completion.Err`, even wrapped, makes the loop skip `Value` and retry both sends. A can receive two datagrams even when the final reply reports one successful send per target. [Loop retries](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L182-L250)

Keep remaining targets and payload valid across polls. For ordinary send byte counts, set `NotifySucceed` and leave `IOSQE_CQE_SKIP_SUCCESS` clear. [Multicast results and lifetimes](../boundary/resources.md#multicast) · [Backend submission contract](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/backend.go#L63-L73)

### Completion Results

Backend submission errors other than would-block abort the loop. Return a valid completion batch with a nil poll error before reporting any subsequent poll failure.

For success or ordinary failure, `Completion.ResumeValue()` must supply the reply, including any operation error. `Loop` resumes once and schedules any successor for a later poll. A completion with `iox.ErrMore` fails the one-shot loop with `takt.ErrUnsupportedMultishot`. [Backend contract](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/backend.go#L63-L91)

For the [stream write](kont.md#continue-a-stream-write), return `takt.Completion{Token: token, Value: cqe.Res, Err: cqe.Err()}` after matching the token. Here a terminal `-EAGAIN` means no bytes moved and the send can be offered again. The caller receives ordinary errors such as `-EPIPE` in the signed reply.

If a suspension needs the byte count from a stream `SendMsgHeader`, request the send’s own CQE and pass its matched `Res` in the reply. A linked NOP can succeed after a short send. [Suppressed completions](../boundary/sqe-cqe.md#suppressed-completions)

Set `StreamCompletion.More` from [request liveness](iox.md#what-more-keeps-live). Stream EOF and a terminal empty UDP datagram can both give `RouteOutcome() == iox.OutcomeOK`. For a payload consumer, set `HasValue` for the datagram. `SubscriptionLoop.Poll` retires the route before returning its final event. Inspect `HasValue` and `EventErr` even when `Final` is true. Give a reused token a fresh generation while an old handle or completion can still reach the loop. [Stream completion and identity](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription_backend.go#L61-L112) · [Terminal event dispatch](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription.go#L127-L152)

| Result storage | Lifetime |
|----------------|----------|
| `Loop.Poll` | Borrowed until the next `Poll`, `Run` or `Drain` on that loop |
| `SubscriptionLoop.Poll` | Borrowed until the next `Poll` or `Drain` on that subscription loop |
| `Loop.Run` | Owned result slice, possibly partial alongside failure |

Copy retained elements before the borrow expires. Copies share any referenced payload. A fatal `Loop.Poll` round can return completed results with a nil error and discard any successors. Check `Loop.Failed()` even when `Pending()` reaches zero. The next `Poll` returns the stored error.

The backend needs an owner for undelivered resources even if `ResumeValue()` never runs. An ordinary accept returns a process fd in `Res`. A Unix-socket `RecvMsg` can deliver fds in the control buffer. [Received descriptors](../boundary/files.md#receive-file-descriptors-on-a-unix-socket) · [One-shot poll](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L156-L173) · [Subscription poll](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription.go#L93-L100)

### Drain and Ownership

[`Loop.Drain`](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L284-L307) discards suspensions and releases its completion slab. The native owner keeps servicing outstanding requests and retains their backing storage through the last use.

`SubscriptionLoop.Cancel` returns a backend refusal and leaves the route active. If a full SQ refuses `AsyncCancel`, drive the ring and retry while the original request is live. Once the backend accepts cancellation, further calls on that live route return `nil` without another offer. [Cancel](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription.go#L154-L177)

`SubscriptionLoop.Drain` returns the number of local routes it retired, including routes already canceling. It offers cancellation once for each other active route. A full SQ can leave a kernel poll delivering `MORE` after `Drain()` returns 1 and `Pending()` falls to zero. Record the refusal in the backend so its native owner can drive the ring and retry while the poll is live. Retain request identities and buffers through their release conditions and dispatch late CQEs. [Drain](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription.go#L189-L229) · [Poll cancellation](../recipes/lifecycle.md#request-and-observe)

## Cost Obligations

Count maps, slabs, result storage, decoding, synchronization, first use, and pool misses. Give each route one owner. Compare the selected path with equivalent direct code.

## Sources

Check the selected version’s submission contract. In [v0.2.0](https://github.com/hayabusa-cloud/takt/blob/v0.2.0/loop.go#L195-L200), every backend submission error discarded the reached suspension, including would-block. [v0.3.2 loop](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/loop.go#L80-L173) · [v0.3.2 API](https://pkg.go.dev/code.hybscloud.com/takt@v0.3.2) · [Revision requirements](../verify.md#read-sources)
