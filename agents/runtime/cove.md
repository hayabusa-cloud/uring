# Context Checks with cove

## Use When

Use `cove` before a native submission, a resumption or an enqueue whose permission can change. Keep the checked condition valid through that action.

## Owns

`cove` carries context values, checks requirements and context transitions, and reports diagnostics. The caller chooses requirements, checks them at use, and handles rejection.

<a id="operational-contract"></a>

## Inputs and Preconditions

Use [`cove.Need`](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/req.go#L7-L16) for a yes-or-no check. Use [`cove.Decision`](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/decision.go#L7-L19) when the caller must distinguish waiting (`Hold`) from final refusal (`Reject`). Only `Permit` allows an attempt.

Check route generation, buffer epoch, fd liveness, protocol phase and shutdown state at use. Cache only facts preserved across the allowed context changes. A registration can expire. A capability check applies to the ring and environment where it ran.

## Guard a Send

Each [`sendPart`](kont.md#continue-a-stream-write) carries the write's original [`takt.RouteID`](https://github.com/hayabusa-cloud/takt/blob/v0.3.2/subscription_backend.go#L12-L40). The ring owner reads the current route on each offer and serializes changes with submission. Retirement clears the binding or installs a fresh generation, even when the fd is reused. The route identifies the stream. Each admitted send also needs its own [request identity](../boundary/sqe-cqe.md#request-identity).

```go
type sendRoute struct {
	id      takt.RouteID
	fd      iofd.FD
	granted bool
}

func (r sendRoute) offer(ring *uring.Uring, request uring.SQEContext, part sendPart) (cove.Decision, error) {
	if part.route.IsZero() || r.id != part.route {
		return cove.Reject, nil
	}
	if !r.granted {
		return cove.Hold, nil
	}
	return cove.Permit, ring.SendFD(request, r.fd, part.data)
}
```

| Offer result | Next action |
|--------------|-------------|
| `Reject, nil` | End the old write. Never send its suffix on the replacement route. |
| `Hold, nil` | Keep the suffix. Wake on a grant or route retirement. |
| `Permit, iox.ErrWouldBlock` | The SQ was full. Drive the ring and recheck the route before retrying. |
| `Permit`, other [submission error](../../operations_linux.go#L522-L528) | Handle the failure. This offer has no CQE. |
| `Permit, nil` | The ring accepted the send. Reap its CQE even if permission changes. |

Enable [`NotifySucceed`](../../interface_linux.go#L69-L71) at ring creation. For a process fd that [fits Direct mode](../../ctx_unix.go#L136-L148), use `uring.PackDirect(uring.IORING_OP_SEND, 0, tag, int32(r.fd))` with a distinct live `uint16` tag. Zero flags keep `IOSQE_FIXED_FILE` and `IOSQE_CQE_SKIP_SUCCESS` clear. Match the [submitted fd and flags](../../interface_linux.go#L760-L771) and [opcode](../../operations_linux.go#L522-L528). Keep the fd open and the payload rooted, address-stable and immutable through the CQE. [Storage lifetime](../boundary/resources.md#retain-before-submit)

In [`takt.Backend.Submit`](takt.md#drive-a-deferred-request), return `iox.ErrWouldBlock` on `Hold` or a full SQ. An ordinary `Submit` error aborts the whole loop. On `Reject`, a shared backend can fail just this write by queuing a [local reply](takt.md#completion-results) with `Value: -int32(uring.ECANCELED)` and `Err: uring.ErrCanceled` under a fresh token. Return that token and `nil`. No SQE was submitted.

## Outputs and Ownership

**Before dispatch**, `step.Observe(current, pending).PendingIf(req)` checks a non-nil requirement once when pending and skips it on completion. Copies of a view share one claim. A consumed alias can still hold a non-nil pointer. Recheck with a fresh context after a wait. [View contract](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/step/step.go#L23-L79) · [Receipt delivery](../recipes/protocol.md#deliver-a-write-receipt)

**With a reply already available**, `step.ResumeIf` checks a boolean requirement. On `false`, keep the suspension and reply. `step.ResumeWhen` checks both context and reply. It delivers on `Permit` and leaves both with the caller on `Hold` or `Reject`. Retry on `Hold` and settle the claim and reply on `Reject`. Go evaluates the reply argument before either check. [Reply delivery](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/step/step.go#L113-L151)

Keep only the successor after resumption. `View.Resume` preserves the context and `ResumeWith` maps it after the continuation runs. Discarding the suspension leaves outstanding I/O with the caller. [Resumption and discard](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/step/step.go#L91-L111)

## Strict Verification Pattern

1. Copy the matched completion facts and identify the submission and current contexts.
2. For a named requirement, inspect `OK()` and `FailedRule()` on the report from `cove.CheckRule(current, rule)`. [Named rules](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/rule.go#L60-L81)
3. In `code.hybscloud.com/cove/world`, `order.Extends(before, after)` checks one transition. `world.Total` admits every transition. An epoch can increase while a grant is revoked. Use `world.Force(order, req).HoldsAcross(before, after)` to require permission at both ends. Track any intervening revocation that matters as an [event](tempo.md#track-a-write-receipt). [Transition checks](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/world/world.go#L37-L87)
4. Bind the order and initial credit with `world.Start` or `world.StartExpr`. Before dispatch, use `CanResumeTo(after)` to check for a pending operation, positive credit and an allowed transition. `ResumeTo(reply, after)` repeats these checks and panics if any fail. Success spends one credit even on completion. [Indexed resumption](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/world/frontier.go#L83-L104)
5. Define the result predicate with `world.Relate` using the same order. `relation.CheckCompleted(frontier, result)` returns false while pending. Supply the actual result from that trace for the check at the final context and remaining credit. [Completion check](https://github.com/hayabusa-cloud/cove/blob/v0.3.0/world/world.go#L177-L183)

## Cost Obligations

Count context copies, captures, diagnostics, and dynamic checks in both implementations. Inspect generated code before claiming that a runtime check disappears.

## Sources

[cove v0.3.0](https://pkg.go.dev/code.hybscloud.com/cove@v0.3.0) · [step](https://pkg.go.dev/code.hybscloud.com/cove@v0.3.0/step) · [world](https://pkg.go.dev/code.hybscloud.com/cove@v0.3.0/world) · [Revision requirements](../verify.md#read-sources)
