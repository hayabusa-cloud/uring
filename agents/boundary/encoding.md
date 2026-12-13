# SQE Encoding and Ring Setup

<a id="encoding-and-admission"></a>

Validate the operation's semantic domain and the destination field width before narrowing, indexing, pointer arithmetic or SQE writes. Start from a zeroed SQE or explicitly overwrite every relevant field; slot reuse must not leak another opcode's values. Use the [pinned kernel sources](../references.md#linux-and-liburing) and current wrapper together.

## Input Domains

| Input | Required domain or distinction |
|-------|--------------------------------|
| Ring entries | `1..32768`, subject to the selected setup and package limits |
| SEND, RECV, SEND_ZC length | Fits a nonnegative signed 32-bit kernel length; a particular wrapper may require positive length |
| Scalar fixed-buffer SEND and RECV | Set `IORING_RECVSEND_FIXED_BUF` in `ioprio` and the registered slot in `buf_index`. Only `IORING_RECVSEND_POLL_FIRST` can accompany it. Leave `IOSQE_BUFFER_SELECT` clear. [Registered socket buffers](../recipes/buffers.md#registered-socket-buffers) |
| Tracked SEND_ZC source | Keep `IORING_SEND_VECTORIZED` clear for a contiguous byte range. Use `SendZC` for a slice with `IORING_RECVSEND_FIXED_BUF` clear. `SendZCFixed` sets the fixed bit and supplies the selected registered slot, including slot zero. [Tracker](../../zc_tracker.go) |
| READV/WRITEV and fixed variants | `1..1024` iovecs; message operations permit `0..1024` |
| Read/write offset | Nonnegative signed 64-bit offset, or `-1` for current position where the API permits it |
| FileAdvise, Fallocate, SyncFileRange offset | Nonnegative; no current-position sentinel. Fallocate length is positive signed 64-bit |
| Timeout count | Unsigned 32-bit in a 64-bit SQE field. It counts qualifying completions for a one-shot timeout and limits expirations for a multishot timeout. [Timer modes](../recipes/lifecycle.md#timers-and-linked-deadlines) |
| FUTEX_WAITV | `1..128` entries; operation flags zero |
| EPOLL_WAIT | Positive signed 32-bit event count; inline timeout stays zero |
| Socket domain/type/protocol and listen backlog | Nonnegative signed 32-bit values; operation-specific flags still apply |
| Shutdown | `SHUT_RD`, `SHUT_WR`, or `SHUT_RDWR` |
| Provided-buffer entry | Length `1..2^32-1`; ring size at most `2^15`; offset within the ring; publish count at most its size |
| Group/index/option | Check the specific table bound and consumer domain before casting; field width alone is insufficient |

Optional option fields use pointers when absence differs from zero. A signed sentinel is appropriate only when the owning API defines it. Preserve existing option fields and helpers. [Options](../../options_unix.go) owns defaults, registered-buffer counts, buffer tiers and group-span limits.

### Direct Files

| Use | Encoding |
|-----|----------|
| Fixed read or poll | Set `IOSQE_FIXED_FILE` and put the zero-based source slot in `fd`. Slot zero encodes as zero. |
| Direct socket, direct accept or `MsgRingFD` destination | An explicit slot `n` encodes as `file_index=n+1`. `IORING_FILE_INDEX_ALLOC` passes through unchanged. Reject the adjacent value whose increment would collide with it. Direct multishot accept requires allocation. |
| `FixedFdInstall` | Supply the zero-based source slot. The wrapper sets `IOSQE_FIXED_FILE`. Installation flags are zero or `IORING_FIXED_FD_NO_CLOEXEC`. |

On `SOCKET` and `ACCEPT`, the Direct context's `BufGroup` can carry a caller tag in `user_data`. Both operations require a zero SQE `buf_index`, including when they create a registered descriptor. [Linux accept](https://github.com/torvalds/linux/blob/v6.18/io_uring/net.c#L1610-L1632) · [Linux socket](https://github.com/torvalds/linux/blob/v6.18/io_uring/net.c#L1705-L1723)

Direct sockets reject `SOCK_CLOEXEC`. A task-local registered-ring index selects a ring in the current Linux task. [File ownership and results](files.md) · [Operation encoding](../../operations_linux.go)

`FILES_UPDATE` offsets fit unsigned 32 bits, including the allocation sentinel. The array is both input and, in allocation mode, output. [Registration array lifetimes](resources.md#registration)

### Receive Shape

`Receive` and `ReceiveFD` with a nonempty caller buffer use `MSG_WAITALL`. `WithOffset(off)` sets the start within the slice. The requested length defaults to `len(buf)-off`. Use `WithN(n)` for an explicit length, including zero. A nil buffer selects a provided-buffer group with zero message flags. [ReceiveFD](../../interface_linux.go#L676) · [Socket options](../../interface_internal.go#L225)

Multishot RECV uses buffer selection, zero address, zero message flags and a nonnegative signed 32-bit cap. `SubmitReceiveMultishot` and its FD variant take a nil buffer and derive the group from the fd and size. `WithReadBufferSize(0)` selects the default size class with no per-completion byte cap. Managed `ReceiveMultishot` takes the group from its context and submits a zero cap.

Incremental receive is a one-shot selected-buffer RECV with positive signed 32-bit length, zero address and zero message flags. Its per-ID offsets belong to one receiver bound before the group's first receive. Bundles follow publication order. See [buffer ownership](resources.md#provided-buffers).

## Field Maps

These easily confused mappings retain their opcode-specific meanings. All other rejected/reserved fields must also be zero.

| Opcode | Required assignments | Required zeros |
|--------|----------------------|----------------|
| TIMEOUT, LINK_TIMEOUT | `addr` holds the timer argument, `len=1`. TIMEOUT uses `off` for the count. | LINK_TIMEOUT `off` |
| TIMEOUT_REMOVE with UPDATE | `addr` holds the target ID, `addr2` ([Off](../../sqe_view_unix.go#L116)) holds the new timer argument | `len` |
| WAITID | `len=idtype`, `fd=id`, `file_index=options`, `addr2=infop` | `addr`, `buf_index`, `addr3`, `waitid_flags` |
| FUTEX_WAITV | `addr=vector`, `len=count` | `fd`, `buf_index`, `file_index`, `addr2`, `futex_flags`, `addr3` |
| FILES_UPDATE | `fd=-1`, `off=offset`, `addr=fds`, `len=count` | `rw_flags`, `splice_fd_in` |
| RECV_ZC | `fd=socket`, `ioprio=receive flags`, `len=length`, `zcrx_ifq_idx=queue` | `addr`, `addr2`, `addr3`, `msg_flags` |
| READ_MULTISHOT | `fd`, `off`, selected `buf_index`; set buffer selection | `addr`, `len` |

Read the [timer flags](../../sqe_view_unix.go#L154) before interpreting the argument. With `IORING_TIMEOUT_IMMEDIATE_ARG` it holds nanoseconds. Otherwise it points to a timespec. [Timer options](../recipes/lifecycle.md#timers-and-linked-deadlines)

WAITID accepts `P_ALL`, `P_PID`, `P_PGID`, or `P_PIDFD`. IDs fit signed 32-bit: PID is positive; PGID/PIDFD are nonnegative; P_ALL ignores the ID. Options require at least one of `WEXITED`, `WSTOPPED`, `WCONTINUED` and only supported wait bits. RECV_ZC length/queue are unsigned 32-bit; receive flags require multishot, optionally poll-first.

## Setup and Capabilities

The default `MultiIssuers=false` requires one owner locked to an OS thread from before `Start` through `Stop`, including submission, enter/wait and resize. `New` creates a disabled ring; `Start` binds the issuer when enabling it. This mode avoids shared-submit synchronization. Select `MultiIssuers=true` for shared submission or Linux-task migration. Never treat wrong-issuer `EEXIST` as success or would-block.

After `Start`, use `SupportsOpcode` to check a request against the cached probe. `QueryOpcodes` reports exclusive bounds and flag masks. An opcode below `NrRequestOpcodes` can still be unsupported. Check that `ResultSize` covers each field you read. [Query and probe tests](../../io_uring_linux_test.go#L28)

`QuerySCQ` describes the shared ring header. Use `ring.Features` for the current entry counts and SQE width. `QueryZCRX` describes kernel capabilities and the refill queue header. Device support still depends on registration. Both queries return nil and `ErrNotSupported` when unavailable. [Layout tests](../../optional_features_linux_test.go#L323)

`SqeFlags` covers common `IOSQE_*` flags. Check operation-specific flags, setup, registration, target and wrapper support separately. Optional SQE128 changes the SQE stride. Context retention still copies only the 64-byte base SQE. Extended user bytes belong to the context.

Choose the command representation once after startup. The opcode below also identifies the operation in a direct completion context.

| Method | SQE bytes | Request opcode | Command data |
|--------|-----------|----------------|--------------|
| `UringCmd` | 64 or 128 | `IORING_OP_URING_CMD` | Keep the addressed bytes live through completion |
| `UringCmdInline` | 128 | `IORING_OP_URING_CMD` | Copy up to 80 bytes into the SQE |
| `UringCmd128` | 128 | `IORING_OP_URING_CMD128` | Copy up to 80 bytes into the SQE |

In the [TCP example](../../README.md#choosing-a-command-after-startup), `SIOCINQ` needs no data. Inspect the matched CQE for the unread byte count or error. A pipe can reject the same command without changing the probe. [Command tests](../../optional_features_linux_test.go#L24)

Version strings alone establish no usable capability. ZCRX control/query records and receive-page sizing depend on the actual kernel feature result and wrapper path.

### Resize a Live Ring

For live resize, leave `MultiIssuers` and `HybridPolling` at their default `false` values. This enables `IORING_SETUP_DEFER_TASKRUN`, which `ResizeRings` requires. [Ring setup](../../interface_linux.go#L162-L183) · [Resize requirements](https://github.com/axboe/liburing/blob/liburing-2.13/man/io_uring_resize_rings.3#L50-L55)

Call `ResizeRings(sq, cq)` from the OS thread that called `Start`. Serialize resize with submission, waits and `Stop`. Resolve any CQ overflow first. Zero `sq` keeps the current SQ size. Zero `cq` requests twice the resulting SQ size. Linux rounds nonzero sizes up to powers of two within kernel limits. On success, read the capacities from `Features.SQEntries` and `Features.CQEntries`. Context pools keep their original capacities. [ResizeRings](../../interface_linux.go#L1651)

A successful resize preserves queued submissions and unread completions, including their entry widths and request identities, even when SQ capacity changes in either layout. [Queued submissions](../../resize_linux_test.go#L55) · [Unread completions](../../resize_completion_linux_test.go)

When a slot moves, resize updates [pointers to its timespec](../../resize_internal_linux_test.go#L65) in the SQE and retained context. [Immediate nanoseconds](../../resize_internal_linux_test.go#L172) and update target IDs stay unchanged.

A size rejection leaves the original ring usable. If the effective CQ is smaller than the SQ, `uring.ErrInvalidParam` means the requested sizes must change. If the sizes are valid but either queue holds more entries than will fit, `zcall.EOVERFLOW` means the caller can retry after driving submissions, reaping completions or requesting more space. [Rejected shrink and retry](../../resize_linux_test.go#L178)

For example, grow the CQ between batches with `ring.ResizeRings(0, largerCQ)`. When `ring.SQAvailable() == ring.Features.SQEntries`, Linux has consumed every queued SQE. Earlier requests can still be in flight, and the CQ can hold unread completions. [SQAvailable](../../interface_linux.go#L420) · [CQ growth with live work](../../integration_linux_test.go#L878)

If remapping fails after Linux commits the resize, `uring` closes the ring. [Failure handling](../../submit_state_linux_test.go#L1307)

## Registration

- Preserve typed pointers in temporary registration records until the syscall; match the kernel ABI layout. Distinguish [metadata and backing lifetimes](resources.md#registration).
- Preserve syscall counts and nested query result/size fields. A successful query syscall does not imply every record succeeded.
- For synchronous `RegisterFilesUpdate`, validate a nonempty range against table capacity and reject descriptors below `-1`. Linux owns slot contents. Return its processed count. [Partial updates and first-entry failures](files.md#updating-slots)
- Clone buffers from a known source registration and preserve the destination's local view. A registered-ring index names a task-local binding; retain that task/source correspondence.
- NAPI unregister uses `nr_args=1`; ZCRX control uses `nr_args=0`. Do not infer one registration's calling convention from another.
- Keep registered storage live through all kernel access and unregister/teardown. Refill ZCRX only from delivered references. A zero `ChunkSize` requests the system page size. Every explicit size requires `ZCRX_FEATURE_RX_PAGE_SIZE`, even one system page. `NewZCRXReceiver` checks the feature before interface lookup and mapping. It preserves query errors. [Registration](../../interface_linux.go#L1285-L1312) · [Receiver setup](../../zcrx_receiver_linux.go#L244-L271)

Sources: [operation encoding](../../operations_linux.go), [public wrappers](../../interface_linux.go), [ring setup and registration](../../io_uring_linux.go), [submission retention](../../submit_state.go), [kernel sources](../references.md). Validate applicable boundary cases and failure paths under [verification](../verify.md).
