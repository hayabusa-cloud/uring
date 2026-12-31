# Protocol Endpoints with sess

## Use When

Use an endpoint for local sends, receives, choices and close. Use `sess.Loop` or `sess.ExprLoop` for protocol recursion. The caller determines which kernel observations permit each action. [Protocol loops](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/rec.go#L11-L31)

## Owns

`sess` owns endpoint operations and bounded local SPSC transport. Network I/O, parsing, retries, timeouts, cancellation, and service lifetime remain caller-owned.

<a id="operational-contract"></a>

## Inputs and Preconditions

Construct compatible peers with one goroutine owning each endpoint. In `sess v0.3.0` each direction has four data slots and a separate four-slot choice queue. [Queue capacity](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/session.go#L14-L26) · [Endpoint pair](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/session.go#L109-L124)

Keep the original [route identity](takt.md#completion-results) alongside the pending action. Both endpoints share a `Serial()` that can repeat across live sessions. [Serial contract](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/serial.go#L9-L12)

Classify kernel events before choosing an endpoint action. Transport reports success or `iox.ErrWouldBlock`. Handle [repeated CQEs](iox.md#what-more-keeps-live) in the caller. [Transport outcomes](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/session.go#L58-L73)

## Choose a Driver

| Driver | Who makes progress |
|--------|--------------------|
| `Step` and `Advance` | Use `sess.Step` for an `Expr` role or `kont.Step` for a `Cont` role. When either yields a suspension, the owner can try one action with `sess.Advance` and return to driving the CQ or the peer. [Stepping a role](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/step.go#L11-L26) |
| `StepError` and `AdvanceError` | Read the `Either` only when the returned suspension is nil. A matching role-level `Throw` yields `Left`. Would-block preserves the pending action. [Error-aware stepping](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/error.go#L237-L267) |
| `Exec` / `ExecExpr` | Drive one endpoint and wait with backoff when blocked. The peer must be able to run independently. [Single-endpoint drivers](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/exec.go#L11-L25) |
| `Run` / `RunExpr` | Create a pair, drive both protocols on the calling goroutine and return the two results. [Paired drivers](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/run.go#L12-L35) |
| `RunError` / `RunErrorExpr` | Return one `sess.Result[E, A, B]`. The first final `Left` stops the pair. The runner discards a pending peer and preserves a successful peer’s value. [Paired error handling](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/error.go#L152-L179) |

All paired drivers panic if every unfinished role waits on a queue for a full round without progress. A role can still receive queued messages after its peer succeeds.

## Outputs and Ownership

For paired error handling, `Values()` returns `(a, b, true)` on success and two zero values with `false` on failure. The boolean from `Cause()` reports failure even when the cause is nil or zero. Use `First()` and `Second()` in argument order to find the `Failed` role and recover any resources returned by a `Succeeded` peer. A `Discarded` peer has no result. [Pair results](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/result.go#L7-L56)

Even when the sender reports `Succeeded`, a `Failed` receiver may have stopped before or after dequeue. The [paired runners keep their queues private](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/agents/ownership.md#L19-L21). Decide [who closes received fds](../recipes/protocol.md#hand-off-received-file-descriptors) before sending them.

`Step` returns a nil suspension on completion. The endpoint owner serializes `Advance` and `Discard` on a live suspension. A successful send enqueues its value before resuming the continuation. The peer can receive it before `Advance` returns. Continue with the returned successor, if any. Reusing a consumed suspension can repeat the enqueue before `Resume` panics. [Step and advance](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/step.go#L11-L38)

On `iox.ErrWouldBlock`, `Advance` returns the same suspension. Keep it and its payload. Give the peer a turn or let it run independently. Its `Recv` frees a data slot for `Send`. Its `Offer` frees a choice slot for `SelectL` or `SelectR`. Recheck any publication grant before retrying. [Choice operations](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/op.go#L89-L131) · [Write-receipt example](../recipes/protocol.md#deliver-a-write-receipt)

`sess.Send` copies the value into the queue. A peer receiving `[]byte` shares the backing bytes. With `[][]byte` it also shares the outer array of slice headers. Keep borrowed storage intact through the last consumer's use. [Send and receive](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/op.go#L11-L50) · [Bundle handoff](../recipes/buffers.md#hand-off-a-receive-bundle)

`sess.Close{}` increments a shared counter. Retire that endpoint. If the peer tries `Recv` on an empty queue, `Advance` still returns `iox.ErrWouldBlock` and `ExecExpr` keeps waiting. Send an agreed end marker before close if the peer needs one. Release descriptors, requests, buffers and the ring under their own [release conditions](../recipes/lifecycle.md#release-each-owner). [Receive and close](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/op.go#L36-L66) · [Endpoint contract](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/README.md#L214)

## Cost Obligations

Account for queue storage, endpoint construction, pending values, captured frames and retry frequency. Follow the [sess toolchain guidance](https://github.com/hayabusa-cloud/sess/blob/v0.3.0/README.md#L37) for production builds and benchmarks.

## Sources

Read `code.hybscloud.com/sess`, especially `session.go`, `op.go`, `step.go`, `exec.go`, `run.go`, `error.go`, `result.go`, `fused_expr.go`, and `rec.go`. [Public API](https://pkg.go.dev/code.hybscloud.com/sess@v0.3.0) · [Revision requirements](../verify.md#read-sources)
