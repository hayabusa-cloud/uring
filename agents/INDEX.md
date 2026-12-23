# uring Guide

<a id="uring-boundary-guide"></a>

[Package entry](../AGENTS.md) · [API overview](../README.md) · [Review the guide](#review-the-guide)

## Choose a Task

<a id="choose-the-task"></a>
<a id="establish-scope"></a>

Start with the [core contracts](core.md). Identify admitted work, pending actions and release conditions, then choose your task.

### Drive the Ring

| Task | Start here |
|------|------------|
| Drive one request | [One-shot I/O](recipes/oneshot.md) · [File write and read](../examples/file_io_test.go#L30) |
| Choose a command after `Start` | [Layout, opcode and target](boundary/encoding.md#setup-and-capabilities) · [TCP example](../README.md#choosing-a-command-after-startup) |
| Retry after `iox.ErrWouldBlock` | [What remains pending](runtime/iox.md#what-wouldblock-leaves-pending) · [Submission, wait or CQE](recipes/oneshot.md#admission) |
| Wait or handle overflow | [Wait modes](boundary/sqe-cqe.md#observation) · [Wait results](boundary/sqe-cqe.md#wait-results) · [Backoff](boundary/integration.md#waiting-and-backoff) |
| Match CQEs on a mixed ring | [Completion origin](boundary/sqe-cqe.md#completion-origin) · [Request identity](boundary/sqe-cqe.md#request-identity) · [Change a poll ID](boundary/sqe-cqe.md#change-a-poll-id) |
| Pause dispatch mid-batch | [Remaining entries](boundary/sqe-cqe.md#batch-and-hot-path-obligations) · [Borrowed fields](boundary/sqe-cqe.md#completion-retention) · [File bindings and payloads](recipes/buffers.md#retained-completions) |
| Interpret results or suppress success CQEs | [Results and flags](boundary/sqe-cqe.md#local-results-and-flags) · [Suppression and linked requests](boundary/sqe-cqe.md#suppressed-completions) |
| Manage timers and deadlines | [Timers and linked deadlines](recipes/lifecycle.md#timers-and-linked-deadlines) · [Update or remove a timer](recipes/lifecycle.md#update-or-remove-a-timer) |
| Resize a live ring | [Serialization, effective sizes and failure](boundary/encoding.md#resize-a-live-ring) |
| Cancel, drain or stop | [Lifecycle](recipes/lifecycle.md) · [Managed cancellation](boundary/resources.md#managed-cancellation) · [Teardown](boundary/resources.md#cancellation-and-teardown) |

### Sockets and Files

| Task | Start here |
|------|------------|
| Set up a listener | [Listener setup](recipes/listener.md) · [Retry BIND or LISTEN](recipes/listener.md#retry-a-prepared-submission) · [Accepted sockets](recipes/listener.md#accept-connections) |
| Accept a connection | [`sock` listener fds and accept results](boundary/files.md#accepted-sockets) · [TCP echo example](../examples/echo_test.go#L108-L114) |
| Dispatch multishot CQEs | [Stream](recipes/stream.md) · [What More keeps live](runtime/iox.md#what-more-keeps-live) · [Accept results](boundary/files.md#accepted-sockets) |
| Rearm or withdraw an accept handler | [Rearm](recipes/stream.md#rearm-a-managed-accept) · [Cancel and retire](recipes/stream.md#cancel-and-retire) |
| Send to multiple targets | [Partial admission and per-target results](recipes/buffers.md#multiple-targets) · [One group reply](runtime/takt.md#submit-multicast-as-one-operation) |
| Receive UDP datagrams | [Truncation, empty datagrams and header reuse](boundary/protocols.md#datagram-receives) · [Final delivery under backpressure](recipes/stream.md#dispatch-each-observation) |
| Pass file descriptors over Unix sockets | [Short sends with rights](boundary/files.md#send-file-descriptors-on-a-unix-stream) · [Received fds and truncation](boundary/files.md#receive-file-descriptors-on-a-unix-socket) · [Peer handoff](recipes/protocol.md#hand-off-received-file-descriptors) |
| Manage fixed files | [Lookup](boundary/files.md#fixed-file-lookup) · [Slot updates](boundary/files.md#updating-slots) · [Inter-ring transfers](boundary/files.md#inter-ring-file-transfers) |

### Buffers and Delivery

| Task | Start here |
|------|------------|
| Register storage or publish buffers | [Registration lifetimes](boundary/resources.md#registration) · [Registered socket buffers](recipes/buffers.md#registered-socket-buffers) · [Buffer publication](recipes/buffers.md#retain-and-publish) |
| Hand off received bytes | [Buffer ownership](recipes/buffers.md) · [Receive bundles](recipes/buffers.md#hand-off-a-receive-bundle) · [Incremental receive](recipes/buffers.md#incremental-receive) |
| Reuse zero-copy storage | [Send and receive](recipes/buffers.md#zero-copy) · [Shared send buffers](boundary/resources.md#shared-send-buffers) · [ZCRX refills](boundary/resources.md#zcrx-refills) |
| Deliver a frame or write receipt | [Protocol recipe](recipes/protocol.md) · [Stream framing](boundary/protocols.md#stream-framing) · [Write receipt](recipes/protocol.md#deliver-a-write-receipt) |

### Caller Runtime

| Task | Start here |
|------|------------|
| Choose a driver | [Runtime roles](runtime/INDEX.md) · [takt dispatch](runtime/takt.md) · [sess endpoints](runtime/sess.md) |
| Resume a pending action | [Loop admission](runtime/takt.md#drive-a-deferred-request) · [kont suspension](runtime/kont.md) · [Endpoint retry](runtime/sess.md#outputs-and-ownership) |
| Guard a send or delivery | [Event history with tempo](runtime/tempo.md#track-a-write-receipt) · [Current permission with cove](runtime/cove.md#guard-a-send) |
| Write an operation adapter | [SQE encoding](boundary/encoding.md) · [Submission](boundary/sqe-cqe.md#submission) · [Counts and control with iox](runtime/iox.md) |

<a id="complete-the-task"></a>

Run the recipe's cases and follow [verification](verify.md), including [cost checks](verify.md#cost). Check [models and source mappings](../proofs/README.md) when changing zero-copy, cancellation, bundles, incremental buffers, CQ ownership or context packing.

## Review the Guide

Review the [core contracts](core.md) and every [boundary definition](boundary/INDEX.md), [caller recipe](recipes/INDEX.md) and [runtime role](runtime/INDEX.md).

Check the [source catalog](references.md), any affected [proof assumptions and source mappings](../proofs/README.md), and the [guide checks](verify.md#guide-checks).
