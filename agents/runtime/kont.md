# One-Shot Suspension with kont

## Use When

Use one suspension per logical reply. A [multicast backend](takt.md#submit-multicast-as-one-operation) can combine several CQEs into one reply. Use a [stream route](../recipes/stream.md) for repeated deliveries.

## Owns

`kont` owns affine suspensions and continuation frames. The caller owns requests, payloads, contexts, and retirement.

<a id="operational-contract"></a>

## Inputs and Preconditions

Use `Step` for a `Cont` or `StepExpr` for an `Expr`. A nil suspension marks completion, even for a nil result. Share the returned `*kont.Suspension` pointer. Copying the pending struct lets both copies claim the same continuation. Resume with the matched operation result.

For deferred resumption, copy the fields the continuation needs or keep the borrowed SQE target live and its fields stable through decoding. Retain referenced payloads independently. [Completion retention](../boundary/sqe-cqe.md#completion-retention)

## Continue a Stream Write

For the [write receipt](../recipes/protocol.md#deliver-a-write-receipt), each `sendPart` carries the original route and the exact bytes to offer. The example limits each offer to two bytes so that `PING` takes at least two sends. Keep the unsent bytes intact across retries. The continuation and the pending operation share the backing array. The [takt backend](takt.md#completion-results) checks the route on each attempt and replies with the matched `int32` result.

Even with only one send in flight, the loop can send `DA` from `DATA` between `PI` and `NG`. [Finish each frame](../boundary/protocols.md#stream-framing) before starting the next write on that stream.

```go
type sendPart struct {
	kont.Phantom[int32]
	route takt.RouteID
	data  []byte
}

type receipt struct {
	ID, Written int
	Err         error
}

func writeRemaining(id int, route takt.RouteID, data []byte, written int) kont.Expr[receipt] {
	r := receipt{ID: id, Written: written}
	if len(data) == 0 {
		return kont.ExprReturn(r)
	}
	n := min(2, len(data))
	part := sendPart{route: route, data: data[:n:n]}
	return kont.ExprBind(kont.ExprPerform(part), func(res int32) kont.Expr[receipt] {
		switch {
		case res < 0:
			r.Err = uring.CompletionError(res)
		case res == 0:
			r.Err = iox.ErrNoProgress
		case int(res) > n:
			r.Err = fmt.Errorf("send count %d exceeds offer %d", res, n)
		default:
			return writeRemaining(id, route, data[res:], written+int(res))
		}
		return kont.ExprReturn(r)
	})
}
```

For `writeRemaining(7, route, []byte("PING"), 0)`, the first offer is `PI`. A reply of 2 leaves `NG` for the next offer. A short send of 1 leaves `ING`, so the next offer is `IN`. Drive the successor to avoid repeating the prefix. A zero count on a nonempty send stops the write with `iox.ErrNoProgress`. On a failed reply, `Written` preserves the count from earlier sends.

## Outputs and Ownership

| Operation | Effect |
|-----------|--------|
| `Resume` | Returns the result or next suspension. Panics if the handle was already claimed. |
| `TryResume` | A winning claim returns `(value, next, true)`. A lost claim returns `(zero, nil, false)`. |
| `Discard` | Releases a pending continuation without resuming it. A call on a claimed handle has no effect. |
| `TryDiscard` | Returns true only when this call claimed the suspension and released its continuation. |

The combined call count for these methods must fit in a `uintptr` on each handle. If another resume wins, its callback may still be reading the buffer when a competing call returns. Reuse the buffer after its last callback use and its kernel release condition. The caller owns cancellation and draining. [Suspension contract](https://github.com/hayabusa-cloud/kont/blob/v0.2.3/step.go#L13-L99) · [One-shot recipe](../recipes/oneshot.md)

## Cost Obligations

Inspect captures, frames, suspension allocation, pooling, first use, and cleanup. Prepare dispatch state before hot loops when required. Measure cost separately from `Reify`/`Reflect` correspondence.

## Sources

Read `code.hybscloud.com/kont`, especially `step.go`, `frame.go`, `pool.go`, `bridge.go`, `effect.go`, and `resource.go`. [Public API](https://pkg.go.dev/code.hybscloud.com/kont@v0.2.3) · [Typed operation](https://github.com/hayabusa-cloud/kont/blob/v0.2.3/effect.go#L25-L42) · [ExprBind](https://github.com/hayabusa-cloud/kont/blob/v0.2.3/trampoline.go#L282-L289) · [Revision requirements](../verify.md#read-sources)
