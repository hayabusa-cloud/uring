# Listener Setup

Use `ListenerManager.ListenTCP4`, `ListenTCP6` or `ListenUnix` to submit SOCKET. If the [initial call](../../listener.go#L264-L289) fails, no operation is returned and no request was admitted. On `iox.ErrWouldBlock`, retry that call once a pooled context and an SQ slot are available.

On a mixed ring, [match the source](../boundary/sqe-cqe.md#completion-origin) first. Route setup completions to [`ListenerOp.HandleCQE`](../../listener.go#L333-L388).

```text
SOCKET → OnSocketCreated → BIND → OnBound → LISTEN → OnListening
```

For TCP, an empty IP selects the respective IPv4/IPv6 wildcard address, and port zero lets the kernel choose a port. A nil TCP address means wildcard IP and port zero. The caller's address is not modified.

The helper stores the socket FD, invokes each callback, and attempts the next submission once, reusing one pooled context throughout setup. The caller owns CQ polling, routing, retry cadence, and cleanup. Check SOCKET, BIND, and LISTEN support before starting.

## Retry a Prepared Submission

Read the handled flag first. A consumed CQE can leave the next submission pending.

| `HandleCQE` result | Meaning and caller action |
|-------------------|---------------------------|
| `false, nil` | Route the unrelated CQE elsewhere. |
| `true, nil` | CQE consumed. Only `OnListening` signals readiness. |
| `true, iox.ErrWouldBlock` | CQE consumed. Drive the ring, then retry only `ring.SubmitExtended(uring.PackExtended(op.Ext()))`. |
| `true, other error` | CQE consumed. Successor submission failed. Handle the admission error and close when drained. |

If the SQ refuses LISTEN, `OnBound` has already run. The BIND CQE still points to the [context now prepared for LISTEN](../../listener.go#L177-L187). Replaying that CQE can [decode it as LISTEN](../../listener.go#L95-L126) and signal `OnListening` before submission. The [full-SQ test](../../listener_auto_test.go#L368) checks that retrying only the submission runs each callback once.

Kernel failures, including EAGAIN, go to `OnError` and stop setup. The returned error reports only successor submission failure.

## Cleanup and Manual Dispatch

Serialize dispatch, retry, and close. Callbacks must not reenter dispatch or modify the prepared SQE. A false callback result or a callback's `Close` stops advancement and leaves cleanup with the caller. Keep the context and sockaddr alive through their pending requests. Use caller-owned `iox.Backoff` when waiting makes no progress.

During setup, `Close` makes `FD()` return `-1` and suppresses callbacks in `HandleCQE`. Decoding the pending `BIND` or `LISTEN` completion releases its socket. If `SOCKET` was pending, `HandleCQE` closes the returned fd on success. Call `Close` again after dispatch to return the pooled context.

For manual control, match the source before using `DecodeListenerCQE`, `SetFD`, the `PrepareListener*` helpers, and `SetListenerReady`. After `Close`, skip callbacks and successor submissions. Pass a successful `SOCKET` result to `SetFD` to close the returned fd. Consume each setup CQE once through manual decoding or `HandleCQE`.

## Accept Connections

Start `ListenerOp.AcceptMultishot` after `OnListening`. The listener already has an fd after `SOCKET`, before `BIND` and `LISTEN` complete.

Give each accepted process fd to its connection owner. If `ReceiveMultishot` returns `iox.ErrWouldBlock`, keep that fd and retry only the receive, or close it if the connection is abandoned. Continue dispatching the accept subscription. Drain operations using the listener fd before calling `ListenerOp.Close`. [TCP echo flow](../../README.md#tcp-echo-server) · [Accepted sockets](../boundary/files.md#accepted-sockets)

[Listener example](../../listener_example_test.go) demonstrates setup through accept cancellation and drain. [Regression tests](../../listener_auto_test.go) cover IPv4/IPv6/Unix, wildcard inputs, callback stops, errors, routing, close, and full-SQ retry; [manual tests](../../listener_linux_test.go) cover the primitives. Review [resource lifetimes](../boundary/resources.md) and follow [verification](../verify.md).
