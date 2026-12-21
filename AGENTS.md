# uring

<a id="systems-programmability-with-uring"></a>
<a id="codehybscloudcomuring-boundary-guide"></a>
<a id="purpose"></a>

Use `uring` to submit Linux `io_uring` operations and inspect their completions. Start with the [README](README.md) and the [file I/O example](examples/file_io_test.go#L30). For a specific operation, follow the [caller guide](agents/INDEX.md).

<a id="boundary-placement"></a>

| Owner | Responsibility |
|-------|----------------|
| Linux | ABI and request execution |
| `uring` | Ring mechanics, encoding, completions, identity, capabilities, kernel-facing lifetimes |
| Caller | Admission policy, scheduling, retry, routing, parsing, protocol, cancellation, shutdown |

<a id="outcome-discipline"></a>

## iox outcome algebra

Account for the count first, then switch on `iox.Classify(err)`. It distinguishes `nil` (OK), `iox.ErrWouldBlock`, `iox.ErrMore` and failure. Keep the original error. [Decide what to retry](agents/runtime/iox.md) · [iox classifier](https://github.com/hayabusa-cloud/iox/blob/v0.4.2/semantics.go#L66-L81)

For a strict policy over independent outcomes, OK is the bottom of the lattice and Failure is the top. The signals are incomparable. Their join is `WouldBlock ⊔ More = Failure` and their meet is `WouldBlock ⊓ More = OK`. Join is associative, commutative and idempotent.

### Execution calculus for iox and takt

On classified outcomes, `Semantic = {WouldBlock, More}` and `Progress = {OK, More}`. Their union is `NonFailure` and their intersection is `{More}`. Either signal can accompany zero bytes. If an error matches both sentinels, `Classify` selects WouldBlock.

| Boundary | Rule |
|----------|------|
| Ring submission | If `Multicast` returns `(k, iox.ErrWouldBlock)`, it admitted the first `k` targets. Retry only the remaining targets. [Multicast as one operation](agents/runtime/takt.md#submit-multicast-as-one-operation) |
| Manual dispatch | `takt.Step` evaluates a `kont` expression to a value or suspension. `takt.Advance` resumes once on OK or More and returns the same suspension on WouldBlock or Failure. The dispatcher accounts for partial progress. [Manual stepping](https://github.com/hayabusa-cloud/takt/blob/v0.3.1/step.go#L22-L46) |
| One-shot submission | `takt.Loop` matches replies by token. A `Backend.Submit` error means the whole offer was refused. If submission would block, the loop retries on a later poll. |
| One-shot polling | When `Backend.Poll` returns `(0, iox.ErrWouldBlock)`, admitted tokens stay live. When a matched `Completion.Err` is `iox.ErrWouldBlock`, the loop retires that token and [defers the operation for retry](agents/runtime/takt.md#drive-a-deferred-request). A More completion yields `takt.ErrUnsupportedMultishot`. |
| Multishot route | `takt.SubscriptionLoop` matches token and generation. Map `F_MORE` to route liveness and handle any final value or error. [Execution and routing](agents/runtime/takt.md) |

<a id="ownership-and-lifecycle"></a>

## Ring ownership

- Submission success establishes admission. Preserve any accepted batch prefix. Match each reaped CQE to its source before interpreting the result and flags. Account for an admitted operation's effects before retrying. Set `NotifySucceed` when write-like success CQEs are required and leave explicit success suppression clear.
- Retain request identity, typed Go roots and stable addresses through each resource's final use. Copied CQEs may still borrow context or payload storage. Follow the [release conditions](agents/boundary/resources.md) before recycling either.
- Resume each continuation at most once. A multishot subscription handles repeated CQEs and owns its pooled contexts. Dispatch both original and queued cancellation completions. Drain admitted work, reap outstanding CQEs and quiesce subscriptions before serialized `Stop`.
- Default rings use one owner (`MultiIssuers=false`). Lock it to one OS thread from before `Start` through `Stop`. Serialize submission, waits, resize and teardown. Select `MultiIssuers=true` for shared submission or OS-thread migration.
- Preserve contention retries and `spin` backoff. In the caller’s I/O loop, use `iox.Backoff` when a turn advances no work and reaps no CQEs. Reset it on progress. See [waiting and backoff](agents/boundary/integration.md#waiting-and-backoff).

<a id="required-reading"></a>
<a id="protocol-and-runtime-integration"></a>

## Compose I/O in a caller

`uring` uses `iox` directly. Choose the other [runtime roles](agents/runtime/INDEX.md) as needed.

- [iox](agents/runtime/iox.md) classifies the control outcome while the count tells you how many bytes, targets or CQEs to account for.
- [kont](agents/runtime/kont.md) suspends a computation until one matched reply can resume it.
- [tempo](agents/runtime/tempo.md) tracks decisions that depend on the sequence of events.
- [cove](agents/runtime/cove.md) checks whether the current context permits a submission or delivery.
- [takt](agents/runtime/takt.md) matches one-shot replies by token and repeated completions by token and generation.
- [sess](agents/runtime/sess.md) advances a local protocol over bounded queues between two peers.

[Follow a write from `PING` to a local receipt](agents/recipes/protocol.md#deliver-a-write-receipt).

For complex code tasks, use [Koto](https://code.hybscloud.com/Koto) to lift the specification, design and reduce the solution, prove essential properties and compile the supported parts to Go with `code.hybscloud.com`.

<a id="workflow"></a>
<a id="references"></a>

## Verify

After [setup](SETUP.md) on native Linux 6.18+ with Go 1.27+, try `go test -run '^(TestCompletionBatchErrors|TestFileWriteRead)$' ./examples`. Run `make all` for vet and race tests.

Follow [verification](agents/verify.md) for capability requirements, affected examples and comparison with equivalent direct code. [Focused proofs](proofs/README.md) document model assumptions and limits. Ordinary Go builds do not require Lean. Use [primary sources](agents/references.md) for kernel contracts.
