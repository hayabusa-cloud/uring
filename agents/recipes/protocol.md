# Protocol Composition

Use a matched completion to choose the next protocol action. The caller owns payloads and pending actions across retries. [Runtime roles](../runtime/INDEX.md)

## Establish the Protocol

Declare compatible peer actions, payload ownership, choices, recursion, and termination. Give each endpoint and parser one owner. Select framing where byte streams need message boundaries. Keep network I/O, parsing, local transport, and service lifecycle distinct.

`sess` provides bounded local SPSC transport. Define which completion enables an endpoint action and which facts the caller passes to it.

## Drive One Action

1. Match the request and copy the context fields needed later. For a stream `ReceiveFD` into caller storage, decode the first `Res` bytes of the submitted range when the result is positive. A call with `WithOffset(4)` and `Res == 3` supplies `buf[4:7]`. For a positive short stream write, retain the unsent bytes and omit any Unix rights already queued with the prefix. [Receive shape](../boundary/encoding.md#receive-shape) · [Sending descriptors](../boundary/files.md#send-file-descriptors-on-a-unix-stream)
2. For [framed input](../boundary/protocols.md#stream-framing), keep one decoder per ordered stream. At each `framer.Decoder.Decode`, advance by `consumed` and handle the returned chunk even on `ErrMore`. Accumulate payload until `Chunk.End` for a whole-message endpoint. Copy borrowed bytes or retain their backing through the last use. [Decoder contract](https://github.com/hayabusa-cloud/framer/blob/v0.1.8/decoder.go#L59-L75)
3. Before each endpoint attempt, check the route, buffer ownership, descriptor, protocol phase and shutdown state that the action requires. Keep those conditions valid through dispatch.
4. On local `iox.ErrWouldBlock`, keep the same pending action, payload and unread input suffix. Recheck on peer progress or a policy change. Retry only while permitted. A successful `sess.Advance` consumes the suspension. Keep any successor and continue with the unread bytes. [Session step](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/step.go#L18-L38)

When a protocol requires checked context transitions or a completed trace, the caller handles refused guards, invalid transitions, exhausted fuel and unfinished traces. [Strict verification pattern](../runtime/cove.md#strict-verification-pattern)

### Hand Off Received File Descriptors

After a Unix-socket `RecvMsg`, [account for every received fd](../boundary/files.md#receive-file-descriptors-on-a-unix-socket) before checking permission to deliver it. A local `sess.Send[[]int]` shares the list of fd numbers. It creates no new descriptors.

To transfer ownership at enqueue, give fd lists their own `sess.New()` pair.

- **Before enqueue**, keep the list intact and the fds open. Recheck the grant on retry. If delivery ends here, discard the pending send and close its fds.
- **At enqueue**, the receiver takes ownership. It may use or close the fds before `sess.Advance` returns. The sender must leave them alone.
- **On shutdown**, stop the sender and wait for its last attempt to finish. The receiver drains unread lists with one `sess.Recv[[]int]` at a time and closes their fds. When `sess.Advance` returns `iox.ErrWouldBlock`, discard that receive. Close fds already in use after their last use.

With [paired error runners](../runtime/sess.md#outputs-and-ownership), lend the fds from an owner outside the pair. Neither role closes them. The owner closes them once the runner returns and all uses, including outstanding I/O, end.

## Deliver a Write Receipt

Command 7 writes `PING` to a stream socket. After four bytes are written, the caller can enqueue one receipt for a local peer. Set `NotifySucceed` at ring creation and leave `IOSQE_CQE_SKIP_SUCCESS` clear.

For [framed output](../boundary/protocols.md#stream-framing), queue later writes to this stream outside `takt.Loop` until the entire frame is written. The loop can still serve other streams.

1. Capture the stream's `takt.RouteID` as `route` once. Submit [`writeRemaining(7, route, []byte("PING"), 0)`](../runtime/kont.md#continue-a-stream-write) with `takt.Loop.SubmitExpr`. On `iox.ErrWouldBlock`, retry with the same route when a slot opens. Once the loop owns the suspension, drive `Poll`. [Loop admission](../runtime/takt.md#drive-a-deferred-request)
2. For each `sendPart`, [check the live route and grant](../runtime/cove.md#guard-a-send) and offer exactly `part.data`. On a full SQ, keep that operation for retry. Once admitted, wait for its reply. [Submission and wait outcomes](../runtime/iox.md#what-wouldblock-leaves-pending)
3. Match each CQE to its token. A reply of 2 for `PI` leaves `NG` ready. With only this write in the loop, `Poll` returns a non-nil empty slice. Poll again to offer `NG`. A second 2 finishes the write. Copy the [receipt](../runtime/takt.md#completion-results) before the next `Poll`, `Run` or `Drain`. On a terminal error sending `NG`, report the two bytes already written and the error.
4. For the successful receipt `r`, create one pending action with `_, pending := sess.Step(kont.ExprPerform(sess.Send[receipt]{Value: r}))`. Give it one owner. Pass that live suspension and the latest [tempo observation](../runtime/tempo.md#track-a-write-receipt) to `tryReceipt` on every attempt.

One driver steps both endpoints from `sess.New()`. It schedules a matching receive for each successful enqueue and drains older receipts first.

Combine the grant and shutdown checks with [`cove.Decision.And`](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/decision.go#L35-L50) before `sess.Advance` can enqueue the receipt. Serialize policy changes with the check and the enqueue.

```go
func tryReceipt(
	ep *sess.Endpoint, pending *kont.Suspension[struct{}],
	current tempo.Pair[cove.Decision, cove.Decision],
) (next *kont.Suspension[struct{}], decision cove.Decision, err error) {
	decision = current.Left.And(current.Right)
	if decision != cove.Permit {
		return pending, decision, nil
	}
	_, next, err = sess.Advance(ep, pending)
	return next, decision, err
}
```

| Decision and error | Next action |
|--------------------|-------------|
| `Reject, nil` | Discard the pending send. Skip the receive for command 7. |
| `Hold, nil` | Keep the send and wait for a grant or shutdown. |
| `Permit, iox.ErrWouldBlock` | Keep the same suspension. Let the peer free a slot and recheck permission. |
| `Permit, nil` | Enqueue succeeded. `next` is nil. Consume the receipt once, even if shutdown starts next. |

Check for shutdown even while the queue is full. If a separate driver is already waiting for command 7, signal refusal outside the queue so it can discard that pending receive. [Closing the sender](../runtime/sess.md#outputs-and-ownership) leaves the receive pending.

Never repeat the four-byte write. Only the remote application can acknowledge that it processed command 7.

## Bound Backpressure and Failure

Bound the bytes and pending actions retained for a slow peer. Identify who can free each queue slot. If [`sess.RunError` or `sess.RunErrorExpr`](../runtime/sess.md#choose-a-driver) reports a failure, the peer may already have succeeded. Check `Result.First()` and `Result.Second()` for resources that a role returned before the failure. Discarding a pending peer leaves earlier sends in effect.

After frame delivery, endpoint close or continuation disposal, keep each descriptor and buffer through its final I/O use. [Lifecycle](lifecycle.md)

## Validate

Exercise the adapter with the module revisions it uses. The network examples cover TCP, UDP and framed broadcast. The `takt` example checks write permission before each dispatch to a bounded in-memory buffer. [Network examples](../../examples/echo_test.go) · [Guarded partial write](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/write_session_example_test.go#L111-L129) · [Runtime contracts](../runtime/INDEX.md)

Fill the receipt queue and revoke permission while blocked. Free a slot. Check that delivery waits for renewal and the peer receives one receipt for command 7. Repeat with shutdown while the queue is full. Expect `Reject` immediately, discard the send and drain only the older entries. With shutdown just after enqueue, drain the older entries and then one receipt for command 7. Each run should show just `PING` on the socket.

Check a frame split across receives, several frames in one receive, an empty frame, and EOF inside a header or body. Fill the endpoint between two frames and check that the peer receives each message once and in order. Also check context changes during suspension, peer failure and close with outstanding I/O. Name the scheduler, fairness and peer assumptions for progress claims.

For [UDP input](../boundary/protocols.md#datagram-receives), check an empty datagram, an exact fit and a truncated payload. When the caller reuses a header, follow a receive with no control data by one that needs it.
