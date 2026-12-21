# One-Shot Suspension with kont

## Use When

A computation stops at an effect and needs one resumption. Repeated CQEs require a stream route.

## Owns

`kont` owns affine suspensions and continuation frames. The caller owns requests, payloads, contexts, and retirement.

<a id="operational-contract"></a>

## Inputs and Preconditions

Use `Step` for a `Cont` or `StepExpr` for an `Expr`. A nil suspension marks completion, even for a nil result. Share the returned `*kont.Suspension` pointer. Copying the pending struct lets both copies claim the same continuation. Resume with the matched operation result.

For deferred resumption, copy the fields the continuation needs or keep the borrowed SQE target live and its fields stable through decoding. Retain referenced payloads independently. [Completion retention](../boundary/sqe-cqe.md#completion-retention)

## Continue a Stream Write

For the [write receipt](../recipes/protocol.md#deliver-a-write-receipt), `sendPart` carries the unsent bytes and `kont.Phantom[int32]` declares the reply type. The [takt backend](takt.md#completion-results) sends a prefix of `data` and replies with the matched `Res`. A positive count consumes exactly that prefix. This caller treats zero on a nonempty send as a stall and returns the total already written on error.

```go
type sendPart struct {
	kont.Phantom[int32]
	data []byte
}

type receipt struct {
	ID, Written int
	Err         error
}

func writeRemaining(id int, data []byte, written int) kont.Expr[receipt] {
	r := receipt{ID: id, Written: written}
	if len(data) == 0 {
		return kont.ExprReturn(r)
	}
	return kont.ExprBind(kont.ExprPerform(sendPart{data: data}), func(res int32) kont.Expr[receipt] {
		switch {
		case res < 0:
			r.Err = uring.CompletionError(res)
		case res == 0:
			r.Err = iox.ErrNoProgress
		case int(res) > len(data):
			r.Err = fmt.Errorf("send count %d exceeds remainder %d", res, len(data))
		default:
			return writeRemaining(id, data[res:], written+int(res))
		}
		return kont.ExprReturn(r)
	})
}
```

For `writeRemaining(7, []byte("PING"), 0)`, a reply of 2 consumes the first suspension. Its successor holds `NG`. Let the loop drive that successor. Restarting the expression could send `PI` twice.

## Outputs and Ownership

| Operation | Effect |
|-----------|--------|
| `Resume` | Returns the result or next suspension. Panics if the handle was already claimed. |
| `TryResume` | A winning claim returns `(value, next, true)`. A lost claim returns `(zero, nil, false)`. |
| `Discard` | Releases a pending continuation without running it. A call on a claimed handle has no effect. |

The combined call count for these methods must fit in a `uintptr` on each handle. If another resume wins, its callback may still be reading the buffer when `TryResume` loses or `Discard` returns. Reuse the buffer after its last callback use and its kernel release condition. The caller owns cancellation and draining. [Suspension contract](https://github.com/hayabusa-cloud/kont/blob/v0.2.1/step.go#L13-L86) · [One-shot recipe](../recipes/oneshot.md)

## Cost Obligations

Inspect captures, frames, suspension allocation, pooling, first use, and cleanup. Prepare dispatch state before hot loops when required. Measure cost separately from `Reify`/`Reflect` correspondence.

## Sources

Read `code.hybscloud.com/kont`, especially `step.go`, `frame.go`, `pool.go`, `bridge.go`, `effect.go`, and `resource.go`. [Public API](https://pkg.go.dev/code.hybscloud.com/kont) · [Typed operation](https://github.com/hayabusa-cloud/kont/blob/v0.2.1/effect.go#L139-L149) · [ExprBind](https://github.com/hayabusa-cloud/kont/blob/v0.2.1/trampoline.go#L282-L288) · [Revision requirements](../verify.md#read-sources)
