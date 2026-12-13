// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring

// This file is part of the `uring` package refactored from `code.hybscloud.com/sox`.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"code.hybscloud.com/iofd"
	"code.hybscloud.com/spin"
	"code.hybscloud.com/zcall"
)

// Uring entry count constants define submission queue sizes.
// The values scale by powers of four: 8, 32, 128, 512, 2048, 8192, and 32768.
const (
	EntriesPico   = 1 << 3  // 8 entries
	EntriesNano   = 1 << 5  // 32 entries
	EntriesMicro  = 1 << 7  // 128 entries
	EntriesSmall  = 1 << 9  // 512 entries
	EntriesMedium = 1 << 11 // 2048 entries
	EntriesLarge  = 1 << 13 // 8192 entries
	EntriesHuge   = 1 << 15 // 32768 entries
)

// Options configures an io_uring instance.
// New applies option functions in order to the default configuration.
type Options struct {
	// Entries specifies the number of SQE slots and must be between 1 and
	// EntriesHuge, inclusive (use Entries* constants).
	Entries int
	// LockedBufferMem is the total memory for registered buffers. It must be a
	// multiple of BufferSizeLarge from BufferSizeLarge through the package
	// maximum selected by LargeLockedBufferMemOptions.
	LockedBufferMem int
	// ReadBufferSize is the size of each single-size provided buffer. New rounds
	// values in [2, 1<<28] upward to a power of two. Multi-size mode ignores it.
	ReadBufferSize int
	// ReadBufferNum is the number of single-size provided buffers. New rounds
	// values in [2, 1<<28] upward to a power of two. Multi-size mode ignores it.
	ReadBufferNum int
	// ReadBufferGidOffset is the non-negative base group ID. The selected buffer
	// layout must fit in the remaining uint16 group-ID namespace.
	ReadBufferGidOffset int
	// WriteBufferSize is the write buffer sizing hint in bytes.
	WriteBufferSize int
	// WriteBufferNum is the write buffer count hint.
	WriteBufferNum int
	// MultiSizeBuffer selects single-size mode at 0. Values in [1, 4096] enable
	// multi-size groups and are rounded upward to a power of two.
	MultiSizeBuffer int
	// MultiIssuers enables shared-submit synchronization and OS-thread migration.
	// It defaults to false: one owner must lock its goroutine to an OS thread
	// before Start and keep it locked through Stop, serializing ring operations.
	// This requests SINGLE_ISSUER + DEFER_TASKRUN and avoids shared-submit
	// synchronization. Setting it to true requests COOP_TASKRUN.
	MultiIssuers bool
	// NotifySucceed disables default CQE suppression on write-like operations.
	// Explicit IOSQE_CQE_SKIP_SUCCESS flags still apply.
	NotifySucceed bool
	// IndirectSubmissionQueue enables the SQ array. When false, New requests
	// IORING_SETUP_NO_SQARRAY to reduce ring memory in the direct-index submit path.
	IndirectSubmissionQueue bool
	// SQE128 requests 128-byte SQE slots for the ring. This is required for
	// UringCmdInline, Nop128, and UringCmd128. When false, the ring keeps the
	// default 64-byte SQE layout.
	SQE128 bool
	// HybridPolling enables hybrid I/O polling mode (IORING_SETUP_HYBRID_IOPOLL).
	// This delays polling to reduce CPU usage while maintaining low latency.
	// Requires: O_DIRECT files on polling-capable storage devices (e.g., NVMe).
	// Available since kernel 6.13.
	HybridPolling bool
}

// New creates a new io_uring instance with the specified options.
// It returns ErrInvalidParam for an invalid option domain before creating the
// ring. A successful call returns an unstarted ring; call Start to initialize
// buffers and enable it.
//
// Before Start, the caller may transfer the unstarted ring to another goroutine
// with synchronized, exclusive access. By default, that owner must call
// runtime.LockOSThread before Start and remain locked through Stop, serializing
// ring operations. Set Options.MultiIssuers to true to allow shared submission
// or OS-thread migration.
func New(options ...OptionFunc) (*Uring, error) {
	opt := defaultOptions
	opt.Apply(options...)
	if err := opt.validate(); err != nil {
		return nil, err
	}
	baseSetupOpts := newSetupOptions(opt, false)
	setupOpts := newSetupOptions(opt, opt.SQE128)
	r, err := newIoUring(opt.Entries, setupOpts...)
	if err != nil {
		if opt.SQE128 && errors.Is(err, ErrInvalidParam) {
			fallback, fallbackErr := newIoUring(opt.Entries, baseSetupOpts...)
			if fallbackErr == nil {
				_ = fallback.stop()
				return nil, ErrNotSupported
			}
		}
		return nil, err
	}
	rFlags, wFlags := uint8(0), uint8(0)
	if !opt.NotifySucceed {
		wFlags |= IOSQE_CQE_SKIP_SUCCESS
	}
	ret := Uring{
		ioUring:          r,
		Options:          &opt,
		bufferRings:      newUringBufferRings(),
		ctxPools:         NewContextPools(opt.Entries),
		readLikeOpFlags:  rFlags,
		writeLikeOpFlags: wFlags,
	}

	if opt.MultiSizeBuffer > 0 {
		ret.bufferGroups = newUringBufferGroups(opt.MultiSizeBuffer)
		ret.bufferGroups.setGIDOffset(opt.ReadBufferGidOffset)
	} else {
		ret.buffers = newUringProvideBuffers(opt.ReadBufferSize, opt.ReadBufferNum)
		ret.buffers.setGIDOffset(opt.ReadBufferGidOffset)
	}
	feat := Features{
		SQEntries:         int(r.params.sqEntries),
		CQEntries:         int(r.params.cqEntries),
		SQEBytes:          sqeBytesFromFlags(r.params.flags),
		UserDataByteOrder: binary.LittleEndian,
	}
	if isBigEndian {
		feat.UserDataByteOrder = binary.BigEndian
	}
	ret.Features = &feat

	return &ret, nil
}

// Features reports the current ring geometry and user_data byte order.
// ResizeRings updates SQEntries and CQEntries after a successful resize.
type Features struct {
	// SQEntries is the actual number of SQ entries allocated by the kernel.
	SQEntries int
	// CQEntries is the actual number of CQ entries allocated by the kernel.
	CQEntries int
	// SQEBytes is the width of each mapped SQE slot in bytes.
	SQEBytes int
	// UserDataByteOrder is the byte order for user_data field interpretation.
	UserDataByteOrder binary.ByteOrder
}

func newSetupOptions(opt Options, sqe128 bool) []func(params *ioUringParams) {
	setupOpts := []func(params *ioUringParams){ioUringDisabledOptions}
	if opt.MultiIssuers {
		setupOpts = append(setupOpts, func(params *ioUringParams) {
			params.flags |= IORING_SETUP_COOP_TASKRUN
		})
	} else {
		setupOpts = append(setupOpts, func(params *ioUringParams) {
			params.flags |= IORING_SETUP_SINGLE_ISSUER
			params.flags |= IORING_SETUP_DEFER_TASKRUN
		})
	}
	if !opt.IndirectSubmissionQueue {
		setupOpts = append(setupOpts, ioUringNoSQArrayOptions)
	}
	if sqe128 {
		setupOpts = append(setupOpts, ioUringSQE128Options)
	}
	if opt.HybridPolling {
		setupOpts = append(setupOpts, ioUringHybridIoPollOptions)
	}
	return setupOpts
}

// Uring is the main io_uring interface for submitting and completing I/O operations.
// It wraps the kernel io_uring instance with buffer management and typed operations.
// Default rings have one owner locked to an OS thread from before Start through
// Stop. The owner serializes submit, Wait, WaitDirect, WaitExtended, Stop, and
// ResizeRings. Set MultiIssuers to true for shared submission or OS-thread
// migration; lifecycle and resource ownership remain caller responsibilities.
type Uring struct {
	*ioUring
	*Options
	// Features reports actual ring sizing and userdata metadata.
	Features *Features

	buffers      *uringProvideBuffers
	bufferGroups *uringProvideBufferGroups
	bufferRings  *uringBufferRings
	// registeredBufRings keeps explicit RegisterBufRing* registrations reachable
	// so Stop can unregister them and release any extra mappings.
	registeredBufRings []registeredBufRing

	buffersPool *RegisterBufferPool

	// ctxPools provides lock-free pools for IndirectSQE and ExtSQE contexts.
	// Each pool keeps its initial capacity when the SQ and CQ rings are resized.
	ctxPools *ContextPools

	readLikeOpFlags  uint8
	writeLikeOpFlags uint8
}

type registeredBufRing struct {
	groupID  uint16
	backing  []byte
	mmapPtr  unsafe.Pointer
	mmapSize uintptr
}

// Start initializes the io_uring instance with buffers and enables the ring.
// Context pools are constructed eagerly by New and are intentionally not
// reset here so any SQEs borrowed before Start remain valid.
//
// With MultiIssuers=false, enabling binds the ring to the calling Linux task.
// Call runtime.LockOSThread before Start and keep that goroutine locked through
// Stop, serializing ring operations. Initialization failure closes the ring;
// calling Start on an already-started ring returns ErrExists without closing it.
func (ur *Uring) Start() (err error) {
	if ur.closed.Load() {
		return ErrClosed
	}
	if !ur.started.CompareAndSwap(false, true) {
		return ErrExists
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, ur.Stop())
		}
	}()

	// Cache kernel opcode support once. New has already selected the ring layout.
	probe := ioUringProbe{}
	err = ur.registerProbe(&probe)
	if err != nil {
		return err
	}

	for _, op := range ur.ops {
		switch op.op {
		}
	}

	// register buffers
	if ur.LockedBufferMem > (1 << 16) {
		maximizeMemoryLock()
	}
	regBufNum := min(registerBufferNum, ur.LockedBufferMem/registerBufferSize)
	ur.buffersPool = NewRegisterBufferPool(regBufNum)
	ur.buffersPool.Fill(func() RegisterBuffer { return RegisterBuffer{} })
	regBufAddr := unsafe.Pointer(unsafe.SliceData(ur.buffersPool.items))
	err = ur.registerBuffers(regBufAddr, regBufNum, registerBufferSize)
	if err != nil {
		return err
	}

	// provide buffers
	if ur.buffers != nil {
		err = ur.bufferRings.registerBuffers(ur.ioUring, ur.buffers)
		if err != nil {
			return err
		}
	} else if ur.bufferGroups != nil {
		err = ur.bufferRings.registerGroups(ur.ioUring, ur.bufferGroups)
		if err != nil {
			return err
		}
	}
	ur.bufferRings.advance(ur.ioUring)

	// enable ring
	err = ur.enable()
	if err != nil {
		return err
	}

	return nil
}

