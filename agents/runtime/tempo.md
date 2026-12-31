# Event History with tempo

## Use When

Use `tempo` when the next caller action depends on earlier events. A completed write can have a receipt ready while permission to publish it changes. A multishot poll and its cancellation can also finish in either order. [Cancellation example](../recipes/lifecycle.md#request-and-observe)

## Owns

A residual is a value representing the state after the events observed so far. `Step(event)` returns its successor. `Observe()` reads the current decision inputs. The caller obtains and orders events, matches CQEs, drives I/O and owns resources. [Residual contract](https://github.com/hayabusa-cloud/tempo/blob/v0.1.3/residual.go#L7-L21)

## Inputs and Preconditions

Give each policy an owner and an initial state. Feed it events for the same command or route generation. Copy the facts the policy needs while the request context is valid. Keep live descriptors, borrowed buffers and pending suspensions with their owners. [Request identity](../boundary/sqe-cqe.md#request-identity)

## Track a Write Receipt

Two send CQEs report two bytes each for `PI` and `NG`. The pending `sess.Send` carries a receipt for four bytes written. A revoked grant can be renewed, so the grant check returns `Hold` while permission is absent. Once shutdown starts, the shutdown check always returns `Reject`.

```go
type receiptEvent uint8

const (
	grantReceipt receiptEvent = iota + 1
	revokeReceipt
	stopReceipts
)

type receiptGrant bool

func (g receiptGrant) Step(e receiptEvent) receiptGrant {
	switch e {
	case grantReceipt:
		return true
	case revokeReceipt:
		return false
	}
	return g
}

func (g receiptGrant) Observe() cove.Decision {
	if g {
		return cove.Permit
	}
	return cove.Hold
}

type receiptStopped bool

func (s receiptStopped) Step(e receiptEvent) receiptStopped { return s || e == stopReceipts }

func (s receiptStopped) Observe() cove.Decision {
	if s {
		return cove.Reject
	}
	return cove.Permit
}
```

Initialize the policy before the first event. One owner serializes updates with attempts to enqueue the [completed receipt](../recipes/protocol.md#deliver-a-write-receipt). Here the peer's queue is full at the first attempt.

```go
policy := tempo.Both(receiptGrant(false), receiptStopped(false))
policy = policy.Step(grantReceipt)
next, decision, err := tryReceipt(ep, pending, policy.Observe())
```

## Outputs and Ownership

The first attempt returns `(pending, cove.Permit, iox.ErrWouldBlock)`. Keep `next`. Apply `policy = policy.Step(revokeReceipt)` and let the peer free a slot. Retrying with `next` and the fresh observation returns `(pending, cove.Hold, nil)`. The queue now has space, but permission has changed.

If permission returns, apply `policy = policy.Step(grantReceipt)` and retry the same send. If shutdown comes first, apply `policy = policy.Step(stopReceipts)`. The combined decision is now `Reject` even while the grant check says `Hold`. Discard the pending send. A later grant cannot reopen publication. [Receipt outcomes](../recipes/protocol.md#deliver-a-write-receipt)

## Cost Obligations

Keep one current product per independently governed receipt or route. `Both` steps both components on the same event. Compare that work with maintaining the same two facts directly.

## Sources

The example uses `tempo` v0.1.3. [Product contract](https://github.com/hayabusa-cloud/tempo/blob/v0.1.3/product.go#L13-L45) · [Context checks](cove.md#outputs-and-ownership)
