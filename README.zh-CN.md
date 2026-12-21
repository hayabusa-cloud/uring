# uring

[![Go Reference](https://pkg.go.dev/badge/code.hybscloud.com/uring.svg)](https://pkg.go.dev/code.hybscloud.com/uring)
[![Benchmarks](https://github.com/hayabusa-cloud/uring/actions/workflows/benchmarks.yml/badge.svg)](https://github.com/hayabusa-cloud/uring/actions/workflows/benchmarks.yml)
[![Codecov](https://codecov.io/gh/hayabusa-cloud/uring/graph/badge.svg)](https://codecov.io/gh/hayabusa-cloud/uring)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](https://opensource.org/licenses/MIT)

在 Go 中使用 Linux 6.18 及以上版本的 `io_uring` 进行异步文件和套接字 I/O。

语言: [English](./README.md) | **简体中文** | [Español](./README.es.md) | [日本語](./README.ja.md) | [Français](./README.fr.md)

## 概述

Go 程序可以使用 `uring` 包，通过 Linux 的 `io_uring` 提交异步 I/O 请求，并将每个完成事件与原请求对应起来。

在 Proactor 模型中，程序先提交操作，稍后再获取结果。`Read` 返回 `nil` 时，ring 已将请求发布到提交队列中，对应的条目称为 SQE。Linux 执行读取操作，将结果写入完成队列条目（CQE）。`Wait` 将当前可用的 CQE 复制到 `CQEView` 切片中。

如果连续提交两个相互独立的读取请求，后提交的请求可能先完成。Linux 会在 CQE 中原样返回对应 SQE 的 `user_data`。为两个请求选择 `SQEContext` 时，请确保 `Read` 设置操作码后，两者的 `user_data` 仍然不同。这样就能用 `cqe.Context()` 找到对应的缓冲区。如果两者相同，请先处理第一个请求的 CQE，再提交第二个请求。

`Uring` 类型还支持缓冲区注册、不同尺寸的缓冲区组和监听套接字的初始化。使用 multishot 操作时，一个请求可以产生多个完成事件。

## 安装

构建 `uring` 需要 Go 1.27 或更高版本，使用内核的 `io_uring` 需要 Linux 6.18 或更高版本。先检查当前运行的内核版本。

```bash
uname -r
```

`uring` 假定运行环境满足 6.18+ 基线，且不为旧内核保留任何回退分支。请直接启动满足要求的内核，而不是期待此包内部提供兼容分支。

Debian 13 的稳定源中内核版本可能仍低于 6.18。需要升级时请参见下文 [Debian 13 内核升级](#debian-13-内核升级) 一节。

```bash
go get code.hybscloud.com/uring
```

### Debian 13 内核升级

Debian 13 稳定版默认提供的内核为 6.12，`trixie-backports` 软件源提供经过 Debian 打包的 6.18+ 内核。详细步骤见 [SETUP.md](./SETUP.md)。

### 常见问题排查

Ring 创建可能返回 `ENOMEM`、`EPERM` 或 `ENOSYS`，分别对应 memlock 上限、sysctl 配置或内核支持等问题。[Docker 的默认 seccomp 配置](https://docs.docker.com/engine/security/seccomp/) 会阻止 `io_uring` 系统调用。诊断与解决方法见 [SETUP.md](./SETUP.md)。

## 调用方指南

[文件 I/O 示例](./examples/file_io_test.go#L30)展示了如何从 `Start` 到 `Stop` 直接驱动 ring。在[混合批次示例](./examples/completion_test.go#L22)中，文件以只写方式打开，调用 `Read` 仍然返回 `nil`。对应 CQE 的 `Res` 字段随后报告 `-EBADF`。`Wait` 返回复制的 CQE 数量，失败的请求也计入其中，因此要逐条检查。

在 [`code.hybscloud.com/iox`](./AGENTS.md#outcome-discipline) 中，`iox.ErrWouldBlock` 表示需要等待资源就绪或有可用空间才能继续。请先检查返回的计数。例如，`Multicast` 返回 `(k, iox.ErrWouldBlock)` 时，ring 已接受前 `k` 个目标的发送请求。队列有空位后，只需重试其余目标。

对于 multishot 请求，`IORING_CQE_F_MORE` 表示同一请求还可能有后续 CQE。是否用 `iox.ErrMore` 表示应用层的逻辑操作仍在进行，由调用方协议决定。订阅会保留从池中取得的上下文，直到调用方处理完原请求的终止 CQE 和所有已入队的取消 CQE。

重试前，先确认操作中哪些步骤已经生效。例如，`MsgRingFD` 在目标 ring 中安装文件后，仍可能在源 ring 上报告 `-EOVERFLOW`。参见[文件传递后的恢复](./agents/boundary/resources.md#inter-ring-file-transfers)。

[按操作查阅指南](./agents/INDEX.md) · [所有权与验证](./AGENTS.md)

## Ring 生命周期

`New` 创建尚未启动的 ring 及其上下文池。默认配置为 `MultiIssuers=false`，所有者 goroutine 须在 `Start` 前绑定到一个 OS 线程，并保持绑定直到 `Stop`。调用 `Start` 注册资源并启用提交。

下例中的 `file` 已打开，可供读取。注册缓冲区由 ring 持有，地址在 `Stop` 前保持不变。读取成功后，`handle` 会在缓冲区复用前处理读到的字节。

如果 `Wait` 返回 `(0, iox.ErrWouldBlock)`，表示暂时没有可取的完成事件。保持文件打开，保留缓冲区，使用 `iox.Backoff` 退避后再次调用 `Wait`。不要重复提交读取请求。

本示例遇到不可恢复的错误时通过 `log.Fatal` 退出进程。服务程序须保留未完成的请求，并在销毁 ring 前等待并处理全部完成事件。

```go
runtime.LockOSThread()
defer runtime.UnlockOSThread()

ring, err := uring.New(func(o *uring.Options) {
	o.Entries = uring.EntriesMedium
	o.NotifySucceed = true
})
if err != nil {
	log.Fatal(err)
}

if err := ring.Start(); err != nil {
	log.Fatal(err)
}

fd := iofd.FD(file.Fd()) // 借用的 FD；file 保留关闭责任。
buf := ring.RegisteredBuffer(0)
ctx := uring.PackDirect(uring.IORING_OP_READ, 0, 0, 0).WithFD(fd)
if err := ring.Read(ctx, buf); err != nil {
	log.Fatal(err)
}

var cqes [1]uring.CQEView // Only one request is outstanding.
var backoff iox.Backoff
for {
	n, err := ring.Wait(cqes[:])
	if err != nil && !iox.IsWouldBlock(err) {
		log.Fatal(err)
	}
	if n == 0 {
		backoff.Wait()
		continue
	}

	backoff.Reset()
	break
}

cqe := cqes[0]
if cqe.Op() != uring.IORING_OP_READ || cqe.FD() != fd {
	log.Fatalf("unexpected completion: op=%d fd=%d", cqe.Op(), cqe.FD())
}
runtime.KeepAlive(file) // 读取完成前，让持有该 FD 的 file 保持可达。
completionErr := cqe.Err()
if completionErr == nil {
	handle(buf[:int(cqe.Res)])
}
if err := ring.Stop(); err != nil {
	log.Fatal(err)
}
if completionErr != nil {
	log.Fatal(completionErr)
}
```

`Wait` 先将待提交的请求交给内核，再收取完成事件。在默认配置下，即使提交队列为空，它也会调用 `io_uring_enter` 推进内核延迟执行的任务。对于单一提交者 ring，须将 `Wait`、`WaitDirect`、`WaitExtended` 与其他访问提交状态的操作串行执行。

调用 `Stop` 前，须终止所有 multishot 订阅，等待进行中的操作结束，并处理所有剩余的 CQE。`Stop` 是幂等操作，关闭后的 ring 永久不可用。

## 类型与操作

| 类型                    | 作用                               |
|-----------------------|----------------------------------|
| `Uring`               | Ring 的初始化、提交、完成回收及操作方法           |
| `Features` | 已映射的 SQE 宽度和队列容量。用 `Uring.SupportsOpcode` 查询内核对单个 opcode 的支持。 |
| `Options`             | Ring 条目数、注册缓冲区预算、缓冲区组配置及完成事件可见性  |
| `SQEContext`          | 存储于 `user_data` 的紧凑提交上下文 |
| `CQEView`             | 已复制完成描述符，提供解码访问器；模式相关目标仍为借用 |
| `ListenerOp`          | 监听器创建操作的句柄，持有 FD 并提供 accept 辅助方法 |
| `BundleIterator`      | 遍历 bundle 接收中消耗的缓冲区              |
| `BufferRing`          | 显式注册的不透明提供缓冲区环；`Add` 暂存，`Advance` 发布 |
| `IncrementalReceiver` | 管理增量缓冲区环接收（`IOU_PBUF_RING_INC`）  |
| `ZCTracker`           | 跟踪零拷贝发送的通知与回退生命周期              |
| `ContextPools`        | Indirect 与 extended 提交上下文的对象池    |
| `ZCRXReceiver`        | NIC RX 队列零拷贝接收的生命周期管理            |
| `ZCRXConfig`          | ZCRX 接收实例的配置                     |
| `ZCRXHandler`         | ZCRX 数据、错误及关闭的回调接口               |
| `ZCRXBuffer`          | 已交付的零拷贝接收视图，由调用方通过回填队列归还        |

操作一览：

| 领域 | 方法 |
|------|------|
| 套接字 | `TCP4Socket`, `TCP6Socket`, `UDP4Socket`, `UDP6Socket`, `UDPLITE4Socket`, `UDPLITE6Socket`, `SCTP4Socket`, `SCTP6Socket`, `UnixSocket`, `SocketRaw`，以及 `*Direct` 变体 |
| 连接 | `Bind`, `Listen`, `Accept`, `AcceptDirect`, `Connect`, `Shutdown` |
| 套接字 I/O | `Receive`, `Send`, `ReceiveFixedFD`, `SendFixedFD`, `RecvMsg`, `SendMsg`, `SendMsgHeader`, `ReceiveBundle`, `ReceiveZeroCopy`, `Multicast`, `MulticastZeroCopy` |
| Multishot | `AcceptMultishot`, `ReceiveMultishot`, `SubmitAcceptMultishot`, `SubmitAcceptDirectMultishot`, `SubmitReceiveMultishot`, `SubmitReceiveBundleMultishot` |
| 文件 I/O | `Read`, `Write`, `ReadV`, `WriteV`, `ReadFixed`, `WriteFixed`, `ReadvFixed`, `WritevFixed` |
| 文件管理 | `OpenAt`, `Close`, `Sync`, `Fallocate`, `FTruncate`, `Statx`, `RenameAt`, `UnlinkAt`, `MkdirAt`, `SymlinkAt`, `LinkAt` |
| 扩展属性 | `FGetXattr`, `FSetXattr`, `GetXattr`, `SetXattr` |
| 数据传输 | `Splice`, `Tee`, `Pipe`, `SyncFileRange`, `FileAdvise` |
| 超时 | `Timeout`, `TimeoutRemove`, `TimeoutUpdate`, `LinkTimeout` |
| 取消 | `AsyncCancel`, `AsyncCancelFD`, `AsyncCancelOpcode`, `AsyncCancelAny`, `AsyncCancelAll` |
| 轮询 | `PollAdd`, `PollRemove`, `PollUpdate`, `PollAddLevel`, `PollAddMultishot`, `PollAddMultishotLevel` |
| 异步 | `EpollWait`, `FutexWait`, `FutexWake`, `FutexWaitV`, `Waitid` |
| 环消息 | `MsgRing`, `MsgRingFD`, `FixedFdInstall`, `FilesUpdate` |
| 命令 | `UringCmd`, `UringCmdInline`, `UringCmd128`, `Nop`, `Nop128` |

`UringCmdInline` 将最多 80 字节复制到普通 `IORING_OP_URING_CMD` SQE 中，并要求使用 `Options.SQE128`；它不要求内核支持独立的 `IORING_OP_URING_CMD128` opcode。

`WithUringCmdFlags` 用于设置 `uring_cmd_flags` union。使用 `IORING_URING_CMD_FIXED` 时，通过 `sqeCtx.WithBufGroup` 指定注册缓冲区索引；使用 `IORING_URING_CMD_MULTISHOT` 时，还必须设置 `IOSQE_BUFFER_SELECT`，并将同一 context field 用作 provided-buffer group。这两个 flag 不能同时使用。

`Nop128` 和 `UringCmd128` 需要以 `Options.SQE128` 创建的 ring，且内核须声明支持相应 opcode，否则返回 `ErrNotSupported`。

`PollAddLevel` 和 `PollAddMultishotLevel` 始终返回 `ErrNotSupported`；Linux io_uring 不允许 `IORING_OP_POLL_ADD` 使用 level 标志。

`Uring.Close` 提交的是针对目标文件描述符的 `IORING_OP_CLOSE` 操作，而非 ring 本身的销毁方法。

### 启动后选择命令

`Start` 成功后，`ring.SupportsOpcode(op)` 读取缓存的探测结果。`QueryOpcodes` 返回操作码上限和标志掩码。即使操作码小于上限，内核也未必支持它。下面两种命令都能查询 TCP 套接字 `fd` 的未读字节数。若要使用宽命令，提交前需同时检查槽位宽度和 opcode 支持情况。

```go
useWide := wantWide && ring.Features.SQEBytes == 128 &&
	ring.SupportsOpcode(uring.IORING_OP_URING_CMD128)

ctx := uring.ForFD(int32(fd))
if useWide {
	return ring.UringCmd128(ctx, uring.SOCKET_URING_OP_SIOCINQ, nil)
}
return ring.UringCmd(ctx, uring.SOCKET_URING_OP_SIOCINQ, nil)
```

返回 `nil` 表示请求已入队。请从匹配的 CQE 读取字节数或错误。命令失败不会改变启动时的探测结果。

有些选项复用现有的 opcode。请分别确认内核是否支持[套接字注册缓冲区](agents/recipes/buffers.md#registered-socket-buffers)、[以立即数指定超时时间](agents/recipes/lifecycle.md#timers-and-linked-deadlines)和 [`RegisterBufRingWithMinLeft`](agents/recipes/buffers.md#incremental-receive)。

## 上下文传递

`Multicast` 根据负载大小和目标数量自动选择普通发送或零拷贝发送；`MulticastZeroCopy` 使用更低的阈值，优先选择零拷贝。两者都要求 Direct 上下文并返回 `(submitted, error)`，其中 `submitted` 表示已接受的目标前缀长度。遇到背压后，从剩余目标继续提交。恢复调用可能选择不同的操作，因此应检查每个 CQE 的操作码和标志。`Multicast` 的普通发送遵循 `NotifySucceed`；选中的零拷贝发送和 `MulticastZeroCopy` 的两条路径都会保留完成证据，并拒绝显式的 `IOSQE_CQE_SKIP_SUCCESS`。

流式发送只完成部分字节时，仅重试该次发送尚未传输的部分。若要跟踪普通发送的字节数，请启用成功 CQE。在所有已接受的发送都释放共享数据前，保持其内容不变。普通发送在完成时释放数据。对 `SEND_ZC`，应等到不带 `IORING_CQE_F_MORE` 的终结数据 CQE，或同时收到数据 CQE 和匹配的通知。[多目标发送示例](./examples/zerocopy_test.go)

Direct 模式将操作码、SQE 标志、缓冲区组 ID 和文件描述符打包为 64 位 `SQEContext`。若多个同时在途的发送具有相同字段，它们的 `user_data` 也相同。要将结果对应到具体发送，请串行执行这些发送，或逐个提交并使用各自独立且仍然有效的上下文。

```go
sqeCtx := uring.ForFD(int32(fd)).
	WithOp(uring.IORING_OP_RECV).
	WithBufGroup(groupID)
```

上下文有三种模式：

| 模式 | 表示方式 | 典型用途 |
|------|----------|----------|
| Direct | 内联 64 位负载 | 常见提交与回收路径，零分配 |
| Indirect | 指向 `IndirectSQE` 的指针 | 64 位不足以表达完整 SQE 负载时 |
| Extended | 指向 `ExtSQE` 的指针 | 完整 SQE 加 64 字节用户数据 |

常见路径下，从 `ForFD` 或 `PackDirect` 开始，只填入完成时需要回溯的信息；`WithFlags` 会整体替换 flag 集合，调用前应先计算好联合值。

当 direct 的 64 位布局不足以携带所需元数据时，可从池中借用 `ExtSQE`，通过 `Ctx*Of` 或 `ViewCtx*` 写入 `UserData`，再打包为 `SQEContext`。这里应优先使用标量负载；若通过原始覆盖视图或类型化视图存放了 Go 指针、接口值、函数值、切片、字符串、映射、通道或含有这些成员的结构体，必须将活跃根保留在 `UserData` 之外，因为 GC 不会扫描这段原始字节。

```go
ext := ring.ExtSQE()
if ext == nil {
	return iox.ErrWouldBlock
}
meta := uring.CtxV1Of(ext)
meta.Val1 = requestSeq

sqeCtx := uring.PackExtended(ext)
fmt.Printf("sqe context mode=%d seq=%d\n", sqeCtx.Mode(), meta.Val1)
ring.PutExtSQE(ext)
```

`NewContextPools` 返回可立即使用的对象池。上下文池耗尽与提交队列容量无关。所有请求完成事件和借用访问处理完毕后，将上下文归还给原池。`Reset` 会清空两个池并使尚未归还的借用失效；调用前必须停止所有池访问，并完成使用这些上下文的操作。`Reset` 之后不得访问或归还旧借用。

### 通过 `CQEView` 分发完成事件

`Wait` 返回 `iox.ErrWouldBlock` 表示当前没有可收取的 CQE。成功时，分派全部 `n` 个 CQE，包括失败请求的 CQE。对于本地请求，`cqe.Context()` 返回提交时的标识。用 `cqe.Err()` 解析操作结果。零拷贝发送通知的 `Res` 字段可能包含使用情况标志。CQE 标志用于判断请求和缓冲区的生命周期。

发送方和接收方约定将 `messageID` 专用于 `MsgRing`。本例的环上，其余标识都属于本地请求。先匹配 `messageID`，匹配后将发送方传入的有符号值 `Res` 原样交给消息处理函数，包括负值。

```go
var cqes [64]uring.CQEView
n, err := ring.Wait(cqes[:])
if err != nil {
	return err
}

for i := range n {
	cqe := cqes[i]
	if cqe.Context().Raw() == uint64(messageID) {
		handleMessage(cqe.Res)
		continue
	}
	if !cqe.IsNotification() && cqe.Res < 0 {
		fmt.Printf("completion failed: op=%d fd=%d: %v\n", cqe.Op(), cqe.FD(), cqe.Err())
	}
	if cqe.HasBuffer() {
		fmt.Printf("buffer id=%d\n", cqe.BufID())
	}
	// Route every CQE, including failures, so its owner can release resources.
	dispatch(ring, cqe)
}
```

完成时 `CQEView` 按需解码相应的上下文模式。其标量描述符是副本；Indirect/Extended 模式目标及借用缓冲区均不得超出文档约定的生命周期。

## 缓冲区供给

`uring` 提供三类常用缓冲区路径：`Start` 注册的固定缓冲区可用于文件 I/O，在支持的内核上也可用于套接字 I/O；提供缓冲区环让内核选择接收缓冲区，并在 CQE 中返回缓冲区 ID；捆绑接收按发布顺序消耗缓冲区，回收后该顺序可能不同于 ID 的数值顺序。`Uring.BundleIterator` 保留实际顺序；独立的 `NewBundleIterator` 要求按环大小取模后连续的 ID 顺序发布。

- 通过 `ReadBufferSize` 与 `ReadBufferNum` 配置固定尺寸的提供缓冲区
- 通过 `MultiSizeBuffer` 启用多尺寸缓冲区组
- 通过 `LockedBufferMem` 和 `RegisteredBuffer` 使用注册缓冲区，供 `ReadFixed`、`WriteFixed`、`ReceiveFixedFD` 和 `SendFixedFD` 使用

多数场景下，直接使用配置辅助函数即可：

```go
opts := uring.OptionsForSystem(uring.MachineMemory4GB)
runtime.LockOSThread()
defer runtime.UnlockOSThread()

ring, err := uring.New(func(o *uring.Options) {
	*o = opts
})
if err != nil {
	return err
}
defer ring.Stop()
```

需要从显式内存预算出发时使用 `OptionsForBudget`；需要查看某预算对应的分层布局时使用 `BufferConfigForBudget`：

```go
cfg, scale := uring.BufferConfigForBudget(256 * uring.MiB)
fmt.Printf("buffer tiers=%+v scale=%d\n", cfg, scale)
```

显式增量 ring 初始化为空。`Start` 之后，选择一个未被已配置提供缓冲区组使用的组 ID，暂存每个后备切片，然后发布该批次：

```go
const (
	groupID = 60000
	entries = 8
	bufSize = 4096
)

backing := make([]byte, entries*bufSize)
bufRing, err := ring.RegisterBufRingIncremental(entries, groupID)
if err != nil {
	return err
}
for i := range entries {
	buf := backing[i*bufSize : (i+1)*bufSize]
	if err := bufRing.Add(buf, uint16(i), i); err != nil {
		return err
	}
}
if err := bufRing.Advance(entries); err != nil {
	return err
}

pool := uring.NewContextPools(entries)
receiver := uring.NewIncrementalReceiver(ring, pool, groupID, bufSize, backing, entries)
```

若内核支持，可将注册调用替换为 `ring.RegisterBufRingWithMinLeft(entries, groupID, uring.IOU_PBUF_RING_INC, 64)`，让内核在剩余空间不足 64 字节时结束对该缓冲区的使用。恰好剩余 64 字节时仍可继续接收。

`BufferRing.Add` 暂存条目；`BufferRing.Advance` 发布条目并将所有权转移给内核。保持 `backing` 可达。按 CQ 顺序串行处理此 receiver 的 CQE，每条仅处理一次；receiver 为每个缓冲区 ID 独立维护偏移量。

`IORING_CQE_F_BUF_MORE` 表示内核在请求完成后仍保留所选缓冲区。只有 CQE 包含 `IORING_CQE_F_BUFFER`、不含 `IORING_CQE_F_BUF_MORE`，且所有借用访问均已结束时，才能重新发布该缓冲区。零或负的结果也可能归还缓冲区。buffer-ring 的销毁由 `Uring.Stop` 负责。

`WriteFixed` 通过索引提交注册缓冲区中的数据。操作完成前，保持文件打开且不要修改已提交的字节。若依据 CQE 判断何时复用缓冲区，请启用 `NotifySucceed` 并保持 `IOSQE_CQE_SKIP_SUCCESS` 未设置。

```go
buf := ring.RegisteredBuffer(0)
copy(buf, payload)

fd := iofd.FD(file.Fd()) // 借用的 FD；file 保留关闭责任。
ctx := uring.PackDirect(uring.IORING_OP_WRITE_FIXED, 0, 0, 0).WithFD(fd)
if err := ring.WriteFixed(ctx, 0, len(payload)); err != nil {
	return err
}
```

Socket 接收若要使用内核缓冲区选择，传入 `nil` 作为接收缓冲区，并指定所需的尺寸级别。完成事件会报告内核选择的缓冲区：

```go
recvCtx := uring.PackDirect(uring.IORING_OP_RECV, 0, 0, 0)

if err := ring.Receive(recvCtx, &socketFD, nil, uring.WithReadBufferSize(uring.BufferSizeSmall)); err != nil {
	return err
}

// 稍后，在 Wait 返回匹配 CQE 后：
if cqe.HasBuffer() {
	fmt.Printf("kernel selected group=%d id=%d\n", cqe.BufGroup(), cqe.BufID())
}
```

一次批量接收可以在一个 CQE 中返回多个提供缓冲区。下面的示例使用流式套接字。遇到 EOF 或接收错误时，内核仍可能返回一个不含数据的槽位。读完数据后，所有迭代器副本合计只调用一次 `Recycle`，归还已消耗的全部槽位。

```go
if err := ring.ReceiveBundle(recvCtx, &socketFD, uring.WithReadBufferSize(uring.BufferSizeSmall)); err != nil {
	return err
}

if it, ok := ring.BundleIterator(cqe, cqe.BufGroup()); ok {
	if it.TotalBytes() > 0 {
		for buf := range it.All() {
			handle(buf)
		}
	}
	if err := it.Recycle(ring); err != nil {
		return err
	}
}
```

注册缓冲区需要锁定内存。若大规模注册失败，可提高 `RLIMIT_MEMLOCK` 或缩减预算。

## Multishot 与监听器操作

`AcceptMultishot`、`ReceiveMultishot`、`SubmitAcceptMultishot`、`SubmitAcceptDirectMultishot`、`SubmitReceiveMultishot` 和 `SubmitReceiveBundleMultishot` 用于提交 multishot socket 操作。

CQE 路由仍由调用方负责。`ListenerOp.HandleCQE` 推进 SOCKET → BIND → LISTEN，并调用各阶段的回调。`DecodeListenerCQE`、`PrepareListenerBind`、`PrepareListenerListen` 和 `SetListenerReady` 仍可用于手动推进。参见[监听器指南](agents/recipes/listener.md)。

## 架构实现

实现层次如下：

1. `New` 创建处于禁用状态的内核 ring，构造上下文池，选定缓冲区策略。
2. `Start` 注册缓冲区并启用 ring（固定 Linux 6.18+ 基线）。
3. 通过提交队列执行的操作会预留一个 SQ 槽位，填充 SQE 后将其发布。
4. `Wait` 推进待处理的提交，并在释放 CQ 槽位前复制 CQE。
5. 调用方分派这些 CQE，处理重试，并在调用 `Stop` 前排空在途操作。

同步注册调用会在返回时给出结果。例如，`RegisterFilesUpdate` 返回的已处理条目数可能小于请求数，即使错误为 `nil`。

## 运行时边界

当同一完成队列接收多种来源的事件时，使用 `Wait`，先根据 `cqe.Context().Raw()` 确认来源，再解释 `Res` 或读取本地请求的上下文。目标 ring 收到的 `MsgRing` CQE 可以携带应用定义的负值。如果队列只接收 Extended 模式的完成事件，`WaitExtended` 会返回结果、标志和借用的 `ExtSQE`。在上下文被复用前，复制后续仍需读取的字段。[完成契约](agents/boundary/sqe-cqe.md#observation)

## 应用层设计模式

`code.hybscloud.com/uring` 公开面向内核的机制；调度、重试、连接追踪和协议解析属于调用方上层职责。以下模式描述调用方运行时必须保持的边界。

### Ring 所有者事件循环

在 `Start` 前将默认 ring 的所有者 goroutine 锁定到一个 OS 线程，直到 `Stop` 结束后再解锁。提交请求后，所有者调用 `Wait` 收取完成事件。

```go
cqes := make([]uring.CQEView, 64)
var backoff iox.Backoff
for {
	select {
	case <-stop:
		// 调用方在停止 ring 前取消仍在执行的请求，并收完剩余的 CQE。
		return nil
	default:
	}

	n, err := ring.Wait(cqes)
	switch iox.Classify(err) {
	case iox.OutcomeOK:
		backoff.Reset()
		for i := range n {
			dispatch(ring, cqes[i])
		}
	case iox.OutcomeWouldBlock:
		backoff.Wait()
	case iox.OutcomeFailure:
		return err
	}
}
```

即使 `Wait` 成功，批次中也可能有操作失败的 CQE，因此要分发全部 `n` 个条目。如果还有提交请求需要重试，即使 CQ 为空，也应在两次轮询之间检查这些请求。[重试托管的 accept](agents/recipes/stream.md#rearm-a-managed-accept)

### Multishot 订阅生命周期

Multishot 操作产生 CQE 流，直到内核发送最终 CQE（不含 `IORING_CQE_F_MORE`）。调用方运行时代码先把每个 CQE 交给返回的订阅，再进入其余分发器。

```go
accepting := true
handler := uring.NewMultishotSubscriber().
	OnStep(func(step uring.MultishotStep) uring.MultishotAction {
		if step.Err != nil {
			return uring.MultishotStop
		}
		connFD := iofd.FD(step.CQE.Res)
		if accepting {
			registerConnection(connFD)
		} else if err := connFD.Close(); err != nil {
			log.Print(err)
		}
		return uring.MultishotContinue
	}).
	OnStop(func(err error, cancelled bool) {
		if accepting && !cancelled {
			queueAcceptRetry(err)
		}
	})

sub, err := ring.AcceptMultishot(acceptCtx, handler.Handler())
if err != nil {
	return err
}

// 在同一个串行化完成循环中 dispatch。若调用方在该循环之后保留复制 CQE，
// 调用方必须维护自己的 route state。
for i := range n {
	if sub.HandleCQE(cqes[i]) {
		continue
	}
	dispatch(ring, cqes[i])
}
```

`queueAcceptRetry` 为 ring 所有者记录终止结果。执行 `OnStop` 时，旧订阅可能仍持有最后一个 Extended 上下文。分发完 CQE 后，所有者根据终止结果和监听套接字的状态决定是否再次提交 accept。如果 `AcceptMultishot` 返回 `iox.ErrWouldBlock`，则保留这次重试。[重新提交托管的 accept](agents/recipes/stream.md#rearm-a-managed-accept)

每一次 `OnStep` 回调观察一个 `MultishotStep`：返回 `MultishotContinue` 保持流活跃，或返回 `MultishotStop` 请求取消。如果回调一直保持启用直到终态观察，`OnStop` 至多以最终错误及 `cancelled` 标志触发一次；在步骤自身上，`step.Cancelled` 在边界处把内核的 `-ECANCELED` 判定与其他失败明确区分开。这两个回调分别对应 `MultishotHandler.OnMultishotStep` 和 `MultishotHandler.OnMultishotStop`；也可以直接实现该接口。`HandleCQE` 用于调用方串行化完成循环内的立即 dispatch；若调用方在该循环之后保留复制 CQE，则需维护自己的 route state，并拒绝已退役订阅的观察。在默认的单提交者 ring（`MultiIssuers=false`）上，应从固定于 OS 线程的 ring 所有者调用 `Cancel` / `Unsubscribe`，并将其与提交、`Wait`、`WaitDirect`、`WaitExtended`、`Stop` 以及 `ResizeRings` 串行化。`MultiIssuers=true` 的 ring 通过共享提交路径串行化取消 SQE。

每个已入队的取消 CQE 都应交给同一订阅的 `HandleCQE` 或其扩展处理器，即使已到达 `SubscriptionStopped` 或触发 `OnStop`。提交失败或未执行新提交的调用不会产生新的取消 CQE 处理义务。订阅拥有两个上下文，只有在处理完原请求的终态 CQE、完成取消分派且取消提交过程结束后，才将原上下文归还池。不要手动归还这些上下文。[接收示例](./examples/multishot_test.go)展示了自然完成和由处理器请求的取消。

要停止接收新连接，循环的所有者先设置 `accepting = false`，再调用 `sub.Cancel()`。步骤处理器会关闭随后接受的套接字。调用 `Unsubscribe` 后，若某次成功接受连接的回调受到抑制，相应的套接字由分派器接管。[已接受的套接字](agents/boundary/resources.md#accepted-sockets)

### 类型化上下文承载连接状态

Extended 上下文可在发送期间携带连接状态。本例需要启用 `NotifySucceed` 且不设置 `IOSQE_CQE_SKIP_SUCCESS`，以便在 `Send` 成功后收到 CQE，再将上下文归还池中。

```go
type ConnState struct {
	Addr    netip.AddrPort
	Created int64
}

ext := ring.ExtSQE()
if ext == nil {
	return iox.ErrWouldBlock
}
ctx := uring.Ctx1V1Of[ConnState](ext)
ctx.Ref1 = connState
ctx.Val1 = sequenceNumber

sqeCtx := uring.PackExtended(ext)
if err := ring.Send(sqeCtx, &fd, payload); err != nil {
	ring.PutExtSQE(ext)
	return err
}
```

收到匹配的 `SEND` CQE 后，先复制连接引用和序列号，再将上下文归还池中。

```go
ext := cqe.ExtSQE()
ctx := uring.Ctx1V1Of[ConnState](ext)
conn := ctx.Ref1
seq := ctx.Val1
ring.PutExtSQE(ext)
```

活跃的 Go 指针根必须在 `UserData` 之外保持可达，因为 GC 不会追踪这些原始字节。内部 multishot 和监听器协议由附属于每个 `ExtSQE` 槽位的旁路根集处理，但放置类型化引用的调用方运行时代码需自行维护可达性。

### 截止时间组合

独立定时器若只需等待时间届满，使用 `ring.Timeout(ctx, d, uring.WithCount(0))`。默认计数为一，因此其他请求的完成可能使定时器提前结束，结果为零。定时器到期时，结果为 `-ETIME`。 [定时器与关联超时](./agents/recipes/lifecycle.md#timers-and-linked-deadlines)

若内核支持以纳秒立即数指定超时时间，可调用 `ring.Timeout(ctx, d, uring.WithTimeoutFlags(uring.IORING_TIMEOUT_IMMEDIATE_ARG), uring.WithCount(0))`。这只改变时长的编码方式，到期结果不变。

`LinkTimeout` 为前一个带 `IOSQE_IO_LINK` 的 SQE 设置期限。在已启动且只有一个所有者的 ring 上，先检查容量，再连续提交两个 SQE，其间不插入其他提交或 `Wait`。下面的返回值记录调用方还需回收多少个请求的完成事件。传入非空的接收缓冲区，并在回收接收 CQE 前保持其地址稳定。为每组尚未完成的接收和定时器分配不同的 `pairID`。处理完两者的 CQE 以及引用该组的所有控制请求的 CQE 后，才能复用这个 ID。

```go
func queueReceiveWithTimeout(ring *uring.Uring, pairID uint16, fd iofd.FD, buf []byte, d time.Duration) (int, error) {
	if ring.SQAvailable() < 2 {
		return 0, iox.ErrWouldBlock
	}
	recvCtx := uring.PackDirect(uring.IORING_OP_RECV, uring.IOSQE_IO_LINK, pairID, int32(fd))
	if err := ring.ReceiveFD(recvCtx, fd, buf); err != nil {
		return 0, err
	}
	timeoutCtx := uring.PackDirect(uring.IORING_OP_LINK_TIMEOUT, 0, pairID, 0)
	if err := ring.LinkTimeout(timeoutCtx, d); err != nil {
		return 1, err
	}
	return 2, nil
}
```

若返回 `iox.ErrWouldBlock` 且没有请求入队，先驱动 ring，再重试这一对请求。若仅接收入队，先驱动 ring 将其提交给内核，再提交其他请求，并保留 `buf` 直到接收完成。若两者均已入队，则回收两条 CQE。期限届满时内核会尝试取消接收，实际接收结果以接收 CQE 为准。[同一套接字上的两个接收期限](./examples/receive_deadline_linux_test.go)

## TCP 使用模式

以下是配合测试代码阅读的简化流程：

| 场景       | 主要 API                                                           | 参考                                                                                |
|----------|------------------------------------------------------------------|-----------------------------------------------------------------------------------|
| Echo 服务器 | `ListenerManager`, `AcceptMultishot`, `ReceiveMultishot`, `Send` | `listener_example_test.go`, `examples/multishot_test.go`, `examples/echo_test.go` |
| 客户端      | `TCP4Socket`, `Connect`, `Send`, `Receive`                       | `socket_integration_linux_test.go`                                                |

### TCP Echo 服务器

`ListenerManager` 提交最初的 SOCKET 请求。将配置阶段的每个 CQE 交给 `listenerOp.HandleCQE`，即可自动调用回调并提交 BIND 和 LISTEN。如果返回 `iox.ErrWouldBlock`，应先驱动 ring，再通过 `ring.SubmitExtended(uring.PackExtended(listenerOp.Ext()))` 重试已准备好的 SQE；不要重复处理该 CQE。收到 `OnListening` 的成功通知后再开始接受连接。

```go
acceptSub, err := listenerOp.AcceptMultishot(acceptHandler)
if err != nil {
	return err
}
```

由监听器的分发循环保留 `acceptSub`。每次接受连接成功后，连接的所有者将 `iofd.FD(step.CQE.Res)` 保存为 `clientFD`。如果提交接收请求返回 `iox.ErrWouldBlock`，保留该 FD，只重试接收请求。若放弃该连接，则关闭该 FD。

```go
recvCtx := uring.ForFD(int32(clientFD)).WithBufGroup(readGroup)
recvSub, err := ring.ReceiveMultishot(recvCtx, recvHandler)
if err != nil {
	return err
}
```

停止订阅时调用 `Cancel`，然后继续分发，直到处理完其终端 CQE，以及已提交的取消请求对应的 CQE。每个已提交的订阅都必须完成收尾，才能关闭其描述符。停止 ring 前须完成所有订阅的收尾。[监听器示例](./listener_example_test.go) 展示完整的创建与关闭流程；[multishot 示例](./examples/multishot_test.go) 和 [echo 示例](./examples/echo_test.go) 展示连接处理。

### TCP 客户端

先创建 socket 并等待 `IORING_OP_SOCKET` 完成，将返回的 FD 转为 `iofd.FD`，随后用于 `Connect`、`Send` 和 `Receive`。

```go
clientCtx := uring.PackDirect(uring.IORING_OP_SOCKET, 0, 0, 0)
if err := ring.TCP4Socket(clientCtx); err != nil {
	return err
}

// After Wait returns the matching SOCKET CQE:
if err := socketCQE.Err(); err != nil {
	return err
}
clientFD := iofd.NewFD(int(socketCQE.Res))

connectCtx := uring.PackDirect(uring.IORING_OP_CONNECT, 0, 0, int32(clientFD))
if err := ring.Connect(connectCtx, remoteAddr); err != nil {
	return err
}

// Wait for a successful CONNECT CQE before sending.
sendCtx := uring.PackDirect(uring.IORING_OP_SEND, 0, 0, int32(clientFD))
if err := ring.Send(sendCtx, &clientFD, payload); err != nil {
	return err
}

// Check the SEND CQE and retry only any unsent suffix.
recvCtx := uring.PackDirect(uring.IORING_OP_RECV, 0, 0, int32(clientFD))
if err := ring.Receive(recvCtx, &clientFD, buf); err != nil {
	return err
}
// Wait for the RECV CQE before reading or reusing buf.
```

本例的 `Send` 需要启用 `NotifySucceed` 且不设置 `IOSQE_CQE_SKIP_SUCCESS`。用 `Wait` 取得匹配的 CQE 后，再执行依赖该结果的下一步。保持数据有效直到发送完成，短发送只重试尚未发送的部分。[TCP 客户端](./examples/socket_test.go) · [Echo 示例](./examples/echo_test.go)

## 零拷贝接收（ZCRX）

`ZCRXReceiver` 管理通过 `io_uring` 从 NIC 硬件 RX 队列进行的零拷贝接收。

接收器要求使用单一提交者、延迟任务执行和 32 字节的 CQE（`IORING_SETUP_CQE32`）。`Options` 尚不支持设置此标志。对于通过 `New` 创建的 ring，`NewZCRXReceiver` 会先校验 `ZCRXConfig`。校验失败时返回 `ErrInvalidParam`，通过时返回 `ErrNotSupported`。

分发时需要用到 CQE 后半部分的接收数据偏移量。`Wait` 和 `WaitExtended` 返回的副本不含此偏移量。

将 `ChunkSize` 保持为零即可请求系统页大小。显式指定大小需要 `ZCRX_FEATURE_RX_PAGE_SIZE` 支持，且指定值必须是大于或等于系统页大小的 2 的幂。

启用 `UseHugePages` 时，请将 `AreaSize` 设为主机默认大页大小的整数倍。此选项不会改变 `ChunkSize`。

### 生命周期

1. `NewZCRXReceiver` 通过 `QueryZCRX` 检查内核支持情况，映射接收区域和补充 ring，然后注册接口队列。Linux 提供初始接收缓冲区。补充 ring 初始为空。
2. `Start` 使用扩展上下文提交多次完成的 `RECV_ZC` 操作。在接收器完成退出流程之前，保持套接字打开。
3. CQE 分发时，ZCRX 完成事件路由至 `ZCRXHandler`：
   - `OnData` 交付指向 NIC 映射区域的 `ZCRXBuffer`。处理完毕后调用 `Release`，成功发布回填条目后才将槽位归还内核。若返回 `iox.ErrWouldBlock`，调用方必须保留缓冲区，稍后在 CQE 路径上重试释放。零长度 EOF 缓冲区没有回填标识，释放时不发布回填条目。返回 `false` 请求尽力停止。
   - `OnError` 交付 CQE 错误；返回 `false` 请求尽力停止。
   - `OnStopped` 在处理最后一个接收 CQE 时调用一次。此时取消 CQE 可能尚未到达。
4. 如需提前结束接收，调用 `Stop`。若返回 `iox.ErrWouldBlock`，先推进 ring 的处理。若此时 `Active()` 仍返回 `true`，则重试 `Stop`。继续将接收 CQE 和已提交的取消操作的 CQE 分发给各自的扩展处理函数，直到 `Stopped()` 返回 `true`。
5. 结束对所有已交付缓冲区的访问。处理完所属 ring 上的所有在途操作和待处理的 CQE，停止该 ring，再调用 `Close` 解除两处映射。

### 状态机

```
Idle → Active → Retiring → Stopped
Idle → Active → Stopping → Retiring → Stopped
```

取消请求提交失败时，接收器仍处于 `Active` 状态，本次尝试不会产生 CQE。`Close` 幂等。

### 处理器契约

- `OnData` 与 `OnError` 在 CQE 分发 goroutine 中串行调用。
- `Release` 为单生产者操作，仅限在分发 goroutine 中调用。
- 调用 `Stop` 时必须确保与 CQE 分发不并发，这是调用方需保证的串行化约定。

## 示例

`examples/` 中的可运行测试通过直接调用公开 API，展示初始化 → 提交 → 完成 → 清理。建议从上下文和文件 I/O 开始，再学习套接字与 multishot 示例中的所有权规则。

- [context_test.go](./examples/context_test.go)：Direct、Indirect、Extended 上下文，完成解码与借用上下文归还
- [completion_test.go](./examples/completion_test.go)：区分提交错误与完成错误、关联请求标识，以及排空包含成功和失败结果的批次
- [file_io_test.go](./examples/file_io_test.go)：文件读写、分块读取至 EOF 与批量提交
- [file_lifecycle_test.go](./examples/file_lifecycle_test.go)：通过完成事件依次打开、写入、同步和关闭文件
- [vectored_io_test.go](./examples/vectored_io_test.go)：分散读取与聚集写入
- [fixed_buffers_test.go](./examples/fixed_buffers_test.go)：注册缓冲区与 fixed-buffer I/O
- [buffer_ring_test.go](./examples/buffer_ring_test.go)：bundle 接收、增量接收与缓冲区回收
- [socket_test.go](./examples/socket_test.go)：客户端套接字创建、连接完成，以及继续发送剩余字节
- [echo_test.go](./examples/echo_test.go)：TCP echo、流式 I/O 的部分完成与 UDP 数据报
- [multishot_test.go](./examples/multishot_test.go)：重复的 accept/receive 完成事件与取消后的排空
- [zerocopy_test.go](./examples/zerocopy_test.go)：零拷贝发送、自动 multicast 选择，以及独立的结果与释放跟踪
- [poll_test.go](./examples/poll_test.go)：就绪状态观察与 poll 取消
- [timeout_linux_test.go](./examples/timeout_linux_test.go)：到期、取消与链接超时
- [splice_tee_test.go](./examples/splice_tee_test.go)：由完成事件驱动的 splice 与 tee 传输

包根目录下的 [listener_example_test.go](./listener_example_test.go) 展示自动 SOCKET → BIND → LISTEN 初始化与 multishot accept；[socket_integration_linux_test.go](./socket_integration_linux_test.go) 展示 TCP connect/send。

## 运行注意事项

- 启用 `NotifySucceed` 可默认保留写入类操作成功时的 CQE。显式指定的 `IOSQE_CQE_SKIP_SUCCESS` 标志仍然有效。
- `ring.Features` 报告实际 SQ/CQ 条目数、SQE 槽宽以及本包解析 `user_data` 的字节序。
- 默认的 `MultiIssuers=false` 请求 `SINGLE_ISSUER` + `DEFER_TASKRUN`，避免共享提交同步。所有者须在 `Start` 前调用 `runtime.LockOSThread`，保持线程绑定直到 `Stop`，并串行执行提交、等待、扩缩容和销毁。需要共享提交或在 OS 线程之间迁移时，显式选择 `MultiIssuers=true`（`COOP_TASKRUN`）。
- `EpollWait` 要求 `timeout` 为 `0`；如需设置截止时间，使用 `LinkTimeout`。
- 所有请求完成处理和借用访问结束后，才能归还池化上下文。
- 调用 `ListenerOp.Close` 后，`FD()` 返回 `-1`。待处理的 `BIND` 或 `LISTEN` 会保持套接字打开，直到对应的 CQE 被解码。用 `HandleCQE` 处理待分派的设置 CQE，再次调用 `Close` 将借用的 `ExtSQE` 归还池中。[手动分派](agents/recipes/listener.md)

## 平台支持

基于内核的实现需要 Go 1.27+ 和 Linux 6.18+。Darwin 构建包含用户态模拟器，可执行部分共享 API。CI 对 Darwin 目标进行编译，并在原生 Linux 上验证内核行为。

## 许可证

MIT，参见 [LICENSE](./LICENSE)。

©2026 [Hayabusa Cloud Co., Ltd.](https://code.hybscloud.com/)