// Stop tears down ring-owned resources and makes the ring permanently unusable.
// It is idempotent. Caller must drain all in-flight operations, reap
// outstanding CQEs, and quiesce live subscriptions before calling Stop. Stop
// is not safe for concurrent use.
// For a started single-issuer ring, call Stop on the owning goroutine before
// unlocking its OS thread. An unstarted ring may be stopped by its current owner.
func (ur *Uring) Stop() error {
	var err error
	if stopErr := ur.ioUring.stop(); stopErr != nil {
		err = errors.Join(err, fmt.Errorf("release ring core: %w", stopErr))
	}
	if stopErr := ur.releaseRegisteredBufRings(); stopErr != nil {
		err = errors.Join(err, fmt.Errorf("release manual buf rings: %w", stopErr))
	}
	if ur.bufferRings != nil {
		if stopErr := ur.bufferRings.release(ur.ioUring); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("release provided buf rings: %w", stopErr))
		}
	}

	ur.buffersPool = nil
	ur.buffers = nil
	ur.bufferGroups = nil
	return err
}

func (ur *Uring) trackRegisteredBufRing(groupID uint16, backing []byte, mmapPtr unsafe.Pointer, mmapSize uintptr) {
	ur.registeredBufRings = append(ur.registeredBufRings, registeredBufRing{
		groupID:  groupID,
		backing:  backing,
		mmapPtr:  mmapPtr,
		mmapSize: mmapSize,
	})
}

func (ur *Uring) releaseRegisteredBufRings() error {
	var err error
	for i := len(ur.registeredBufRings) - 1; i >= 0; i-- {
		reg := ur.registeredBufRings[i]
		if reg.mmapPtr != nil && reg.mmapSize != 0 {
			errno := zcall.Munmap(reg.mmapPtr, reg.mmapSize)
			if errno != 0 {
				err = errors.Join(err, fmt.Errorf("munmap manual buf ring gid %d: %w", reg.groupID, errFromErrno(errno)))
			}
		}
	}
	ur.registeredBufRings = nil
	return err
}

// ========================================
// Context Pool Accessors
// ========================================

// ExtSQE borrows a cleared ExtSQE for Extended mode submissions.
// It returns nil if the context pool is exhausted, independently of SQ capacity.
// Keep the context until all request completions and borrowed access finish,
// then return it to this ring with PutExtSQE.
//
//go:nosplit
func (ur *Uring) ExtSQE() *ExtSQE {
	return ur.ctxPools.Extended()
}

// PutExtSQE clears and returns an ExtSQE borrowed from this ring.
// Call exactly once after all request completions and borrowed access finish.
// This includes terminal multishot and zero-copy notification CQEs when present.
// After return, the ExtSQE and all views into it are invalid.
//
//go:nosplit
func (ur *Uring) PutExtSQE(sqe *ExtSQE) {
	ur.ctxPools.PutExtended(sqe)
}

// IndirectSQE borrows an IndirectSQE for Indirect mode submissions.
// It returns nil if the context pool is exhausted, independently of SQ capacity.
// Initialize its retained contents before use. Keep it until all request
// completions and borrowed access finish, then return it with PutIndirectSQE.
//
//go:nosplit
func (ur *Uring) IndirectSQE() *IndirectSQE {
	return ur.ctxPools.Indirect()
}

// PutIndirectSQE returns an IndirectSQE borrowed from this ring without clearing it.
// Call exactly once after all request completions and borrowed access finish.
// This includes terminal multishot and zero-copy notification CQEs when present.
// After return, the IndirectSQE and all views into it are invalid.
//
//go:nosplit
func (ur *Uring) PutIndirectSQE(sqe *IndirectSQE) {
	ur.ctxPools.PutIndirect(sqe)
}

// SubmitExtended submits an SQE using Extended mode context.
// The ExtSQE.SQE fields must be populated before calling this method.
// The io_uring.user_data field is set to the SQEContext (pointer + mode bits).
func (ur *Uring) SubmitExtended(sqeCtx SQEContext) error {
	return ur.ioUring.submitExtended(sqeCtx)
}

// ========================================
// Registered Buffer Access
// ========================================

// RegisteredBuffer returns the registered buffer at the given index.
// Returns nil if the index is out of range.
// The returned slice shares memory with the kernel; writes are visible
// to zero-copy operations using the same buffer index.
//
//go:nosplit
func (ur *Uring) RegisteredBuffer(index int) []byte {
	if index < 0 || index >= len(ur.bufs) {
		return nil
	}
	return ur.bufs[index]
}

// RegisteredBufferCount returns the number of registered buffers.
//
//go:nosplit
func (ur *Uring) RegisteredBufferCount() int {
	return len(ur.bufs)
}

// ========================================
// Ring Introspection (for backpressure)
// ========================================

// SQAvailable returns the number of SQEs available for submission.
// Caller-side runtime code can use this for admission control and
// backpressure. On single-issuer rings it is not safe for concurrent use with ResizeRings;
// caller must serialize those operations.
func (ur *Uring) SQAvailable() int {
	ur.lockSubmitState()
	defer ur.unlockSubmitState()
	if ur.closed.Load() || ur.sq.kRingEntries == nil || ur.sq.kHead == nil || ur.sq.kTail == nil {
		return 0
	}

	entries := int(*ur.sq.kRingEntries)
	pending := ur.sqCount()
	return entries - pending
}

// CQPending returns the number of CQEs waiting to be reaped.
// Caller-side runtime code can use this to decide when to drain
// completions. On single-issuer rings it is not safe for concurrent use with ResizeRings;
// caller must serialize those operations.
func (ur *Uring) CQPending() int {
	if ur.closed.Load() || ur.cq.kHead == nil || ur.cq.kTail == nil {
		return 0
	}

	var backoff spin.Wait
	for {
		var head uint64
		if ur.submit.shared {
			head = atomic.LoadUint64(&ur.cq.claimState)
			if head&cqClaimBusy != 0 {
				backoff.Once()
				continue
			}
		} else {
			head = uint64(atomic.LoadUint32(ur.cq.kHead))
		}
		tail := atomic.LoadUint32(ur.cq.kTail)
		if !ur.submit.shared || atomic.LoadUint64(&ur.cq.claimState) == head {
			return int(tail - uint32(head))
		}
		backoff.Once()
	}
}

// RingFD returns the io_uring file descriptor.
// Required for cross-ring operations via IORING_OP_MSG_RING.
//
//go:nosplit
func (ur *Uring) RingFD() iofd.FD {
	return iofd.FD(ur.ringFd)
}

// ========================================
// Socket Operations
// ========================================

// SocketRaw creates a socket using io_uring.
// The fd field in sqeCtx is ignored (will be set to domain by the kernel).
// WithFileIndex selects direct-descriptor creation through the same checked
// zero-based target domain as SocketDirect.
func (ur *Uring) SocketRaw(sqeCtx SQEContext, domain, typ, proto int, options ...OpOptionFunc) error {
	flags, fileIndex := ur.socketOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	if fileIndex != nil {
		return ur.socketDirect(ctx, domain, typ, proto, *fileIndex)
	}
	return ur.socket(ctx, domain, typ, proto)
}

// TCP4Socket creates a TCP IPv4 socket.
func (ur *Uring) TCP4Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET, SOCK_STREAM|SOCK_CLOEXEC, IPPROTO_TCP, options...)
}

// TCP6Socket creates a TCP IPv6 socket.
func (ur *Uring) TCP6Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET6, SOCK_STREAM|SOCK_CLOEXEC, IPPROTO_TCP, options...)
}

// UDP4Socket creates a UDP IPv4 socket.
func (ur *Uring) UDP4Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET, SOCK_DGRAM|SOCK_CLOEXEC, IPPROTO_UDP, options...)
}

// UDP6Socket creates a UDP IPv6 socket.
func (ur *Uring) UDP6Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET6, SOCK_DGRAM|SOCK_CLOEXEC, IPPROTO_UDP, options...)
}

// UDPLITE4Socket creates a UDP-Lite IPv4 socket.
func (ur *Uring) UDPLITE4Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET, SOCK_DGRAM|SOCK_CLOEXEC, IPPROTO_UDPLITE, options...)
}

// UDPLITE6Socket creates a UDP-Lite IPv6 socket.
func (ur *Uring) UDPLITE6Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET6, SOCK_DGRAM|SOCK_CLOEXEC, IPPROTO_UDPLITE, options...)
}

// SCTP4Socket creates an SCTP IPv4 socket.
func (ur *Uring) SCTP4Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET, SOCK_SEQPACKET|SOCK_CLOEXEC, IPPROTO_SCTP, options...)
}

// SCTP6Socket creates an SCTP IPv6 socket.
func (ur *Uring) SCTP6Socket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_INET6, SOCK_SEQPACKET|SOCK_CLOEXEC, IPPROTO_SCTP, options...)
}

// UnixSocket creates a Unix domain socket.
func (ur *Uring) UnixSocket(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketRaw(sqeCtx, AF_LOCAL, SOCK_SEQPACKET|SOCK_CLOEXEC, 0, options...)
}

// SocketDirect creates a socket directly into a registered file table slot.
// The fileIndex specifies which slot to use (0-based), or use IORING_FILE_INDEX_ALLOC
// for auto-allocation (the allocated index is returned in CQE res).
// IORING_FILE_INDEX_ALLOC-1 is not a valid explicit slot because the kernel
// encoding reserves the next value for auto-allocation.
// SOCK_CLOEXEC is not supported for direct descriptors.
// Requires registered files via RegisterFiles or RegisterFilesSparse.
func (ur *Uring) SocketDirect(sqeCtx SQEContext, domain, typ, proto int, fileIndex uint32, options ...OpOptionFunc) error {
	flags, _ := ur.socketOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.socketDirect(ctx, domain, typ, proto, fileIndex)
}

// TCP4SocketDirect creates a TCP IPv4 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) TCP4SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET, SOCK_STREAM|SOCK_NONBLOCK, IPPROTO_TCP, IORING_FILE_INDEX_ALLOC, options...)
}

// TCP6SocketDirect creates a TCP IPv6 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) TCP6SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET6, SOCK_STREAM|SOCK_NONBLOCK, IPPROTO_TCP, IORING_FILE_INDEX_ALLOC, options...)
}

// UDP4SocketDirect creates a UDP IPv4 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) UDP4SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET, SOCK_DGRAM|SOCK_NONBLOCK, IPPROTO_UDP, IORING_FILE_INDEX_ALLOC, options...)
}

// UDP6SocketDirect creates a UDP IPv6 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) UDP6SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET6, SOCK_DGRAM|SOCK_NONBLOCK, IPPROTO_UDP, IORING_FILE_INDEX_ALLOC, options...)
}

