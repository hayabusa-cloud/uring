# Protocol Composition

Use a matched completion to choose the next protocol action. The caller owns payloads and pending actions across retries. [Runtime roles](../runtime/INDEX.md)

## Establish the Protocol

Declare compatible peer actions, payload ownership, choices, recursion, and termination. Give each endpoint and parser one owner. Select framing where byte streams need message boundaries. Keep network I/O, parsing, local transport, and service lifecycle distinct.

`sess` provides bounded local SPSC transport. Define which completion enables an endpoint action and which facts the caller passes to it.

## Drive One Action

1. Match the request and copy the context fields needed later. For a stream `ReceiveFD` into caller storage, decode the first `Res` bytes of the submitted range when the result is positive. A call with `WithOffset(4)` and `Res == 3` supplies `buf[4:7]`. For a positive short stream write, retain the unsent bytes and omit any Unix rights already queued with the prefix. [Receive shape](../boundary/encoding.md#receive-shape) · [Sending descriptors](../boundary/files.md#send-file-descriptors-on-a-unix-stream)
2. For [framed input](../boundary/protocols.md#stream-framing), keep one decoder per ordered stream. At each `framer.Decoder.Decode`, advance by `consumed` and handle the returned chunk even on `ErrMore`. Accumulate payload until `Chunk.End` for a whole-message endpoint. Copy borrowed bytes or retain their backing through the last use. [Decoder contract](https://github.com/hayabusa-cloud/framer/blob/v0.1.8/decoder.go#L59-L75)
3. Before each endpoint attempt, check the route, buffer ownership, descriptor, protocol phase and shutdown state that the action requires. Keep those conditions valid through dispatch.
4. On local `iox.ErrWouldBlock`, keep the same pending action, payload and unread input suffix. After peer progress, recheck the conditions and retry that action. A successful `sess.Advance` consumes the suspension. Keep any successor and continue with the unread bytes. [Session step](https://github.com/hayabusa-cloud/sess/blob/v0.2.2/step.go#L18-L38)

When a protocol requires checked context transitions or a completed trace, the caller handles refused guards, invalid transitions, exhausted fuel and unfinished traces. [Strict verification pattern](../runtime/cove.md#strict-verification-pattern)

### Hand Off Received File Descriptors

After a Unix-socket `RecvMsg`, account for the fds in the returned control data before checking permission to deliver them. An in-process `sess.Send[[]int]` queues a slice of the existing fd numbers. If the protocol transfers ownership at enqueue, keep the slice intact and the fds open while the send is blocked. Recheck any delivery grant on retry. If delivery ends before enqueue, discard the pending send and close its fds. After enqueue, the peer owns the list and may use or close the fds before `sess.Advance` returns. [Received fds and truncation](../boundary/files.md#receive-file-descriptors-on-a-unix-socket) · [Endpoint visibility](../runtime/sess.md#outputs-and-ownership)

## Deliver a Write Receipt

Command 7 writes `PING` to a stream socket. After four bytes are written, the caller can enqueue one receipt for a local peer. Check the publication grant and shutdown state at enqueue. A full local queue can delay that step.

1. Submit [`writeRemaining(7, []byte("PING"), 0)`](../runtime/kont.md#continue-a-stream-write) with `takt.Loop.SubmitExpr`. The loop reserves local capacity. On `iox.ErrWouldBlock`, retry when a slot opens. Once the loop owns the suspension, drive `Poll`. [Loop admission](../runtime/takt.md#drive-a-deferred-request)
2. Have the backend [check the route and grant](../runtime/cove.md#guard-a-send) before each `SendFD`. Enable `NotifySucceed` and keep `IOSQE_CQE_SKIP_SUCCESS` clear. For a reproducible example, offer at most two bytes per send and wait for each reply before offering the next. [Submission and wait outcomes](../runtime/iox.md#what-wouldblock-leaves-pending)
3. Match each CQE to its token. A result of 2 for `PI` leaves a new suspension for `NG`. A second 2 finishes the write. Copy the [receipt](../runtime/takt.md#completion-results) from the borrowed result before the next `Poll`, `Run` or `Drain`. If the second send fails, report the two bytes and the error.
4. For the successful receipt `r`, create one pending action with `_, pending := sess.Step[struct{}](kont.ExprPerform(sess.Send[receipt]{Value: r}))`. Give it one owner. Before each attempt, pass that live suspension and the latest [tempo observation](../runtime/tempo.md#track-a-write-receipt) to `tryReceipt`. The left field records the grant and the right field records shutdown.

```go
func tryReceipt(
	ep *sess.Endpoint, pending *kont.Suspension[struct{}], current tempo.Pair[bool, bool],
) (next *kont.Suspension[struct{}], attempted bool, err error) {
	view, ok := cove.CheckSuspension(current, pending, func(p tempo.Pair[bool, bool]) bool {
		return p.Left && !p.Right
	})
	if !ok {
		return pending, false, nil
	}
	_, next, err = sess.Advance(ep, view.Extract())
	return next, true, err
}
```

| Outcome | Next action |
|---------|-------------|
| Guard refused | Keep the returned suspension and receipt. Wait for a policy change or discard the suspension if delivery ends. |
| Attempted, `iox.ErrWouldBlock` | Keep the same suspension. If this owner also drives the peer, give its receive a turn to free a slot. Recheck the grant before retrying. |
| Attempted, `nil` error | This send enqueued the receipt and consumed the suspension. The [local peer](../runtime/sess.md#outputs-and-ownership) may already have received it. |

The four socket bytes are accounted for in all three cases. Confirming that the remote application processed command 7 requires an acknowledgment from that application.

## Bound Backpressure and Failure

Bound the bytes and pending actions retained for a slow peer. Identify who can free each queue slot. `sess.Run` and `RunExpr` return two local results. `RunError` and `RunErrorExpr` also return a `*E` for the first uncaught throw. If it is non-nil, the peer's result may still be unresolved. [Paired drivers](https://github.com/hayabusa-cloud/sess/blob/v0.2.2/run.go#L12-L31) · [Error-aware drivers](https://github.com/hayabusa-cloud/sess/blob/v0.2.2/error.go#L65-L86)

After frame delivery, endpoint close or continuation disposal, keep each descriptor and buffer through its final I/O use. [Lifecycle](lifecycle.md)

## Validate

Exercise the adapter with the module revisions it uses. The network examples cover TCP, UDP and framed broadcast. The `takt` example checks write permission before each dispatch to a bounded in-memory buffer. [Network examples](../../examples/echo_test.go) · [Guarded partial write](https://github.com/hayabusa-cloud/takt/blob/v0.3.1/write_session_example_test.go) · [Runtime contracts](../runtime/INDEX.md)

Fill the receipt queue, revoke permission while blocked and free a slot. Check that renewing the grant delivers exactly one receipt for command 7. Repeat with shutdown before renewal and verify that the peer receives no receipt. Both runs should show just `PING` on the socket.

Check a frame split across receives, several frames in one receive, an empty frame, and EOF inside a header or body. Fill the endpoint between two frames and check that the peer receives each message once and in order. Also check context changes during suspension, peer failure and close with outstanding I/O. Name the scheduler, fairness and peer assumptions for progress claims.

For [UDP input](../boundary/protocols.md#datagram-receives), check an empty datagram, an exact fit and a truncated payload. When the caller reuses a header, follow a receive with no control data by one that needs it.
