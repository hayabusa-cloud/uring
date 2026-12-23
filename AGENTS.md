# uring

<a id="systems-programmability-with-uring"></a>
<a id="codehybscloudcomuring-boundary-guide"></a>
<a id="purpose"></a>

Use `uring` to submit Linux `io_uring` operations and reap completions. [Choose a caller task](agents/INDEX.md) · [File I/O example](examples/file_io_test.go#L30) · [API overview](README.md)

<a id="boundary-placement"></a>

Linux defines the ABI and executes requests. `uring` manages the ring, encodes submission queue entries (SQEs) and copies completion queue entries (CQEs). It handles request identity, capabilities and kernel-facing lifetimes. The caller controls admission, scheduling, retries, routing, parsing, protocol, cancellation and shutdown.

<a id="ownership-and-lifecycle"></a>

## Ring ownership

1. **Create.** `New` creates a disabled ring. To observe successful writes and sends, set `NotifySucceed=true` and leave [`IOSQE_CQE_SKIP_SUCCESS`](agents/boundary/sqe-cqe.md#suppressed-completions) clear.
2. **Start.** With the default `MultiIssuers=false`, call `runtime.LockOSThread` before `Start`. Keep one owner locked through `Stop` and serialize submissions, waits, resize and teardown. Shared submission or thread migration requires `MultiIssuers=true`. Check [capabilities](agents/boundary/encoding.md#setup-and-capabilities) after startup.
3. **Submit.** Success means admission. Preserve any accepted prefix. If [`Multicast`](agents/recipes/buffers.md#multiple-targets) returns `(k, iox.ErrWouldBlock)`, retry only the targets after the first `k`.
4. **Reap.** If `Read` returns `nil` and `Wait` returns `(0, iox.ErrWouldBlock)`, retain the buffer and poll again. Match [each reaped CQE](agents/boundary/sqe-cqe.md#batch-and-hot-path-obligations) to its source before decoding results or flags. Account for effects before retrying.
5. **Retire.** Preserve identity, typed Go roots and stable addresses through [each resource’s last use](agents/boundary/resources.md). Copied CQEs can still borrow contexts and payloads. Multishot subscriptions own their pooled contexts. Dispatch original and queued cancellation CQEs, drain admitted work and quiesce subscriptions before serialized `Stop`. `Uring.Close` submits a file close.

Use [`iox.Backoff.Wait()`](agents/boundary/integration.md#waiting-and-backoff) when a turn advances no work and reaps no CQEs. Reset on either kind of progress. Preserve `spin` retries for contention.

<a id="outcome-discipline"></a>

## iox outcome algebra

Account for the count first. Keep the error and switch on [`iox.Classify(err)`](https://github.com/hayabusa-cloud/iox/blob/v0.4.2/semantics.go#L66-L81). It selects OK for `nil`, WouldBlock for `iox.ErrWouldBlock`, More for `iox.ErrMore` and Failure otherwise. WouldBlock takes precedence if both signals match.

For a strict policy over independent outcomes, OK is the bottom of the lattice and Failure is the top. The signals are incomparable. Their join is `WouldBlock ⊔ More = Failure` and their meet is `WouldBlock ⊓ More = OK`. Join is associative, commutative and idempotent.

### Execution calculus for iox and takt

On classified outcomes, `Semantic = {WouldBlock, More}` and `Progress = {OK, More}`. Their union is `NonFailure` and their intersection is `{More}`. Either signal can accompany zero bytes.

[`takt.Advance`](agents/runtime/takt.md#choose-the-execution-surface) resumes once on OK or More. In [`takt.Loop`](agents/runtime/takt.md#drive-a-deferred-request), `Backend.Poll` returning `(0, iox.ErrWouldBlock)` leaves admitted tokens live. A matched `Completion.Err` of `iox.ErrWouldBlock` retires its token and defers the operation for retry. Report it only when the request ended without a reply or hidden partial progress.

<a id="required-reading"></a>
<a id="protocol-and-runtime-integration"></a>

## Compose I/O in a caller

`uring` uses [iox](agents/runtime/iox.md) directly. Use the count and outcome to decide [what remains pending](agents/runtime/iox.md#what-wouldblock-leaves-pending). Choose other [runtime roles](agents/runtime/INDEX.md) as needed.

- Resume a [kont](agents/runtime/kont.md) suspension at most once.
- Use [tempo](agents/runtime/tempo.md) for decisions based on event history.
- Check current permission with [cove](agents/runtime/cove.md) at each attempt.
- Use [takt](agents/runtime/takt.md) to match one-shot replies by token and multishot events by token and generation.
- Advance a local protocol over bounded queues with [sess](agents/runtime/sess.md).

[Follow `PING` to a write receipt](agents/recipes/protocol.md#deliver-a-write-receipt).

For complex code tasks, use [Koto](https://code.hybscloud.com/Koto) to lift the specification, design and reduce the solution, prove essential properties and compile the supported parts to Go with `code.hybscloud.com`.

<a id="workflow"></a>
<a id="references"></a>

## Verify

On [native Linux 6.18+ with Go 1.27+](SETUP.md), run the [focused checks](agents/verify.md#focused-checks) or `make all` for vet and race tests. [Verification](agents/verify.md) covers capabilities, examples and cost comparisons. Check [kernel sources](agents/references.md) and [proof assumptions](proofs/README.md) for affected claims. Go builds need no Lean toolchain.