// UDPLITE4SocketDirect creates a UDP-Lite IPv4 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) UDPLITE4SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET, SOCK_DGRAM|SOCK_NONBLOCK, IPPROTO_UDPLITE, IORING_FILE_INDEX_ALLOC, options...)
}

// UDPLITE6SocketDirect creates a UDP-Lite IPv6 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) UDPLITE6SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET6, SOCK_DGRAM|SOCK_NONBLOCK, IPPROTO_UDPLITE, IORING_FILE_INDEX_ALLOC, options...)
}

// SCTP4SocketDirect creates an SCTP IPv4 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) SCTP4SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET, SOCK_SEQPACKET|SOCK_NONBLOCK, IPPROTO_SCTP, IORING_FILE_INDEX_ALLOC, options...)
}

// SCTP6SocketDirect creates an SCTP IPv6 socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) SCTP6SocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_INET6, SOCK_SEQPACKET|SOCK_NONBLOCK, IPPROTO_SCTP, IORING_FILE_INDEX_ALLOC, options...)
}

// UnixSocketDirect creates a Unix domain socket directly into a registered file table slot.
// Uses IORING_FILE_INDEX_ALLOC for auto-allocation; returns slot index in CQE res.
func (ur *Uring) UnixSocketDirect(sqeCtx SQEContext, options ...OpOptionFunc) error {
	return ur.SocketDirect(sqeCtx, AF_LOCAL, SOCK_SEQPACKET|SOCK_NONBLOCK, 0, IORING_FILE_INDEX_ALLOC, options...)
}

// Bind binds a socket to an address.
func (ur *Uring) Bind(sqeCtx SQEContext, addr Addr, options ...OpOptionFunc) error {
	flags := ur.bindOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.bind(ctx, AddrToSockaddr(addr))
}

// Listen starts listening on a socket.
func (ur *Uring) Listen(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags, backlog := ur.listenOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.listen(ctx, backlog)
}

// Accept accepts a new connection from a listener socket.
// The fd in sqeCtx should be set to the listener socket.
func (ur *Uring) Accept(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags, ioprio := ur.acceptOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.accept(ctx, ioprio)
}

// SubmitAcceptMultishot submits the raw kernel multishot accept opcode.
// For the managed subscription helper, use [Uring.AcceptMultishot].
func (ur *Uring) SubmitAcceptMultishot(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags, ioprio := ur.acceptOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.accept(ctx, ioprio|IORING_ACCEPT_MULTISHOT)
}

// AcceptDirect accepts a connection directly into a registered file table slot.
// The fileIndex specifies which slot to use (0-based), or use IORING_FILE_INDEX_ALLOC
// for auto-allocation (the allocated index is returned in CQE res).
// IORING_FILE_INDEX_ALLOC-1 is not a valid explicit slot because the kernel
// encoding reserves the next value for auto-allocation.
// SOCK_CLOEXEC is not supported with direct accept.
// Requires registered files via RegisterFiles or RegisterFilesSparse.
func (ur *Uring) AcceptDirect(sqeCtx SQEContext, fileIndex uint32, options ...OpOptionFunc) error {
	flags, ioprio := ur.acceptOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.acceptDirect(ctx, ioprio, fileIndex)
}

// SubmitAcceptDirectMultishot submits the raw kernel multishot accept-direct opcode.
// Each accepted connection uses the next available slot from auto-allocation.
// fileIndex must be IORING_FILE_INDEX_ALLOC.
func (ur *Uring) SubmitAcceptDirectMultishot(sqeCtx SQEContext, fileIndex uint32, options ...OpOptionFunc) error {
	flags, ioprio := ur.acceptOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.acceptDirect(ctx, ioprio|IORING_ACCEPT_MULTISHOT, fileIndex)
}

// Connect initiates a socket connection to a remote address.
func (ur *Uring) Connect(sqeCtx SQEContext, remote Addr, options ...OpOptionFunc) error {
	flags := ur.connectOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.connect(ctx, AddrToSockaddr(remote))
}

// Receive performs a socket receive operation.
// If b is nil, it uses kernel buffer selection without MSG_WAITALL.
// If b is non-nil, it uses MSG_WAITALL, and caller must keep b valid until the
// operation completes.
// WithOffset without WithN receives into the remaining buffer range.
func (ur *Uring) Receive(sqeCtx SQEContext, pollFD PollFd, b []byte, options ...OpOptionFunc) error {
	return ur.ReceiveFD(sqeCtx, iofd.FD(pollFD.Fd()), b, options...)
}

// ReceiveFD performs a socket receive operation using an iofd.FD value instead
// of a PollFd interface. The fd value is encoded verbatim; when sqeCtx carries
// IOSQE_FIXED_FILE, it denotes a registered-file index. If b is nil, ReceiveFD
// uses kernel buffer selection without MSG_WAITALL. If b is non-nil, it uses
// MSG_WAITALL, and caller must keep b valid until the operation completes.
// WithOffset without WithN receives into the remaining buffer range.
func (ur *Uring) ReceiveFD(sqeCtx SQEContext, fd iofd.FD, b []byte, options ...OpOptionFunc) error {
	ctx := sqeCtx.WithFD(fd)
	if b == nil {
		flags, ioprio, bufSize, bufGroup := ur.receiveWithBufferSelectFDOptions(fd, options)
		ctx = ctx.OrFlags(flags | ur.readLikeOpFlags)
		return ur.receiveWithBufferSelect(ctx, ioprio, bufSize, bufGroup)
	}
	flags, ioprio, offset, n := ur.receiveOptions(b, options)
	if offset < 0 {
		return ErrInvalidParam
	}
	ctx = ctx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.receive(ctx, ioprio, b, uint64(offset), n)
}

// SubmitReceiveMultishot submits the raw kernel multishot receive opcode.
// For the managed subscription helper, use [Uring.ReceiveMultishot].
// b must be nil because multishot receive requires kernel buffer selection.
// WithReadBufferSize selects the buffer group and the per-completion length cap.
// A zero size leaves the cap uncapped and selects the default-size buffer group.
func (ur *Uring) SubmitReceiveMultishot(sqeCtx SQEContext, pollFD PollFd, b []byte, options ...OpOptionFunc) error {
	return ur.SubmitReceiveMultishotFD(sqeCtx, iofd.FD(pollFD.Fd()), b, options...)
}

// SubmitReceiveMultishotFD submits the raw kernel multishot receive opcode using
// an iofd.FD value instead of a PollFd interface. The fd value is encoded
// verbatim; when sqeCtx carries IOSQE_FIXED_FILE, it denotes a registered-file
// index. b must be nil because multishot receive requires kernel buffer selection.
// WithReadBufferSize selects the buffer group and the per-completion length cap;
// zero leaves the cap uncapped and selects the default-size buffer group.
func (ur *Uring) SubmitReceiveMultishotFD(sqeCtx SQEContext, fd iofd.FD, b []byte, options ...OpOptionFunc) error {
	if b != nil {
		return ErrInvalidParam
	}
	ctx := sqeCtx.WithFD(fd)
	flags, ioprio, bufSize, bufGroup := ur.receiveWithBufferSelectFDOptions(fd, options)
	ctx = ctx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.receiveWithBufferSelect(ctx, ioprio|IORING_RECV_MULTISHOT, bufSize, bufGroup)
}

// ReceiveBundle submits a receive that can consume multiple provided buffers
// in publication order. A nil return means the request was queued.
// The CQE reports the receive result. Use [Uring.BundleIterator] to visit
// returned slots, including a selected slot carrying zero bytes.
func (ur *Uring) ReceiveBundle(sqeCtx SQEContext, pollFD PollFd, options ...OpOptionFunc) error {
	ctx := sqeCtx.WithFD(iofd.FD(pollFD.Fd()))
	flags, ioprio, bufSize, bufGroup := ur.receiveWithBufferSelectOptions(pollFD, options)
	ctx = ctx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.receiveBundle(ctx, ioprio, bufSize, bufGroup)
}

// SubmitReceiveBundleMultishot submits the raw kernel multishot bundle receive opcode.
// Each data CQE describes one bundle; IORING_CQE_F_MORE indicates that further
// completions may follow for the request.
// WithReadBufferSize selects the buffer group and the per-completion length cap.
// A zero size leaves the cap uncapped and selects the default-size buffer group.
func (ur *Uring) SubmitReceiveBundleMultishot(sqeCtx SQEContext, pollFD PollFd, options ...OpOptionFunc) error {
	ctx := sqeCtx.WithFD(iofd.FD(pollFD.Fd()))
	flags, ioprio, bufSize, bufGroup := ur.receiveWithBufferSelectOptions(pollFD, options)
	ctx = ctx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.receiveBundle(ctx, ioprio|IORING_RECV_MULTISHOT, bufSize, bufGroup)
}

// BundleIterator constructs an iterator for one bundle receive CQE from a
// package-managed buffer group. Pass the registered group of the matched receive.
// It requires F_BUFFER and a whole-slot return from that group. At EOF or on
// error, a returned slot yields one empty slice and still requires Recycle.
//
// The returned iterator borrows ring-owned backing memory. Process the buffers
// before calling Recycle. Call Recycle exactly once across all copies of the
// iterator, then do not read the yielded buffers. Recycle must run from a single
// goroutine without racing other buffer-ring recycle/advance activity on the
// same Uring.
func (ur *Uring) BundleIterator(cqe CQEView, group uint16) (BundleIterator, bool) {
	return ur.bufferRings.bundleIterator(cqe, group)
}

// Send writes data to a socket.
// Caller must keep p valid until the operation completes.
// WithOffset without WithN sends the remaining payload range.
func (ur *Uring) Send(sqeCtx SQEContext, pollFD PollFd, p []byte, options ...OpOptionFunc) error {
	return ur.SendFD(sqeCtx, iofd.FD(pollFD.Fd()), p, options...)
}

// SendFD writes data using an iofd.FD value instead of a PollFd interface. The
// fd value is encoded verbatim; when sqeCtx carries IOSQE_FIXED_FILE, it denotes
// a registered-file index. Caller must keep p valid until the operation
// completes. WithOffset without WithN sends the remaining payload range.
func (ur *Uring) SendFD(sqeCtx SQEContext, fd iofd.FD, p []byte, options ...OpOptionFunc) error {
	flags, ioprio, offset, n := ur.sendOptions(p, options)
	if offset < 0 {
		return ErrInvalidParam
	}
	ctx := sqeCtx.WithFD(fd).OrFlags(flags | ur.writeLikeOpFlags)
	return ur.send(ctx, ioprio, p, uint64(offset), n)
}

// SendFixedFD submits a scalar SEND from [Uring.RegisteredBuffer] at bufIndex.
// It requires fixed-buffer SEND support (Linux 7.2+). [WithOffset] and [WithN]
// select a range. Keep it unchanged until completion. To observe short sends,
// enable NotifySucceed and leave IOSQE_CQE_SKIP_SUCCESS clear. A plain SEND
// has no later zero-copy notification.
func (ur *Uring) SendFixedFD(sqeCtx SQEContext, fd iofd.FD, bufIndex int, options ...OpOptionFunc) error {
	return ur.submitFixedSocket(sqeCtx, fd, bufIndex, IORING_OP_SEND, options)
}

// ReceiveFixedFD submits a scalar RECV with MSG_WAITALL into the registered
// range selected by bufIndex, [WithOffset] and [WithN]. It requires kernel support
// for fixed-buffer RECV (Linux 7.2+). Leave the range untouched until completion.
// Both fixed socket methods accept IORING_RECVSEND_POLL_FIRST via WithIOPrio.
// IOSQE_FIXED_FILE selects a registered fd independently of bufIndex.
func (ur *Uring) ReceiveFixedFD(sqeCtx SQEContext, fd iofd.FD, bufIndex int, options ...OpOptionFunc) error {
	return ur.submitFixedSocket(sqeCtx, fd, bufIndex, IORING_OP_RECV, options)
}

func (ur *Uring) submitFixedSocket(ctx SQEContext, fd iofd.FD, bufIndex int, op uint8, options []OpOptionFunc) error {
	buf := ur.RegisteredBuffer(bufIndex)
	if buf == nil {
		return ErrInvalidParam
	}
	flags, ioprio, offset, n := ur.socketPayloadOptions(buf, options)
	if offset < 0 || offset > int64(len(buf)) || n < 0 || n > len(buf)-int(offset) {
		return ErrInvalidParam
	}
	if (ctx.Flags()|flags)&IOSQE_BUFFER_SELECT != 0 || ioprio&^(IORING_RECVSEND_POLL_FIRST|IORING_RECVSEND_FIXED_BUF) != 0 {
		return ErrInvalidParam
	}
	var msgFlags uint32
	if op == IORING_OP_RECV {
		flags |= ur.readLikeOpFlags
		msgFlags = MSG_WAITALL
	} else {
		flags |= ur.writeLikeOpFlags
	}
	slot, err := ur.reserveSubmitSlot()
	if err != nil {
		return err
	}
	ctx = ctx.WithOp(op).WithFD(fd).OrFlags(flags)
	addr := uint64(uintptr(unsafe.Pointer(unsafe.SliceData(buf)))) + uint64(offset)
	slot.fill6(ctx, ioprio|IORING_RECVSEND_FIXED_BUF, 0, addr, n, msgFlags)
	// The physical slot is independent of the caller's direct context tag.
	slot.sqe.bufIndex = uint16(bufIndex)
	ur.publishSubmitSlot(slot, ctx)
	return nil
}

// Timeout submits a timer. The default one-shot timer reports zero after one
// qualifying completion, or -ETIME on expiry. Use WithCount(0) to wait for time alone.
// WithTimeoutFlags(IORING_TIMEOUT_IMMEDIATE_ARG) encodes d as nonnegative
// nanoseconds on kernels supporting immediate arguments (Linux 7.1+).
func (ur *Uring) Timeout(sqeCtx SQEContext, d time.Duration, options ...OpOptionFunc) error {
	flags, cnt, timeoutFlags := ur.timeoutOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	nano := d.Nanoseconds()
	if timeoutFlags&IORING_TIMEOUT_IMMEDIATE_ARG != 0 {
		if nano < 0 || !validTimeoutCount(cnt) {
			return ErrInvalidParam
		}
		return ur.submitPacked6(ctx.WithOp(IORING_OP_TIMEOUT), 0, uint64(cnt), uint64(nano), 1, timeoutFlags)
	}
	return ur.timeout(ctx, cnt, &Timespec{Sec: nano / int64(time.Second), Nsec: nano % int64(time.Second)}, int(timeoutFlags))
}

// Shutdown submits a socket shutdown for the directions selected by how.
// Use [SHUT_RD] for reads, [SHUT_WR] for writes, or [SHUT_RDWR] for both.
// The socket descriptor remains open.
func (ur *Uring) Shutdown(sqeCtx SQEContext, how int, options ...OpOptionFunc) error {
	flags := ur.shutdownOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.shutdown(ctx, how)
}

// Nop submits a no-op request.
func (ur *Uring) Nop(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.nop(sqeCtx.OrFlags(flags))
}

// Close submits `IORING_OP_CLOSE` for the descriptor carried in sqeCtx.
// If sqeCtx carries IOSQE_FIXED_FILE, Close treats its FD field as a
// registered-file slot and emits close-direct semantics for that slot.
// It closes a target descriptor; it does not tear down the Uring instance.
func (ur *Uring) Close(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags := ur.closeOptions(options)
	return ur.close(sqeCtx.OrFlags(flags))
}

// Read performs a read operation.
// Caller must keep b valid until the operation completes.
// WithOffset(-1) uses and advances the file's current position.
func (ur *Uring) Read(sqeCtx SQEContext, b []byte, options ...OpOptionFunc) error {
	flags, ioprio, offset, n := ur.readOptions(b, options)
	if offset < -1 {
		return ErrInvalidParam
	}
	ctx := sqeCtx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.read(ctx, ioprio, b, uint64(offset), n)
}

// Write performs a write operation.
// Caller must keep b valid until the operation completes.
// WithOffset(-1) uses and advances the file's current position.
func (ur *Uring) Write(sqeCtx SQEContext, b []byte, options ...OpOptionFunc) error {
	flags, ioprio, offset, n := ur.writeOptions(b, options)
	if offset < -1 {
		return ErrInvalidParam
	}
	ctx := sqeCtx.OrFlags(flags | ur.writeLikeOpFlags)
	return ur.write(ctx, ioprio, b, uint64(offset), n)
}

// Splice submits a transfer of up to n bytes between file descriptors.
func (ur *Uring) Splice(sqeCtx SQEContext, fdIn iofd.FD, n int, options ...OpOptionFunc) error {
	flags, _, spliceFlags := ur.spliceOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.splice(ctx, fdIn, nil, nil, n, spliceFlags)
}

// Tee submits a duplication of up to length bytes between pipes.
func (ur *Uring) Tee(sqeCtx SQEContext, fdIn iofd.FD, length int, options ...OpOptionFunc) error {
	flags, _, spliceFlags := ur.teeOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.tee(ctx, fdIn, length, spliceFlags)
}

// Sync performs a file sync operation.
func (ur *Uring) Sync(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags, fsyncFlags := ur.syncOptions(options)
	return ur.fsync(sqeCtx.OrFlags(flags), fsyncFlags)
}

// ReadV submits a vectored read with file offset zero.
// Only [OpOption.Flags] is used.
// Caller must keep iovs and their backing buffers valid until the operation completes.
func (ur *Uring) ReadV(sqeCtx SQEContext, iovs [][]byte, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.readv(ctx, iovs)
}

// WriteV submits a vectored write with file offset zero.
// Only [OpOption.Flags] is used.
// Caller must keep iovs and their backing buffers valid until the operation completes.
func (ur *Uring) WriteV(sqeCtx SQEContext, iovs [][]byte, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags | ur.writeLikeOpFlags)
	return ur.writev(ctx, iovs)
}

// ReadFixed performs a read with a registered (fixed) buffer.
// WithOffset(-1) uses and advances the file's current position.
func (ur *Uring) ReadFixed(sqeCtx SQEContext, bufIndex int, options ...OpOptionFunc) ([]byte, error) {
	if bufIndex < 0 || bufIndex >= len(ur.ioUring.bufs) {
		return nil, ErrInvalidParam
	}
	flags, offset, n := ur.readFixedOptions(bufIndex, options)
	if offset < -1 {
		return nil, ErrInvalidParam
	}
	ctx := sqeCtx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.readFixed(ctx, bufIndex, uint64(offset), n)
}

// WriteFixed submits a write of up to n bytes from a registered buffer.
// WithOffset(-1) uses and advances the file's current position.
func (ur *Uring) WriteFixed(sqeCtx SQEContext, bufIndex int, n int, options ...OpOptionFunc) error {
	flags, offset := ur.writeFixedOptions(options)
	if offset < -1 {
		return ErrInvalidParam
	}
	ctx := sqeCtx.OrFlags(flags | ur.writeLikeOpFlags)
	return ur.writeFixed(ctx, bufIndex, uint64(offset), n)
}

// OpenAt opens a file at the given path relative to a directory fd.
func (ur *Uring) OpenAt(sqeCtx SQEContext, pathname string, openFlags uint32, mode uint32, options ...OpOptionFunc) error {
	flags := ur.openAtOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.openAt(ctx, pathname, openFlags, mode)
}

// FileAdvise provides advice about file access patterns.
func (ur *Uring) FileAdvise(sqeCtx SQEContext, offset int64, length int, advice uint32, options ...OpOptionFunc) error {
	if offset < 0 {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.fadvise(ctx, uint64(offset), length, advice)
}

// SendMsg sends a message with control data.
// Caller must keep buffers and oob valid until the operation completes.
func (ur *Uring) SendMsg(sqeCtx SQEContext, pollFD PollFd, buffers [][]byte, oob []byte, to Addr, options ...OpOptionFunc) error {
	flags, ioprio := ur.sendmsgOptions(options)
	ctx := sqeCtx.WithFD(iofd.FD(pollFD.Fd())).OrFlags(flags | ur.writeLikeOpFlags)
	var sa Sockaddr
	if to != nil {
		sa = AddrToSockaddr(to)
	}
	return ur.sendmsg(ctx, ioprio, buffers, oob, sa)
}

// SendMsgHeader submits an ordinary send through a caller-prepared message header.
// A nil return admits one request; its CQE reports the local byte count or error,
// including zero for an empty message. iox.ErrWouldBlock admits nothing and leaves
// msg and the context unchanged, apart from effects of caller option functions.
//
// Caller must supply a valid non-nil msg and keep the header, iovecs, address,
// control data and payload reachable, address-stable and immutable through target
// completion. SQ consumption and cancellation completion do not end this borrow.
// Context identity must also remain valid while cancellation can reference it.
//
// Only Flags and IOPrio options apply, as in SendMsg; IOPrio carries SENDMSG bits.
// Other option fields and msg.Flags are ignored; SQE message flags are zero.
// Completion-based reuse requires NotifySucceed and no IOSQE_CQE_SKIP_SUCCESS;
// callers suppressing success CQEs must establish another terminal release point.
// With preprovisioned storage and no options, submission does not allocate.
func (ur *Uring) SendMsgHeader(sqeCtx SQEContext, fd iofd.FD, msg *Msghdr, options ...OpOptionFunc) error {
	flags, ioprio := ur.sendmsgOptions(options)
	slot, err := ur.reserveSubmitSlot()
	if err != nil {
		return err
	}
	ctx := sqeCtx.WithFD(fd).WithOp(IORING_OP_SENDMSG).OrFlags(flags | ur.writeLikeOpFlags)
	slot.keep.active = true
	slot.keep.message = msg
	slot.fill6(ctx, ioprio, 0, uint64(uintptr(unsafe.Pointer(msg))), 1, 0)
	ur.publishSubmitSlot(slot, ctx)
	return nil
}

// RecvMsg receives a message through the caller-owned message header.
// Keep the header and its buffers valid at stable addresses through completion.
// On success, msg.Flags reports payload truncation (MSG_TRUNC) and control-data
// truncation (MSG_CTRUNC). Namelen can exceed the supplied address capacity.
// Restore Namelen and Controllen to the offered sizes before reusing the header.
func (ur *Uring) RecvMsg(sqeCtx SQEContext, pollFD PollFd, msg *Msghdr, options ...OpOptionFunc) error {
	flags, ioprio := ur.recvmsgOptions(options)
	ctx := sqeCtx.WithFD(iofd.FD(pollFD.Fd())).OrFlags(flags | ur.readLikeOpFlags)
	return ur.recvmsg(ctx, ioprio, msg)
}

// PollAdd adds a file descriptor to the poll set.
// Events must fit the kernel's unsigned 32-bit poll mask.
func (ur *Uring) PollAdd(sqeCtx SQEContext, events int, options ...OpOptionFunc) error {
	flags := ur.pollAddOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.pollAdd(ctx, 0, events)
}

// PollRemove removes a poll request matched by the original SQE user_data.
func (ur *Uring) PollRemove(sqeCtx SQEContext, targetUserData uint64, options ...OpOptionFunc) error {
	flags := ur.pollRemoveOptions(options)
	return ur.pollRemove(sqeCtx.OrFlags(flags), targetUserData)
}

// PollAddMultishot adds a persistent poll request that generates multiple CQEs.
// Unlike PollAdd which requires re-submission after each event, multishot poll
// automatically re-arms and continues generating CQEs until cancelled.
// Each CQE has IORING_CQE_F_MORE set while poll continues; the final CQE
// has !IORING_CQE_F_MORE when poll terminates or is cancelled.
// Events must fit the kernel's unsigned 32-bit poll mask.
func (ur *Uring) PollAddMultishot(sqeCtx SQEContext, events int, options ...OpOptionFunc) error {
	flags := ur.pollAddOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.pollAdd(ctx, IORING_POLL_ADD_MULTI, events)
}

// PollAddLevel returns ErrNotSupported because the Linux io_uring poll ABI
// does not admit IORING_POLL_ADD_LEVEL in a POLL_ADD submission.
func (ur *Uring) PollAddLevel(sqeCtx SQEContext, events int, options ...OpOptionFunc) error {
	return ErrNotSupported
}

// PollAddMultishotLevel returns ErrNotSupported because the Linux io_uring
// poll ABI does not admit IORING_POLL_ADD_LEVEL in a POLL_ADD submission.
func (ur *Uring) PollAddMultishotLevel(sqeCtx SQEContext, events int, options ...OpOptionFunc) error {
	return ErrNotSupported
}

// PollUpdate modifies an existing poll request in-place without cancellation.
// This atomically updates the poll events and/or userData of an active poll.
//
// Parameters:
//   - sqeCtx: Context for this update operation
//   - oldUserData: userData of the target poll request to update
//   - newUserData: New userData (used if updateFlags includes IORING_POLL_UPDATE_USER_DATA)
//   - newEvents: New poll events (used if updateFlags includes IORING_POLL_UPDATE_EVENTS)
//   - updateFlags: Combination of:
//     IORING_POLL_UPDATE_EVENTS - update the poll event mask
//     IORING_POLL_UPDATE_USER_DATA - update the userData
//
// The poll is located by matching oldUserData. If no matching poll is found,
// the operation returns -ENOENT. Zero updateFlags with zero newUserData and
// newEvents behaves as PollRemove. IORING_POLL_ADD_MULTI is not valid for
// PollUpdate because Linux preserves the existing shot mode; remove the poll
// and submit PollAddMultishot to change it. Fields without their corresponding
// update flag must be zero. Invalid update shapes return ErrInvalidParam before
// submission.
func (ur *Uring) PollUpdate(sqeCtx SQEContext, oldUserData, newUserData uint64, newEvents, updateFlags int, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.pollUpdate(ctx, oldUserData, newUserData, newEvents, updateFlags)
}

// TimeoutRemove removes a timeout request.
func (ur *Uring) TimeoutRemove(sqeCtx SQEContext, userData uint64, options ...OpOptionFunc) error {
	flags := ur.timeoutRemoveOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.timeoutRemove(ctx, userData, 0)
}

// TimeoutUpdate modifies an existing timeout request in-place.
// This atomically updates the timeout's expiration without removing and re-adding.
// The immediate argument option follows [Uring.Timeout] and applies to d only.
//
// Parameters:
//   - sqeCtx: Context for this update operation
//   - userData: userData of the target timeout to update
//   - d: New timeout duration
//   - absolute: If true, d is treated as absolute time; if false, relative from now
func (ur *Uring) TimeoutUpdate(sqeCtx SQEContext, userData uint64, d time.Duration, absolute bool, options ...OpOptionFunc) error {
	flags, timeoutFlags := ur.timeoutUpdateOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	nano := d.Nanoseconds()
	if absolute {
		timeoutFlags |= IORING_TIMEOUT_ABS
	}
	if timeoutFlags&IORING_TIMEOUT_IMMEDIATE_ARG != 0 {
		if nano < 0 {
			return ErrInvalidParam
		}
		// TIMEOUT_REMOVE updates keep the target in addr and the new time in addr2.
		return ur.submitPacked6(ctx.WithOp(IORING_OP_TIMEOUT_REMOVE), 0, uint64(nano), userData, 0, timeoutFlags|IORING_TIMEOUT_UPDATE)
	}
	ts := &Timespec{Sec: nano / int64(time.Second), Nsec: nano % int64(time.Second)}
	return ur.timeoutUpdate(ctx, userData, ts, int(timeoutFlags))
}

// AsyncCancel cancels a pending async operation matched by the user_data value
// of the original SQE.
func (ur *Uring) AsyncCancel(sqeCtx SQEContext, targetUserData uint64, options ...OpOptionFunc) error {
	flags := ur.asyncCancelOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.asyncCancel(ctx, targetUserData)
}

// AsyncCancelFD cancels operations on a specific file descriptor.
// If cancelAll is true, cancels all matching operations and returns count.
// Otherwise cancels the first matching operation.
// The FD to cancel is taken from sqeCtx.FD().
func (ur *Uring) AsyncCancelFD(sqeCtx SQEContext, cancelAll bool, options ...OpOptionFunc) error {
	flags := ur.asyncCancelOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	cancelFlags := IORING_ASYNC_CANCEL_FD
	if cancelAll {
		cancelFlags |= IORING_ASYNC_CANCEL_ALL
	}
	return ur.asyncCancelExt(ctx, 0, 0, cancelFlags)
}

// AsyncCancelOpcode cancels operations of a specific opcode type.
// If cancelAll is true, cancels all matching operations and returns count.
// Otherwise cancels the first matching operation.
func (ur *Uring) AsyncCancelOpcode(sqeCtx SQEContext, opcode uint8, cancelAll bool, options ...OpOptionFunc) error {
	flags := ur.asyncCancelOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	cancelFlags := IORING_ASYNC_CANCEL_OP
	if cancelAll {
		cancelFlags |= IORING_ASYNC_CANCEL_ALL
	}
	return ur.asyncCancelExt(ctx, 0, opcode, cancelFlags)
}

// AsyncCancelAny submits cancellation without filtering by request identity.
// It may cancel multiple pending operations. The cancellation CQE reports the
// matched count or a negative errno; each original operation has its own CQE.
func (ur *Uring) AsyncCancelAny(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags := ur.asyncCancelOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.asyncCancelExt(ctx, 0, 0, IORING_ASYNC_CANCEL_ANY)
}

// AsyncCancelAll submits a cancellation request for all pending operations.
// The cancellation CQE reports the matched count or a negative errno.
// Each original operation still has its own completion.
func (ur *Uring) AsyncCancelAll(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags := ur.asyncCancelOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.asyncCancelExt(ctx, 0, 0, IORING_ASYNC_CANCEL_ALL|IORING_ASYNC_CANCEL_ANY)
}

// Fallocate allocates a positive-length file range.
func (ur *Uring) Fallocate(sqeCtx SQEContext, mode uint32, offset int64, length int64, options ...OpOptionFunc) error {
	if offset < 0 || length <= 0 {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.fAllocate(ctx, mode, uint64(offset), length)
}

// SyncFileRange syncs a file range to storage.
func (ur *Uring) SyncFileRange(sqeCtx SQEContext, offset int64, length int, syncFlags uint32, options ...OpOptionFunc) error {
	if offset < 0 {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.syncFileRange(ctx, uint64(offset), length, syncFlags)
}

// LinkTimeout submits a deadline for the preceding IOSQE_IO_LINK chain.
// Expiry attempts cancellation; the linked operation may already have completed.
// Caller must observe both the operation and timeout CQEs before retirement.
// The immediate argument option follows [Uring.Timeout].
func (ur *Uring) LinkTimeout(sqeCtx SQEContext, d time.Duration, options ...OpOptionFunc) error {
	flags, timeoutFlags := ur.linkTimeoutOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	nano := d.Nanoseconds()
	if timeoutFlags&IORING_TIMEOUT_IMMEDIATE_ARG != 0 {
		if nano < 0 {
			return ErrInvalidParam
		}
		return ur.submitPacked6(ctx.WithOp(IORING_OP_LINK_TIMEOUT), 0, 0, uint64(nano), 1, timeoutFlags)
	}
	return ur.linkTimeout(ctx, &Timespec{Sec: nano / int64(time.Second), Nsec: nano % int64(time.Second)}, int(timeoutFlags))
}

// ========================================
// Linux 6.18+ baseline operations
// ========================================

// ReceiveZeroCopy performs a zero-copy receive operation.
// Supported Linux 6.18+ kernels provide the opcode; the operation still requires
// a registered ZCRX interface queue. zcrxIfqIdx is the queue index returned by
// RegisterZCRXIfq. ReceiveZeroCopy always enables IORING_RECV_MULTISHOT;
// WithIOPrio may additionally request IORING_RECVSEND_POLL_FIRST.
func (ur *Uring) ReceiveZeroCopy(sqeCtx SQEContext, pollFD PollFd, n int, zcrxIfqIdx uint32, options ...OpOptionFunc) error {
	flags, ioprio, _, _ := ur.receiveOptions(nil, options)
	ctx := sqeCtx.WithFD(iofd.FD(pollFD.Fd())).OrFlags(flags | ur.readLikeOpFlags)
	return ur.receiveZeroCopy(ctx, ioprio|IORING_RECV_MULTISHOT, n, zcrxIfqIdx)
}

// EpollWait performs an epoll_wait operation via io_uring.
// The opcode does not accept an inline timeout; timeout must be 0 and callers
// should use LinkTimeout when they need a deadline.
// Caller must keep events valid until the operation completes.
func (ur *Uring) EpollWait(sqeCtx SQEContext, events []EpollEvent, timeout int32, options ...OpOptionFunc) error {
	if len(events) == 0 {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.epollWait(ctx, events, timeout)
}

// ReadvFixed performs a vectored read into ranges of one registered buffer.
// bufIndex selects the registered buffer, and every iov must be a nonempty
// subslice of RegisteredBuffer(bufIndex).
// An offset of -1 uses and advances the file's current position.
func (ur *Uring) ReadvFixed(sqeCtx SQEContext, offset int64, bufIndex int, iovs [][]byte, options ...OpOptionFunc) error {
	if offset < -1 || bufIndex < 0 || bufIndex >= len(ur.ioUring.bufs) ||
		len(iovs) < 1 || len(iovs) > maxIovecs {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags | ur.readLikeOpFlags)
	return ur.readvFixed(ctx, uint64(offset), bufIndex, iovs)
}

// WritevFixed performs a vectored write from ranges of one registered buffer.
// bufIndex selects the registered buffer, and every iov must be a nonempty
// subslice of RegisteredBuffer(bufIndex).
// An offset of -1 uses and advances the file's current position.
func (ur *Uring) WritevFixed(sqeCtx SQEContext, offset int64, bufIndex int, iovs [][]byte, options ...OpOptionFunc) error {
	if offset < -1 || bufIndex < 0 || bufIndex >= len(ur.ioUring.bufs) ||
		len(iovs) < 1 || len(iovs) > maxIovecs {
		return ErrInvalidParam
	}
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags | ur.writeLikeOpFlags)
	return ur.writevFixed(ctx, uint64(offset), bufIndex, iovs)
}

// Pipe creates a pipe using io_uring.
// The fds parameter must point to a [2]iofd.FD array where the kernel
// will write the read end (fds[0]) and write end (fds[1]) file descriptors.
// On successful completion, fds[0] will be the read end and fds[1] the write end.
// Caller must keep fds valid until the operation completes. After a successful
// completion, caller owns both descriptors.
func (ur *Uring) Pipe(sqeCtx SQEContext, fds *[2]iofd.FD, pipeFlags uint32, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(flags)
	return ur.pipe(ctx, fds, pipeFlags)
}

// ========================================
// ZCRX (Zero-Copy Receive) Support
// ========================================

// RegisterZCRXIfq registers a zero-copy receive interface queue.
// region must describe the refill-ring memory (IORING_MEM_REGION_TYPE_USER).
// The kernel reads and updates area and region during this call; their backing
// memory must remain reachable and address-stable through all kernel use.
// rqEntries is the requested refill queue size; the returned RqEntries is the
// effective kernel value.
// rxBufLen is the desired receive buffer chunk size; zero requests the system
// page size. A nonzero rxBufLen must be a
// power of two no smaller than the system page size and requires
// ZCRX_FEATURE_RX_PAGE_SIZE. The method queries that capability before
// registration and does not silently fall back to a zero request.
// Requires the Linux 6.18+ baseline and ZCRX-capable network hardware;
// nonzero rxBufLen requires the Linux 7.0 capability or a backport.
func (ur *Uring) RegisterZCRXIfq(ifIdx, ifRxq uint32, rqEntries uint32, area *ZCRXAreaReg, region *RegionDesc, rxBufLen uint32) (ZCRXIfqRegistration, error) {
	if rxBufLen != 0 {
		pageSize := uint32(os.Getpagesize())
		if rxBufLen < pageSize || rxBufLen&(rxBufLen-1) != 0 {
			return ZCRXIfqRegistration{}, ErrInvalidParam
		}
		query, err := ur.QueryZCRX()
		if err != nil {
			return ZCRXIfqRegistration{}, err
		}
		if !query.supportsRXPageSize() {
			return ZCRXIfqRegistration{}, ErrNotSupported
		}
	}
	return ur.registerZCRXQueue(ifIdx, ifRxq, rqEntries, area, region, rxBufLen)
}

func (q *QueryZCRX) supportsRXPageSize() bool {
	const end = unsafe.Offsetof(q.Features) + unsafe.Sizeof(q.Features)
	return q.ResultSize >= uint32(end) && q.Features&ZCRX_FEATURE_RX_PAGE_SIZE != 0
}

func (ur *Uring) registerZCRXQueue(ifIdx, ifRxq, rqEntries uint32, area *ZCRXAreaReg, region *RegionDesc, rxBufLen uint32) (ZCRXIfqRegistration, error) {
	reg := ioUringZCRXIfqReg{
		ifIdx:     ifIdx,
		ifRxq:     ifRxq,
		rqEntries: rqEntries,
		area:      area,
		region:    region,
		rxBufLen:  rxBufLen,
	}
	err := ur.registerZCRXIfq(&reg)
	if err != nil {
		return ZCRXIfqRegistration{}, err
	}
	return zcrxIfqRegistrationResult(&reg), nil
}

func zcrxIfqRegistrationResult(reg *ioUringZCRXIfqReg) ZCRXIfqRegistration {
	effectiveRxBufLen := reg.rxBufLen
	if effectiveRxBufLen == 0 {
		effectiveRxBufLen = uint32(os.Getpagesize())
	}
	return ZCRXIfqRegistration{
		ID:        reg.zcrxID,
		RqEntries: reg.rqEntries,
		Offsets:   reg.offsets,
		RxBufLen:  effectiveRxBufLen,
	}
}

// ZCRXFlushRQ flushes the ZCRX refill queue.
// This ensures all pending refill queue entries are processed.
func (ur *Uring) ZCRXFlushRQ(zcrxID uint32) error {
	ctrl := ZCRXCtrl{
		ZcrxID: zcrxID,
		Op:     ZCRX_CTRL_FLUSH_RQ,
	}
	return ur.zcrxCtrl(&ctrl)
}

// ========================================
// Buffer Ring with Flags
// ========================================

// RegisterBufRingMMAP registers a buffer ring with kernel-allocated memory.
// The kernel allocates the ring memory and the application uses mmap to access it.
// entries must be between 1 and 32768; non-power-of-two values round up.
// The returned BufferRing is initialized and empty; populate it with Add and
// publish staged buffers with Advance.
func (ur *Uring) RegisterBufRingMMAP(entries int, groupID uint16) (*BufferRing, error) {
	return ur.RegisterBufRingWithMinLeft(entries, groupID, IOU_PBUF_RING_MMAP, 0)
}

// RegisterBufRingIncremental registers a buffer ring in incremental consumption mode.
// In this mode, buffers can be partially consumed across multiple completions.
// IORING_CQE_F_BUF_MORE reports that the selected buffer remains kernel-owned.
// entries follows the same range and rounding contract as RegisterBufRingMMAP.
// The returned BufferRing is initialized and empty; populate it with Add and
// publish staged buffers with Advance before submitting buffer-select I/O.
func (ur *Uring) RegisterBufRingIncremental(entries int, groupID uint16) (*BufferRing, error) {
	return ur.RegisterBufRingWithMinLeft(entries, groupID, IOU_PBUF_RING_INC, 0)
}

// RegisterBufRingWithFlags registers a buffer ring with specified flags.
// Flags can be combined: IOU_PBUF_RING_MMAP | IOU_PBUF_RING_INC
// entries must be between 1 and 32768; non-power-of-two values round up.
// The returned BufferRing is initialized and empty; populate it with Add and
// publish staged buffers with Advance.
func (ur *Uring) RegisterBufRingWithFlags(entries int, groupID uint16, flags uint16) (*BufferRing, error) {
	return ur.RegisterBufRingWithMinLeft(entries, groupID, flags, 0)
}

// RegisterBufRingWithMinLeft works like [Uring.RegisterBufRingWithFlags].
// A nonzero minLeft requires IOU_PBUF_RING_INC and kernel support. After a
// partial receive, Linux retires the buffer if fewer than minLeft bytes remain.
// Zero keeps the default behavior. Check [CQEView.HasBufferMore] before reuse.
func (ur *Uring) RegisterBufRingWithMinLeft(entries int, groupID, flags uint16, minLeft uint32) (*BufferRing, error) {
	r, backing, mmapSize, err := ur.registerBufRingWithFlags(entries, groupID, flags, minLeft)
	if err != nil {
		return nil, err
	}
	ur.bufRingInit(r)
	var mmapPtr unsafe.Pointer
	if mmapSize != 0 {
		mmapPtr = unsafe.Pointer(r)
	}
	ur.trackRegisteredBufRing(groupID, backing, mmapPtr, mmapSize)
	entries = roundToPowerOf2(entries)
	return &BufferRing{
		ring:    ur.ioUring,
		bufRing: r,
		entries: entries,
		mask:    uintptr(entries - 1),
	}, nil
}

// ========================================
// Fixed Files
// ========================================

// RegisterFiles registers 1 to 2^32-1 process fds for IOSQE_FIXED_FILE.
// Use -1 for an empty slot. The slice can be reused on return. An existing
// table yields ErrExists until [Uring.UnregisterFiles] succeeds.
//
// A fixed read or poll looks up a zero-based slot in the ring's table, saving
// a process-fd lookup. A linked request can reach that slot after SQ consumption.
func (ur *Uring) RegisterFiles(fds []int32) error {
	return ur.registerFileTable(len(fds), fds, 0)
}

// RegisterFilesSparse registers a table of count empty file slots.
// Use [Uring.RegisterFilesUpdate] to populate slots by index.
func (ur *Uring) RegisterFilesSparse(count uint32) error {
	return ur.registerFileTable(int(count), nil, IORING_RSRC_REGISTER_SPARSE)
}

// RegisterFilesUpdate updates registered files at the specified offset and
// returns the number of entries processed by the kernel.
// Use -1 to clear a slot, or a valid fd to set it.
// fds must have between 1 and 2^32-1 entries. The update range must fit
// within the registered file table.
// The call is synchronous. fds may be reused after it returns.
// Linux can return a positive prefix count with a nil error. Full completion
// requires updated == len(fds). A failed replacement can leave the previous
// file or an empty slot. Set or clear that slot explicitly before relying on it.
// Values below -1, including IORING_REGISTER_FILES_SKIP, yield ErrInvalidParam.
//
// For an asynchronous update, use [Uring.FilesUpdate] and retain fds through
// its completion.
func (ur *Uring) RegisterFilesUpdate(offset uint32, fds []int32) (int, error) {
	return ur.registerFilesUpdate(offset, fds)
}

// UnregisterFiles removes all registered file descriptors.
// After unregistering, IOSQE_FIXED_FILE flag must not be used
// until new files are registered.
func (ur *Uring) UnregisterFiles() error {
	return ur.unregisterFiles()
}

// RegisteredFileCount returns the table size established by [Uring.RegisterFiles]
// or [Uring.RegisterFilesSparse], including empty slots. It returns zero when
// the ring has no such table.
func (ur *Uring) RegisteredFileCount() int {
	return ur.fileSlots
}

// ========================================
// Query Interface
// ========================================

// SupportsOpcode reports whether the startup probe found kernel support for op.
// Call it after [Uring.Start] succeeds and before [Uring.Stop]. The ring layout,
// operation flags and target file can impose additional requirements.
func (ur *Uring) SupportsOpcode(op uint8) bool {
	return ur.ioUring.supportsOpcode(op)
}

// QueryOpcodes returns exclusive opcode bounds and kernel flag masks.
// Use [Uring.SupportsOpcode] to check support within the request range.
func (ur *Uring) QueryOpcodes() (*QueryOpcode, error) {
	return ur.queryOpcodes()
}

// QueryZCRX reports zero-copy receive capabilities and refill queue layout
// (Linux 6.19+). It returns nil and [ErrNotSupported] if the query is unavailable.
// Device and queue support are checked separately at registration.
func (ur *Uring) QueryZCRX() (*QueryZCRX, error) {
	return ur.queryZCRX()
}

// QuerySCQ reports the size and alignment of the shared SQ/CQ header
// (Linux 6.19+). It returns nil and [ErrNotSupported] if the query is unavailable.
// For the current ring's entry counts and SQE width, use [Features].
func (ur *Uring) QuerySCQ() (*QuerySCQ, error) {
	return ur.querySCQ()
}

// ========================================
// Memory Region Support (Linux 6.13+)
// ========================================

// RegisterMemRegion registers a memory region with the io_uring ring.
// The kernel reads and updates region during this call. Caller-provided backing
// memory must remain reachable and address-stable until ring teardown.
// With IORING_MEM_REGION_REG_WAIT_ARG, call this before [Uring.Start].
// Requires kernel 6.13+.
func (ur *Uring) RegisterMemRegion(region *RegionDesc, flags uint64) error {
	reg := ioUringMemRegionReg{
		region: region,
		flags:  flags,
	}
	return ur.registerMemRegion(&reg)
}

// ========================================
// NAPI Support (Linux 6.9+; static tracking requires Linux 6.13+)
// ========================================

// RegisterNAPI enables NAPI busy polling for network operations.
// NAPI (New API) enables kernel-side batched network packet processing.
//
// Parameters:
//   - busyPollTimeout: timeout in microseconds for busy polling
//   - preferBusyPoll: if true, prefer busy poll over sleeping
//   - strategy: IO_URING_NAPI_TRACKING_* strategy
//
// Requires kernel 6.9+.
func (ur *Uring) RegisterNAPI(busyPollTimeout uint32, preferBusyPoll bool, strategy uint32) error {
	prefer := uint8(0)
	if preferBusyPoll {
		prefer = 1
	}
	napi := NapiReg{
		BusyPollTo:     busyPollTimeout,
		PreferBusyPoll: prefer,
		Opcode:         IO_URING_NAPI_REGISTER_OP,
		OpParam:        strategy,
	}
	return ur.registerNAPI(&napi)
}

// NAPIAddStaticID adds a NAPI ID for static tracking mode.
// Use this when IO_URING_NAPI_TRACKING_STATIC is enabled.
// Requires kernel 6.13+.
func (ur *Uring) NAPIAddStaticID(napiID uint32) error {
	napi := NapiReg{
		Opcode:  IO_URING_NAPI_STATIC_ADD_ID,
		OpParam: napiID,
	}
	return ur.registerNAPI(&napi)
}

// NAPIDelStaticID removes a NAPI ID from static tracking.
// Use this when IO_URING_NAPI_TRACKING_STATIC is enabled.
// Requires kernel 6.13+.
func (ur *Uring) NAPIDelStaticID(napiID uint32) error {
	napi := NapiReg{
		Opcode:  IO_URING_NAPI_STATIC_DEL_ID,
		OpParam: napiID,
	}
	return ur.registerNAPI(&napi)
}

// UnregisterNAPI disables NAPI busy polling for this ring.
func (ur *Uring) UnregisterNAPI() error {
	return ur.unregisterNAPI()
}

// ========================================
// Clone Buffers (Linux 6.12+; offsets and replacement require Linux 6.13+)
// ========================================

// CloneBuffers clones registered buffers from another io_uring ring.
// This enables buffer sharing between multiple rings.
//
// On success, the destination retains the cloned buffers and exposes their
// slices through [Uring.RegisteredBuffer].
//
// Parameters:
//   - src: source ring
//   - srcOff: source buffer offset
//   - dstOff: destination buffer offset
//   - count: number of buffers to clone
//   - replace: if true, replace existing buffers at destination offset
//
// A zero count clones the complete source table and requires both offsets to
// be zero. Whole-table cloning requires Linux 6.12+; nonzero offsets or
// replacement require Linux 6.13+.
//
// Replacing a destination range preserves the registrations outside it.
func (ur *Uring) CloneBuffers(src *Uring, srcOff, dstOff, count uint32, replace bool) error {
	return ur.cloneBuffersFrom(src, 0, false, srcOff, dstOff, count, replace)
}

// CloneBuffersFromRegistered clones buffers from src through a task-registered
// ring index. src supplies the buffer backing storage. srcRegisteredRingIdx
// must identify src in the current Linux task's IORING_REGISTER_RING_FDS table.
// Because that table is task-local, the caller must keep source registration,
// this call, and source unregistration on the same OS thread.
//
// Cloning and replacement follow [Uring.CloneBuffers].
func (ur *Uring) CloneBuffersFromRegistered(src *Uring, srcRegisteredRingIdx uint32, srcOff, dstOff, count uint32, replace bool) error {
	return ur.cloneBuffersFrom(src, srcRegisteredRingIdx, true, srcOff, dstOff, count, replace)
}

func (ur *Uring) cloneBuffersFrom(src *Uring, srcRegisteredRingIdx uint32, registered bool, srcOff, dstOff, count uint32, replace bool) error {
	if src == nil || src.ioUring == nil {
		return ErrInvalidParam
	}
	if len(src.bufs) == 0 {
		return ErrNotFound
	}

	effectiveCount := count
	if count == 0 {
		if srcOff != 0 || dstOff != 0 {
			return ErrInvalidParam
		}
		effectiveCount = uint32(len(src.bufs))
	} else if uint64(srcOff)+uint64(count) > uint64(len(src.bufs)) {
		return ErrInvalidParam
	}

	flags := uint32(0)
	srcFD := uint32(src.ringFd)
	if registered {
		flags |= IORING_REGISTER_SRC_REGISTERED
		srcFD = srcRegisteredRingIdx
	}
	if replace {
		flags |= IORING_REGISTER_DST_REPLACE
	}
	clone := CloneBuffers{
		SrcFD:  srcFD,
		Flags:  flags,
		SrcOff: srcOff,
		DstOff: dstOff,
		Nr:     count,
	}
	if err := ur.cloneBuffers(&clone); err != nil {
		return err
	}

	srcStart := int(srcOff)
	dstStart := int(dstOff)
	dstEnd := dstStart + int(effectiveCount)
	buffers := make([][]byte, max(dstEnd, len(ur.bufs)))
	copy(buffers, ur.bufs)
	copy(buffers[dstStart:dstEnd], src.bufs[srcStart:srcStart+int(effectiveCount)])
	ur.bufs = buffers
	return nil
}

// ========================================
// Ring Resize
// ========================================

// ResizeRings resizes the SQ and CQ rings of this io_uring instance.
// Pending submissions and completions are preserved. SQE/CQE entry widths and
// context-pool capacities are unchanged. The caller must serialize resize with
// submissions, Wait, WaitDirect, WaitExtended, and Stop.
//
// Requirements:
//   - MultiIssuers and HybridPolling must both be false to retain IORING_SETUP_DEFER_TASKRUN
//   - The caller must remain locked to one OS thread from before Start through Stop
//   - The ring must not be in CQ overflow condition
//
// Parameters:
//   - newSQSize: New SQ ring size (0 keeps the current SQ size)
//   - newCQSize: New CQ ring size (0 defaults to twice the resulting SQ size)
//
// Nonzero sizes are rounded up to powers of two and clamped to kernel limits.
// The resulting CQ size must be at least the resulting SQ size.
// With IndirectSubmissionQueue, changing CQ capacity may temporarily use an
// additional ring descriptor.
// If remapping fails after the kernel commits the resize, the ring is closed.
// Supported on Linux 6.18+.
func (ur *Uring) ResizeRings(newSQSize, newCQSize uint32) error {
	if err := ur.resizeRings(newSQSize, newCQSize); err != nil {
		return err
	}
	ur.Features.SQEntries = int(ur.params.sqEntries)
	ur.Features.CQEntries = int(ur.params.cqEntries)
	return nil
}

// ========================================
// ZCRX Export (Linux 6.19+)
// ========================================

// ZCRXExport exports a ZCRX instance for cross-ring sharing.
// The returned descriptor is owned by the caller and can be passed to another
// process. The caller must close it after all users are drained.
// Requires kernel 6.19+.
func (ur *Uring) ZCRXExport(zcrxID uint32) (iofd.FD, error) {
	ctrl := ZCRXCtrl{
		ZcrxID: zcrxID,
		Op:     ZCRX_CTRL_EXPORT,
	}
	// The zcrx_fd is at offset 0 of the export data
	err := ur.zcrxCtrl(&ctrl)
	if err != nil {
		return iofd.InvalidFD, err
	}
	// Extract fd from Data field (first 4 bytes)
	fd := *(*uint32)(unsafe.Pointer(&ctrl.Data[0]))
	return iofd.FD(int32(fd)), nil
}

// ========================================
// Extended Attributes (xattr) Operations
// ========================================

// FSetXattr sets an extended attribute on a file descriptor.
// Caller must keep value valid until the operation completes.
func (ur *Uring) FSetXattr(sqeCtx SQEContext, name string, value []byte, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	return ur.ioUring.fsetxattr(sqeCtx.OrFlags(opFlags), name, value, flags)
}

// SetXattr sets an extended attribute on a path.
// Caller must keep value valid until the operation completes.
func (ur *Uring) SetXattr(sqeCtx SQEContext, path, name string, value []byte, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	return ur.ioUring.setxattr(sqeCtx.OrFlags(opFlags), path, name, value, flags)
}

// FGetXattr gets an extended attribute from a file descriptor.
// Caller must keep value valid until completion. The result length is returned in the CQE.
func (ur *Uring) FGetXattr(sqeCtx SQEContext, name string, value []byte, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.fgetxattr(sqeCtx.OrFlags(flags), name, value)
}

// GetXattr gets an extended attribute from a path.
// Caller must keep value valid until completion. The result length is returned in the CQE.
func (ur *Uring) GetXattr(sqeCtx SQEContext, path, name string, value []byte, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.getxattr(sqeCtx.OrFlags(flags), path, name, value)
}

// ========================================
// Filesystem Operations
// ========================================

// Statx gets file status with extended information.
// Caller must keep stat valid until the operation completes.
func (ur *Uring) Statx(sqeCtx SQEContext, path string, flags, mask uint32, stat *Statx, options ...OpOptionFunc) error {
	opFlags := ur.statxOptions(options)
	return ur.ioUring.statx(sqeCtx.OrFlags(opFlags), path, flags, mask, stat)
}

// RenameAt renames a file at a path.
func (ur *Uring) RenameAt(sqeCtx SQEContext, oldPath, newPath string, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.renameAtOptions(options)
	return ur.ioUring.renameAt(sqeCtx.OrFlags(opFlags), oldPath, newPath, flags)
}

// UnlinkAt removes a file or directory.
func (ur *Uring) UnlinkAt(sqeCtx SQEContext, path string, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.unlinkAtOptions(options)
	return ur.ioUring.unlinkAt(sqeCtx.OrFlags(opFlags), path, flags)
}

// MkdirAt creates a directory.
func (ur *Uring) MkdirAt(sqeCtx SQEContext, path string, mode uint32, options ...OpOptionFunc) error {
	flags := ur.mkdirAtOptions(options)
	return ur.ioUring.mkdirAt(sqeCtx.OrFlags(flags), path, 0, mode)
}

// SymlinkAt creates a symbolic link.
func (ur *Uring) SymlinkAt(sqeCtx SQEContext, target, linkpath string, options ...OpOptionFunc) error {
	flags := ur.symlinkAtOptions(options)
	return ur.ioUring.symlinkAt(sqeCtx.OrFlags(flags), target, linkpath)
}

// LinkAt creates a hard link.
func (ur *Uring) LinkAt(sqeCtx SQEContext, oldDirfd iofd.FD, oldPath, newPath string, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.linkAtOptions(options)
	return ur.ioUring.linkAt(sqeCtx.OrFlags(opFlags), oldDirfd, oldPath, newPath, flags)
}

// FTruncate truncates a file to the specified length.
func (ur *Uring) FTruncate(sqeCtx SQEContext, length int64, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.fTruncate(sqeCtx.OrFlags(flags), length)
}

// ========================================
// Futex Operations
// ========================================

// FutexWait submits an async futex wait operation.
// It waits only if the value at addr equals val; a mismatch completes with -EAGAIN.
// A matching wait completes after a wake, cancellation, or error.
// Caller must keep addr valid until the operation completes.
func (ur *Uring) FutexWait(sqeCtx SQEContext, addr *uint32, val uint64, mask uint64, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	return ur.ioUring.futexWait(sqeCtx.OrFlags(opFlags), addr, val, mask, flags)
}

// FutexWake submits an async futex wake operation.
// Wakes up to val waiters on the futex at addr, using the specified mask and flags.
// Caller must keep addr valid until the operation completes.
func (ur *Uring) FutexWake(sqeCtx SQEContext, addr *uint32, val uint64, mask uint64, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	return ur.ioUring.futexWake(sqeCtx.OrFlags(opFlags), addr, val, mask, flags)
}

// FutexWaitV submits a vectored futex wait operation.
// Waits on multiple futexes simultaneously. The waitv pointer should point to
// a struct futex_waitv array with 1 through 128 elements. flags must be zero.
// Caller must keep waitv valid until the operation completes.
func (ur *Uring) FutexWaitV(sqeCtx SQEContext, waitv unsafe.Pointer, count uint32, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	return ur.ioUring.futexWaitV(sqeCtx.OrFlags(opFlags), waitv, count, flags)
}

// ========================================
// Process Operations
// ========================================

// Waitid waits for a process to change state asynchronously.
// idtype specifies which id to wait for (P_ALL, P_PID, P_PGID, P_PIDFD).
// options must contain at least one of WEXITED, WSTOPPED, or WCONTINUED and
// may contain only waitid option flags supported by Linux.
// The siginfo_t result is written to infop.
// Caller must keep infop valid until the operation completes.
func (ur *Uring) Waitid(sqeCtx SQEContext, idtype, id int, infop unsafe.Pointer, options int, opts ...OpOptionFunc) error {
	flags := ur.operationOptions(opts)
	return ur.ioUring.waitid(sqeCtx.OrFlags(flags), idtype, id, infop, options)
}

// ========================================
// Fixed Descriptor Operations
// ========================================

// FixedFdInstall installs a fixed (registered) file descriptor into the
// normal file descriptor table. Returns the new fd in the CQE result.
// The fixedIndex is a non-negative index in the registered files table and
// must fit in int32. flags may be zero or IORING_FIXED_FD_NO_CLOEXEC.
func (ur *Uring) FixedFdInstall(sqeCtx SQEContext, fixedIndex int, flags uint32, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	ctx := sqeCtx.OrFlags(opFlags | IOSQE_FIXED_FILE)
	return ur.ioUring.fixedFdInstall(ctx, fixedIndex, flags)
}

// FilesUpdate updates registered files at the specified offset.
// The fds slice contains the new file descriptors to register.
// Use -1 to unregister a slot. offset must fit in uint32; math.MaxUint32 is
// preserved as IORING_FILE_INDEX_ALLOC.
// Caller must keep fds reachable, address-stable, and unmodified until the
// operation completes. Allocation mode writes the allocated indexes into fds.
func (ur *Uring) FilesUpdate(sqeCtx SQEContext, fds []int32, offset int, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.filesUpdate(sqeCtx.OrFlags(flags), fds, offset)
}

// ========================================
// Inter-Ring Messaging
// ========================================

// MsgRing sends a message to the ring identified by sqeCtx.FD(), which may be
// this ring. The source CQE reports the send result. On the target CQE,
// Context().Raw() contains the bits of userData and Res contains result,
// including negative values. Use distinct message IDs and local request tokens
// when both kinds of CQE share a ring.
func (ur *Uring) MsgRing(sqeCtx SQEContext, userData int64, result int32, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.msgRing(sqeCtx.OrFlags(flags), userData, result)
}

// MsgRingFD installs a reference to a registered file in another io_uring instance.
// sqeCtx.FD() selects the target ring; both rings need registered file tables.
// srcFD is the source slot, which remains registered. dstSlot selects a target
// slot, replacing its current file, or IORING_FILE_INDEX_ALLOC to allocate one.
// userData identifies the target CQE; skipCQE suppresses only that CQE.
//
// When posted, successful source and target CQEs report the same result:
//
//	dstSlot                  Res
//	Explicit slot            0
//	IORING_FILE_INDEX_ALLOC  Allocated slot index
//
// A source CQE reporting -EOVERFLOW means installation succeeded and the target
// notification failed. With IORING_FILE_INDEX_ALLOC, this result omits the
// allocated slot index. Reconcile the target table before retrying.
func (ur *Uring) MsgRingFD(sqeCtx SQEContext, srcFD uint32, dstSlot uint32, userData int64, skipCQE bool, options ...OpOptionFunc) error {
	opFlags := ur.operationOptions(options)
	var flags uint32
	if skipCQE {
		flags = IORING_MSG_RING_CQE_SKIP
	}
	return ur.ioUring.msgRingFD(sqeCtx.OrFlags(opFlags), srcFD, dstSlot, userData, flags)
}

// ========================================
// Passthrough Commands
// ========================================

// UringCmd submits a generic passthrough command. It encodes cmdData through
// sqe.addr and sqe.len; use UringCmdInline for drivers that consume sqe.cmd.
// The submission path retains cmdData until the kernel consumes the SQE. Because the
// kernel driver may hold cmdData asynchronously until the CQE is posted, caller
// must keep cmdData valid until the completion is reaped.
func (ur *Uring) UringCmd(sqeCtx SQEContext, cmdOp uint32, cmdData []byte, options ...OpOptionFunc) error {
	flags, cmdFlags := ur.uringCmdOptions(options)
	return ur.ioUring.uringCmd(sqeCtx.OrFlags(flags), cmdOp, cmdData, cmdFlags)
}

// UringCmdInline submits an ordinary IORING_OP_URING_CMD operation with up to
// 80 bytes copied into the SQE command area. It requires a ring created with
// Options.SQE128; otherwise it returns ErrNotSupported. It does not retain
// cmdData or require support for the separate IORING_OP_URING_CMD128 opcode.
func (ur *Uring) UringCmdInline(sqeCtx SQEContext, cmdOp uint32, cmdData []byte, options ...OpOptionFunc) error {
	flags, cmdFlags := ur.uringCmdOptions(options)
	return ur.ioUring.uringCmdInline(sqeCtx.OrFlags(flags), cmdOp, cmdData, cmdFlags)
}

// Nop128 submits IORING_OP_NOP128. It returns [ErrNotSupported] before
// submission if the ring lacks 128-byte slots or [Uring.SupportsOpcode]
// reports that the kernel lacks this opcode.
func (ur *Uring) Nop128(sqeCtx SQEContext, options ...OpOptionFunc) error {
	flags := ur.operationOptions(options)
	return ur.ioUring.nop128(sqeCtx.OrFlags(flags))
}

// UringCmd128 submits IORING_OP_URING_CMD128 with up to 80 inline bytes.
// It returns [ErrNotSupported] before submission unless the ring has 128-byte
// slots and [Uring.SupportsOpcode] reports support for this opcode.
func (ur *Uring) UringCmd128(sqeCtx SQEContext, cmdOp uint32, cmdData []byte, options ...OpOptionFunc) error {
	flags, cmdFlags := ur.uringCmdOptions(options)
	return ur.ioUring.uringCmd128(sqeCtx.OrFlags(flags), cmdOp, cmdData, cmdFlags)
}
