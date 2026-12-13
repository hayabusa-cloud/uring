// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring

import (
	"errors"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"

	"code.hybscloud.com/iox"
)

type zcrxCQE32 struct {
	base ioUringCqe
	ext  ZCRXCqe
}

type zcrxRecordingHandler struct {
	errors          []error
	data            []*ZCRXBuffer
	stopped         int
	continueOnError bool
	events          []string
}

type zcrxBlockingStoppedHandler struct {
	onStopped func()
}

func (h *zcrxRecordingHandler) OnData(buf *ZCRXBuffer) bool {
	h.data = append(h.data, buf)
	h.events = append(h.events, "data")
	return true
}

func (h *zcrxRecordingHandler) OnError(err error) bool {
	h.errors = append(h.errors, err)
	h.events = append(h.events, "error")
	return h.continueOnError
}

func (h *zcrxRecordingHandler) OnStopped() {
	h.stopped++
	h.events = append(h.events, "stopped")
}

func (h *zcrxBlockingStoppedHandler) OnData(*ZCRXBuffer) bool { return true }
func (h *zcrxBlockingStoppedHandler) OnError(error) bool      { return true }
func (h *zcrxBlockingStoppedHandler) OnStopped() {
	if h.onStopped != nil {
		h.onStopped()
	}
}

func TestZCRXReceiverHandleCQETerminalErrorPreservesErrorAndClearsIdentity(t *testing.T) {
	pool := NewContextPools(1)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}

	h := &zcrxRecordingHandler{}
	r := &ZCRXReceiver{pool: pool, handler: h, ext: ext}
	r.state.Store(zcrxStateActive)
	view := CQEView{Res: -int32(EINVAL), ctx: PackExtended(ext)}
	r.userData.Store(view.ctx.Raw())

	r.handleCQE(view, &ioUringCqe{})

	if len(h.errors) != 1 {
		t.Fatalf("OnError calls: got %d, want 1", len(h.errors))
	}
	if !errors.Is(h.errors[0], ErrInvalidParam) {
		t.Fatalf("OnError err: got %v, want %v", h.errors[0], ErrInvalidParam)
	}
	if h.stopped != 1 {
		t.Fatalf("OnStopped calls: got %d, want 1", h.stopped)
	}
	if got := r.userData.Load(); got != 0 {
		t.Fatalf("userData: got %d, want 0", got)
	}
	if r.ext != nil {
		t.Fatal("ext: got non-nil, want nil")
	}
	if got := pool.ExtendedAvailable(); got != 1 {
		t.Fatalf("available contexts after terminal CQE: got %d, want 1", got)
	}
}

func TestZCRXReceiverHandleCQETerminalErrorDoesNotCancelDeadRequest(t *testing.T) {
	prev := zcrxAsyncCancelByUserData
	defer func() { zcrxAsyncCancelByUserData = prev }()

	calls := 0
	zcrxAsyncCancelByUserData = func(ring *Uring, _ SQEContext, userData uint64) error {
		calls++
		return nil
	}

	pool := NewContextPools(4)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}

	h := &zcrxRecordingHandler{}
	r := &ZCRXReceiver{pool: pool, handler: h, ext: ext}
	r.userData.Store(654)
	r.state.Store(zcrxStateActive)

	view := CQEView{Res: -int32(EINVAL), ctx: PackExtended(ext)}
	r.handleCQE(view, &ioUringCqe{})

	if calls != 0 {
		t.Fatalf("terminal error issued %d cancel submissions, want 0", calls)
	}
	if got := r.state.Load(); got != zcrxStateStopped {
		t.Fatalf("state: got %d, want %d", got, zcrxStateStopped)
	}
	if len(h.errors) != 1 {
		t.Fatalf("OnError calls: got %d, want 1", len(h.errors))
	}
	if h.stopped != 1 {
		t.Fatalf("OnStopped calls: got %d, want 1", h.stopped)
	}
}

func TestZCRXConfigValidateRqEntriesPowerOfTwo(t *testing.T) {
	pageSize := os.Getpagesize()
	tests := []struct {
		name      string
		rqEntries int
		wantErr   bool
	}{
		{name: "zero", rqEntries: 0, wantErr: true},
		{name: "negative", rqEntries: -2, wantErr: true},
		{name: "non power of two", rqEntries: 3, wantErr: true},
		{name: "power of two", rqEntries: 1024, wantErr: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := ZCRXConfig{
				IfName:    "eth0",
				RxQueue:   0,
				RqEntries: tt.rqEntries,
				ChunkSize: pageSize, // valid ChunkSize so only RqEntries is under test
			}

			err := cfg.validate()
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidParam) {
					t.Fatalf("validate() error = %v, want %v", err, ErrInvalidParam)
				}
				return
			}
			if err != nil {
				t.Fatalf("validate() error = %v, want nil", err)
			}
		})
	}
}

func TestZCRXConfigValidateUint32Domains(t *testing.T) {
	pageSize := os.Getpagesize()
	oversized := oversizedLen32(t)

	tests := []struct {
		name string
		cfg  ZCRXConfig
	}{
		{
			name: "rx queue",
			cfg: ZCRXConfig{
				IfName:    "eth0",
				RxQueue:   oversized,
				RqEntries: 1024,
				ChunkSize: pageSize,
			},
		},
		{
			name: "rq entries",
			cfg: ZCRXConfig{
				IfName:    "eth0",
				RxQueue:   0,
				RqEntries: oversized,
				ChunkSize: pageSize,
			},
		},
		{
			name: "chunk size",
			cfg: ZCRXConfig{
				IfName:    "eth0",
				RxQueue:   0,
				RqEntries: 1024,
				ChunkSize: oversized,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.validate(); !errors.Is(err, ErrInvalidParam) {
				t.Fatalf("validate() error = %v, want %v", err, ErrInvalidParam)
			}
		})
	}
}

func TestZCRXConfigDefaults(t *testing.T) {
	var cfg ZCRXConfig
	cfg.defaults()
	if cfg.AreaSize <= 0 || cfg.RqEntries <= 0 {
		t.Fatalf("defaults left area or queue empty: %+v", cfg)
	}
	// Even an explicit request for one page would require ZCRX_FEATURE_RX_PAGE_SIZE.
	if cfg.ChunkSize != 0 {
		t.Fatalf("default ChunkSize = %d, want 0", cfg.ChunkSize)
	}
}

func TestZCRXRefillQPublishesReleasedBuffers(t *testing.T) {
	head := uint32(0)
	tail := uint32(0)
	rqes := make([]ZCRXRqe, 8)
	q := &zcrxRefillQ{
		kHead:   &head,
		kTail:   &tail,
		rqes:    rqes,
		entries: uint32(len(rqes)),
		mask:    uint32(len(rqes) - 1),
	}

	for i := range 4 {
		buf := &ZCRXBuffer{}
		buf.reset(make([]byte, 512), 1024, uint64(i*1024), 0xABCD000000000000, q)
		if err := buf.Release(); err != nil {
			t.Fatalf("Release(%d): %v", i, err)
		}
		if got := tail; got != uint32(i+1) {
			t.Fatalf("published tail after Release(%d): got %d, want %d", i, got, i+1)
		}
	}

	if got := q.tail; got != 4 {
		t.Fatalf("tail: got %d, want 4", got)
	}
	for i, wantOffset := range []uint64{0, 1024, 2048, 3072} {
		want := wantOffset | 0xABCD000000000000
		if got := q.rqes[i].Off; got != want {
			t.Fatalf("rqes[%d].Off: got %#x, want %#x", i, got, want)
		}
		if got := q.rqes[i].Len; got != 1024 {
			t.Fatalf("rqes[%d].Len: got %d, want 1024", i, got)
		}
	}
}

func TestNewZCRXRefillQUsesEffectiveRegistrationEntries(t *testing.T) {
	region := struct {
		head uint32
		tail uint32
		rqes [8]ZCRXRqe
	}{}
	registration := ZCRXIfqRegistration{
		RqEntries: uint32(len(region.rqes)),
		Offsets: ZCRXOffsets{
			Head: uint32(unsafe.Offsetof(region.head)),
			Tail: uint32(unsafe.Offsetof(region.tail)),
			Rqes: uint32(unsafe.Offsetof(region.rqes)),
		},
	}

	q := newZCRXRefillQ(unsafe.Pointer(&region), registration)
	if q.kHead != &region.head || q.kTail != &region.tail {
		t.Fatalf("head/tail = {%p, %p}, want {%p, %p}", q.kHead, q.kTail, &region.head, &region.tail)
	}
	if got := len(q.rqes); got != int(registration.RqEntries) {
		t.Fatalf("refill slice length = %d, want %d", got, registration.RqEntries)
	}
	if q.entries != registration.RqEntries || q.mask != registration.RqEntries-1 {
		t.Fatalf("entries/mask = {%d, %d}, want {%d, %d}", q.entries, q.mask, registration.RqEntries, registration.RqEntries-1)
	}
	if q.tail != 0 || region.head != 0 || region.tail != 0 {
		t.Fatalf("initial local/head/tail = {%d, %d, %d}, want all zero", q.tail, region.head, region.tail)
	}
	if got := q.available(); got != registration.RqEntries {
		t.Fatalf("initial available = %d, want %d", got, registration.RqEntries)
	}
	for i, rqe := range region.rqes {
		if rqe != (ZCRXRqe{}) {
			t.Fatalf("initial rqes[%d] = %+v, want zero", i, rqe)
		}
	}
}

func TestZCRXRefillQAvailableTracksProducerCapacity(t *testing.T) {
	head := uint32(2)
	tail := uint32(5)
	q := &zcrxRefillQ{
		kHead:   &head,
		kTail:   &tail,
		entries: 8,
		tail:    tail,
	}

	if got := q.available(); got != 5 {
		t.Fatalf("available: got %d, want 5", got)
	}
	head = 5
	if got := q.available(); got != 8 {
		t.Fatalf("available after kernel advance: got %d, want 8", got)
	}
}

func TestZCRXReceiverRefillsDeliveredSlots(t *testing.T) {
	page := uint32(os.Getpagesize())
	for _, tt := range []struct {
		name     string
		reported uint32
		want     uint32
	}{
		{"default", 0, page},
		{"two pages", 2 * page, 2 * page},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Two deliveries share a single refill entry.
			region := struct {
				head, tail uint32
				entry      ZCRXRqe
			}{}
			reg := zcrxIfqRegistrationResult(&ioUringZCRXIfqReg{
				zcrxID:    17,
				rqEntries: 1,
				rxBufLen:  tt.reported,
				offsets: ZCRXOffsets{
					Head: uint32(unsafe.Offsetof(region.head)),
					Tail: uint32(unsafe.Offsetof(region.tail)),
					Rqes: uint32(unsafe.Offsetof(region.entry)),
				},
			})
			const token = uint64(1) << IORING_ZCRX_AREA_SHIFT
			area := make([]byte, 2*tt.want)
			mapped := zcrxArea{
				ptr:      unsafe.Pointer(unsafe.SliceData(area)),
				size:     len(area),
				ringPtr:  unsafe.Pointer(&region),
				ringSize: int(unsafe.Sizeof(region)),
			}
			ring, pool := &Uring{}, NewContextPools(1)
			r := mapped.newReceiver(ring, pool, token, reg)
			if r.ring != ring || r.pool != pool || r.zcrxID != reg.ID {
				t.Fatal("receiver lost its owner, context pool or registration ID")
			}
			h := &zcrxRecordingHandler{}
			r.handler = h

			// Short payloads begin inside their respective slots.
			first, second := uint64(4), uint64(tt.want)+8
			copy(area[second:], "data")
			for _, off := range []uint64{first, second} {
				raw := zcrxCQE32{ext: ZCRXCqe{Off: token | off}}
				r.deliverData(CQEView{Res: 4, Flags: IORING_CQE_F_MORE}, &raw.base)
			}
			if len(h.errors) != 0 || len(h.data) != 2 {
				t.Fatalf("got %d deliveries and errors %v, want two deliveries and no errors", len(h.data), h.errors)
			}

			if !(NoopZCRXHandler{}).OnData(h.data[0]) {
				t.Fatal("first release should fill the refill queue")
			}
			want := ZCRXRqe{Off: token | first, Len: tt.want}
			if region.tail != 1 || region.entry != want {
				t.Fatalf("first release: tail %d, entry %+v, want 1, %+v", region.tail, region.entry, want)
			}

			buf := h.data[1]
			if got := buf.Bytes(); string(got) != "data" || &got[0] != &area[second] {
				t.Fatalf("second payload = %q, want a view of the delivered bytes", got)
			}
			if err := buf.Release(); !errors.Is(err, iox.ErrWouldBlock) {
				t.Fatalf("release on full queue = %v, want %v", err, iox.ErrWouldBlock)
			}
			if region.tail != 1 || region.entry != want {
				t.Fatalf("blocked release changed queue: tail %d, entry %+v", region.tail, region.entry)
			}
			if got := string(buf.Bytes()); got != "data" {
				t.Fatalf("payload after blocked release = %q, want data", got)
			}

			region.head++ // The kernel consumed the first entry.
			if err := buf.Release(); err != nil {
				t.Fatalf("retry release: %v", err)
			}
			want = ZCRXRqe{Off: token | second, Len: tt.want}
			if region.tail != 2 || region.entry != want {
				t.Fatalf("retry: tail %d, entry %+v, want 2, %+v", region.tail, region.entry, want)
			}
		})
	}
}

func TestZCRXRefillQPushReturnsErrWouldBlockWhenFull(t *testing.T) {
	head := uint32(0)
	tail := uint32(1)
	rqes := make([]ZCRXRqe, 1)
	q := &zcrxRefillQ{
		kHead:   &head,
		kTail:   &tail,
		rqes:    rqes,
		entries: uint32(len(rqes)),
		mask:    uint32(len(rqes) - 1),
	}
	q.tail = 1 // ring full

	err := q.push(0, 0xABCD000000000000, 1024)
	if !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("push err: got %v, want %v", err, iox.ErrWouldBlock)
	}
	if got := q.tail; got != 1 {
		t.Fatalf("tail: got %d, want 1 (unchanged after full)", got)
	}
}

func TestZCRXReceiverDeliverDataRejectsOutOfBoundsCQE(t *testing.T) {
	area := make([]byte, 16)
	h := &zcrxRecordingHandler{}
	r := &ZCRXReceiver{
		area: zcrxArea{
			ptr:  unsafe.Pointer(unsafe.SliceData(area)),
			size: len(area),
		},
		handler: h,
	}
	view := CQEView{Res: 8, Flags: IORING_CQE_F_MORE}
	raw := &zcrxCQE32{}
	raw.ext.Off = 12

	r.deliverData(view, &raw.base)

	if len(h.data) != 0 {
		t.Fatalf("OnData calls: got %d, want 0", len(h.data))
	}
	if len(h.errors) != 1 {
		t.Fatalf("OnError calls: got %d, want 1", len(h.errors))
	}
	if h.errors[0] == nil || h.errors[0].Error() == "" {
		t.Fatal("expected detailed bounds error")
	}
	if h.stopped != 0 {
		t.Fatalf("OnStopped calls: got %d, want 0", h.stopped)
	}
}

func TestZCRXReceiverDeliverDataZeroLengthPayload(t *testing.T) {
	h := &zcrxRecordingHandler{}
	head := uint32(0)
	tail := uint32(0)
	rqes := make([]ZCRXRqe, 2)
	const areaToken = 0xABCD000000000000
	rq := &zcrxRefillQ{
		kHead:   &head,
		kTail:   &tail,
		rqes:    rqes,
		entries: uint32(len(rqes)),
		mask:    uint32(len(rqes) - 1),
	}
	r := &ZCRXReceiver{
		handler: h,
		area: zcrxArea{
			token:     areaToken,
			chunkSize: 4096,
			rq:        rq,
		},
	}
	view := CQEView{Res: 0, Flags: IORING_CQE_F_MORE}
	raw := &zcrxCQE32{}
	raw.ext.Off = areaToken | 16

	r.deliverData(view, &raw.base)

	if len(h.errors) != 0 {
		t.Fatalf("OnError calls: got %d, want 0", len(h.errors))
	}
	if len(h.data) != 1 {
		t.Fatalf("OnData calls: got %d, want 1", len(h.data))
	}
	if got := h.data[0].Len(); got != 0 {
		t.Fatalf("buffer length: got %d, want 0", got)
	}
	if got := h.data[0].Bytes(); len(got) != 0 {
		t.Fatalf("buffer bytes length: got %d, want 0", len(got))
	}
	// Zero-length completions carry no refill identity; Release is a no-op.
	if err := h.data[0].Release(); err != nil {
		t.Fatalf("Release error: %v", err)
	}
	if got := rq.tail; got != 0 {
		t.Fatalf("tail: got %d, want 0 (no refill for zero-length)", got)
	}
}

func TestZCRXReceiverStopLeavesReceiverActiveWhenCancelFails(t *testing.T) {
	prev := zcrxAsyncCancelByUserData
	zcrxAsyncCancelByUserData = func(ring *Uring, _ SQEContext, userData uint64) error {
		return ErrInvalidParam
	}
	t.Cleanup(func() {
		zcrxAsyncCancelByUserData = prev
	})

	r := &ZCRXReceiver{}
	r.userData.Store(123)
	r.state.Store(zcrxStateActive)

	err := r.Stop()
	if !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("Stop error: got %v, want %v", err, ErrInvalidParam)
	}
	if got := r.state.Load(); got != zcrxStateActive {
		t.Fatalf("state: got %d, want %d", got, zcrxStateActive)
	}
}

func TestNoopZCRXHandlerStopsWhenReleaseWouldBlock(t *testing.T) {
	head := uint32(0)
	tail := uint32(1)
	rqes := make([]ZCRXRqe, 1)
	q := &zcrxRefillQ{
		kHead:   &head,
		kTail:   &tail,
		rqes:    rqes,
		entries: uint32(len(rqes)),
		mask:    uint32(len(rqes) - 1),
	}
	q.tail = 1 // ring full

	buf := &ZCRXBuffer{
		data:    make([]byte, 64),
		slotLen: 4096,
		offset:  0xABCD000000002000,
		token:   0xABCD000000000000,
		rq:      q,
	}

	if got := (NoopZCRXHandler{}).OnData(buf); got {
		t.Fatal("OnData: got true, want false when release would block")
	}
	if got := buf.released.Load(); got {
		t.Fatal("released: got true after noop release failure, want false")
	}
}

func TestZCRXReceiverStartNormalizesNilHandler(t *testing.T) {
	ur := newTestIoUring(t, func(params *ioUringParams) {
		params.flags = IORING_SETUP_COOP_TASKRUN
	})
	ring := &Uring{ioUring: ur}
	entries := int(ur.params.sqEntries)
	pending := 0
	t.Cleanup(func() {
		cqes := make([]CQEView, entries)
		deadline := time.Now().Add(time.Second)
		backoff := iox.Backoff{}
		for pending > 0 && time.Now().Before(deadline) {
			n, err := ring.Wait(cqes)
			if errors.Is(err, iox.ErrWouldBlock) {
				backoff.Wait()
				continue
			}
			if err != nil {
				t.Fatalf("drain NOPs: %v", err)
			}
			for _, cqe := range cqes[:n] {
				if cqe.Op() != IORING_OP_NOP || cqe.Res != 0 {
					t.Fatalf("drain CQE: op=%d res=%d, want successful NOP", cqe.Op(), cqe.Res)
				}
			}
			pending -= n
		}
		if pending != 0 {
			t.Fatalf("undrained NOPs: %d", pending)
		}
	})
	for i := range entries {
		if err := ur.nop(PackDirect(IORING_OP_NOP, 0, uint16(i), 0)); err != nil {
			t.Fatalf("fill SQ: %v", err)
		}
		pending++
	}
	pool := NewContextPools(1)

	r := &ZCRXReceiver{
		ring: ring,
		pool: pool,
	}

	err := r.Start(42, nil)
	if !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("Start(nil): got %v, want %v", err, iox.ErrWouldBlock)
	}

	if _, ok := r.handler.(NoopZCRXHandler); !ok {
		t.Fatalf("handler type: got %T, want NoopZCRXHandler", r.handler)
	}
	if r.ext != nil {
		t.Fatal("ext: got non-nil, want nil after submit failure cleanup")
	}
	if got := r.userData.Load(); got != 0 {
		t.Fatalf("userData: got %d, want 0", got)
	}
	if got := r.state.Load(); got != zcrxStateIdle {
		t.Fatalf("state: got %d, want %d", got, zcrxStateIdle)
	}
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("expected submit failure to return ExtSQE to pool")
	}
	pool.PutExtended(ext)
}

func TestZCRXReceiverStopUsesAtomicUserData(t *testing.T) {
	prev := zcrxAsyncCancelByUserData
	defer func() { zcrxAsyncCancelByUserData = prev }()

	calls := 0
	var seen uint64
	zcrxAsyncCancelByUserData = func(ring *Uring, _ SQEContext, userData uint64) error {
		calls++
		seen = userData
		return nil
	}

	r := &ZCRXReceiver{}
	r.userData.Store(321)
	r.state.Store(zcrxStateActive)

	if err := r.Stop(); err != nil {
		t.Fatalf("Stop() error = %v, want nil", err)
	}
	if calls != 1 {
		t.Fatalf("cancel calls: got %d, want 1", calls)
	}
	if seen != 321 {
		t.Fatalf("cancel userData: got %d, want 321", seen)
	}
	if got := r.state.Load(); got != zcrxStateStopping {
		t.Fatalf("state: got %d, want %d", got, zcrxStateStopping)
	}
}

func TestZCRXReceiverActiveReportsOnlyActiveState(t *testing.T) {
	r := &ZCRXReceiver{}
	if r.Active() {
		t.Fatal("Active: idle receiver should report false")
	}
	r.state.Store(zcrxStateActive)
	if !r.Active() {
		t.Fatal("Active: active receiver should report true")
	}
	r.state.Store(zcrxStateStopping)
	if r.Active() {
		t.Fatal("Active: stopping receiver should report false")
	}
}

func TestZCRXReceiverCQEHandlerDispatchesAnchoredReceiver(t *testing.T) {
	pool := NewContextPools(4)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}
	h := &zcrxRecordingHandler{}
	r := &ZCRXReceiver{
		pool:    pool,
		handler: h,
		ext:     ext,
	}
	r.state.Store(zcrxStateActive)
	extAnchors(ext).owner = r

	raw := &zcrxCQE32{}
	raw.base.userData = PackExtended(ext).Raw()
	raw.base.flags = IORING_CQE_F_MORE

	zcrxCQEHandler(nil, nil, &raw.base)

	if len(h.data) != 1 {
		t.Fatalf("OnData calls: got %d, want 1", len(h.data))
	}
	if got := h.data[0].Len(); got != 0 {
		t.Fatalf("buffer length: got %d, want 0", got)
	}
	if h.stopped != 0 {
		t.Fatalf("OnStopped calls: got %d, want 0 for nonterminal CQE", h.stopped)
	}
	if !r.Active() {
		t.Fatal("receiver should remain active after nonterminal CQE")
	}
}

func TestZCRXReceiverCQEHandlerIgnoresNonExtendedAndUnownedContexts(t *testing.T) {
	zcrxCQEHandler(nil, nil, &ioUringCqe{})

	pool := NewContextPools(2)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}
	zcrxCQEHandler(nil, nil, &ioUringCqe{
		userData: PackExtended(ext).Raw(),
	})
}

func TestZCRXReceiverDeliverErrorWithoutHandlerRequestsStop(t *testing.T) {
	prev := zcrxAsyncCancelByUserData
	defer func() { zcrxAsyncCancelByUserData = prev }()

	calls := 0
	zcrxAsyncCancelByUserData = func(ring *Uring, _ SQEContext, userData uint64) error {
		calls++
		return nil
	}

	r := &ZCRXReceiver{}
	r.state.Store(zcrxStateActive)
	r.userData.Store(99)

	r.deliverError(errors.New("bad cqe"))

	if calls != 1 {
		t.Fatalf("cancel calls: got %d, want 1", calls)
	}
	if got := r.state.Load(); got != zcrxStateStopping {
		t.Fatalf("state: got %d, want %d", got, zcrxStateStopping)
	}
}

func TestZCRXReceiverHandleCQETerminalSuccessProcessesFinalPayload(t *testing.T) {
	pool := NewContextPools(4)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}
	area := make([]byte, 32)
	copy(area[4:8], []byte{9, 8, 7, 6})
	h := &zcrxRecordingHandler{}
	r := &ZCRXReceiver{
		pool: pool,
		area: zcrxArea{
			ptr:   unsafe.Pointer(unsafe.SliceData(area)),
			size:  len(area),
			token: 0xABCD000000000000,
		},
		handler: h,
		ext:     ext,
	}
	r.state.Store(zcrxStateActive)
	r.userData.Store(456)
	view := CQEView{Res: 4, ctx: PackExtended(ext)}
	raw := &zcrxCQE32{}
	raw.ext.Off = 0xABCD000000000000 | 4

	r.handleCQE(view, &raw.base)

	if len(h.errors) != 0 {
		t.Fatalf("OnError calls: got %d, want 0", len(h.errors))
	}
	if len(h.data) != 1 {
		t.Fatalf("OnData calls: got %d, want 1", len(h.data))
	}
	if got := h.data[0].Bytes(); len(got) != 4 || got[0] != 9 || got[3] != 6 {
		t.Fatalf("decoded data: got %v, want [9 8 7 6]", got)
	}
	if h.stopped != 1 {
		t.Fatalf("OnStopped calls: got %d, want 1", h.stopped)
	}
	if len(h.events) != 2 || h.events[0] != "data" || h.events[1] != "stopped" {
		t.Fatalf("event order: got %v, want [data stopped]", h.events)
	}
	if got := r.userData.Load(); got != 0 {
		t.Fatalf("userData: got %d, want 0", got)
	}
	if r.ext != nil {
		t.Fatal("ext: got non-nil, want nil")
	}
	if got := pool.Extended(); got == nil {
		t.Fatal("expected terminal CQE to return ExtSQE to pool")
	}
}

func TestZCRXReceiverStoppedReportsCloseSafety(t *testing.T) {
	r := &ZCRXReceiver{}
	if !r.Stopped() {
		t.Fatal("Stopped: idle receiver should report true")
	}

	r.state.Store(zcrxStateActive)
	if r.Stopped() {
		t.Fatal("Stopped: active receiver should report false")
	}

	r.state.Store(zcrxStateStopping)
	if r.Stopped() {
		t.Fatal("Stopped: stopping receiver should report false")
	}

	r.state.Store(zcrxStateRetiring)
	if r.Stopped() {
		t.Fatal("Stopped: retiring receiver should report false")
	}

	r.state.Store(zcrxStateStopped)
	if !r.Stopped() {
		t.Fatal("Stopped: completed stop should report true")
	}
}

func TestZCRXReceiverFinishPublishesStoppedAfterOnStopped(t *testing.T) {
	pool := NewContextPools(4)
	ext := pool.Extended()
	if ext == nil {
		t.Fatal("pool exhausted")
	}

	release := make(chan struct{})
	observed := make(chan struct{}, 1)
	r := &ZCRXReceiver{pool: pool, ext: ext}
	h := &zcrxBlockingStoppedHandler{
		onStopped: func() {
			if r.Stopped() {
				t.Error("Stopped returned true before OnStopped completed")
			}
			observed <- struct{}{}
			<-release
		},
	}
	r.handler = h
	r.state.Store(zcrxStateStopping)

	done := make(chan struct{})
	go func() {
		r.finish(ext)
		close(done)
	}()

	<-observed
	if got := r.state.Load(); got != zcrxStateRetiring {
		t.Fatalf("state during OnStopped: got %d, want %d", got, zcrxStateRetiring)
	}
	if r.Stopped() {
		t.Fatal("Stopped returned true while OnStopped was still running")
	}

	close(release)
	<-done

	if got := r.state.Load(); got != zcrxStateStopped {
		t.Fatalf("final state: got %d, want %d", got, zcrxStateStopped)
	}
	if !r.Stopped() {
		t.Fatal("Stopped returned false after finish completed")
	}
	if r.ext != nil {
		t.Fatal("ext: got non-nil, want nil")
	}
	if got := pool.Extended(); got == nil {
		t.Fatal("expected finish to return ExtSQE to pool")
	}
}

func TestZCRXReceiverCloseRequiresStoppedAndClosedRing(t *testing.T) {
	ring := &Uring{ioUring: &ioUring{ringFd: -1}}
	page := os.Getpagesize()
	area := zcrxArea{size: page, ringSize: page}
	if err := area.mapRegions(false); err != nil {
		t.Fatal(err)
	}
	r := &ZCRXReceiver{ring: ring, area: area}
	t.Cleanup(r.area.unmap)

	r.state.Store(zcrxStateStopping)
	if err := r.Close(); !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("Close error: got %v, want %v", err, iox.ErrWouldBlock)
	}

	r.state.Store(zcrxStateStopped)
	if err := r.Close(); !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("Close error before ring stop: got %v, want %v", err, iox.ErrWouldBlock)
	}
	if r.area.ringPtr == nil || r.area.ptr == nil {
		t.Fatal("Close unmapped ZCRX area before ring stop")
	}

	ring.closed.Store(true)
	if err := r.Close(); err != nil {
		t.Fatalf("Close error after ring stop: got %v, want nil", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("second Close error: got %v, want nil", err)
	}
	if r.area.ringPtr != nil {
		t.Fatal("area.ringPtr: got non-nil, want nil")
	}
	if r.area.ptr != nil {
		t.Fatal("area.ptr: got non-nil, want nil")
	}
	if r.area.rq != nil {
		t.Fatal("area.rq: got non-nil, want nil")
	}
	if r.area.ringSize != 0 {
		t.Fatalf("area.ringSize: got %d, want 0", r.area.ringSize)
	}
	if r.area.size != 0 {
		t.Fatalf("area.size: got %d, want 0", r.area.size)
	}
}

func TestZCRXRefillMapping(t *testing.T) {
	page := os.Getpagesize()
	for _, tt := range []struct {
		name    string
		query   QueryZCRX
		entries int
		want    int
	}{
		{"small queue", QueryZCRX{RqHdrSize: 128, RqHdrAlignment: 64, ResultSize: 32}, 4, page},
		{"full page of entries", QueryZCRX{RqHdrSize: 8, RqHdrAlignment: 64, ResultSize: 40}, page / 16, 2 * page},
		{"aligned header", QueryZCRX{RqHdrSize: 8, RqHdrAlignment: uint32(page), ResultSize: 32}, 4, 2 * page},
		{"short query", QueryZCRX{RqHdrSize: 8, RqHdrAlignment: 64, ResultSize: 31}, 4, 2 * page},
		{"no alignment", QueryZCRX{RqHdrSize: 8, ResultSize: 40}, 4, 2 * page},
	} {
		t.Run(tt.name, func(t *testing.T) {
			area := zcrxArea{size: page, ringSize: tt.query.refillSize(tt.entries)}
			if area.ringSize != tt.want {
				t.Fatalf("refill mapping = %d bytes, want %d", area.ringSize, tt.want)
			}
			if err := area.mapRegions(false); err != nil {
				t.Fatal(err)
			}
			defer area.unmap()
			*(*byte)(area.ptr) = 0x5a
			*(*byte)(area.ringPtr) = 0xa5
			if *(*byte)(area.ptr) != 0x5a {
				t.Fatal("refill ring aliases the receive area")
			}
		})
	}
}

func TestZCRXAreaMappingFailure(t *testing.T) {
	// A zero length makes mmap fail without exhausting memory or changing limits.
	page := os.Getpagesize()
	area := zcrxArea{ringSize: page}
	t.Cleanup(area.unmap)
	if err := area.mapRegions(true); err == nil || area.ptr != nil || area.ringPtr != nil {
		t.Fatalf("failed receive mapping: area %+v, error %v", area, err)
	}

	area = zcrxArea{size: page}
	if err := area.mapRegions(false); !errors.Is(err, ErrInvalidParam) {
		t.Fatalf("zero-length refill mapping: got %v, want ErrInvalidParam", err)
	}
	if area != (zcrxArea{}) {
		t.Fatalf("receive mapping retained after refill failure: %+v", area)
	}
}

func newZCRXTestRing(t *testing.T) (*Uring, *QueryZCRX) {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	ur := newTestIoUring(t, func(p *ioUringParams) {
		p.flags = IORING_SETUP_CQE32 | IORING_SETUP_SINGLE_ISSUER | IORING_SETUP_DEFER_TASKRUN | IORING_SETUP_NO_SQARRAY
	})
	ring := &Uring{ioUring: ur}
	query, err := ring.QueryZCRX()
	if err != nil && !errors.Is(err, ErrNotSupported) {
		t.Fatal(err)
	}
	return ring, query
}

func TestZCRXReceiverDeviceFreeRegistration(t *testing.T) {
	var area zcrxArea
	t.Cleanup(area.unmap) // Runs after the ring's cleanup.
	ring, query := newZCRXTestRing(t)
	const zcrxRegNodev = 1 << 1 // ZCRX_REG_NODEV
	const flagsSize = uint32(unsafe.Sizeof(query.RegisterFlags))
	if query == nil || query.ResultSize < flagsSize || query.RegisterFlags&zcrxRegNodev == 0 {
		t.Skip("kernel does not advertise ZCRX_REG_NODEV")
	}

	const entries = 4
	page := os.Getpagesize()
	area = zcrxArea{size: entries * page, ringSize: query.refillSize(entries)}
	if err := area.mapRegions(false); err != nil {
		t.Fatal(err)
	}
	reg := ioUringZCRXIfqReg{
		flags:     zcrxRegNodev,
		rqEntries: entries,
		area:      &ZCRXAreaReg{Addr: uint64(uintptr(area.ptr)), Len: uint64(area.size)},
		region: &RegionDesc{
			UserAddr: uint64(uintptr(area.ringPtr)),
			Size:     uint64(area.ringSize),
			Flags:    IORING_MEM_REGION_TYPE_USER,
		},
	}
	if err := ring.registerZCRXIfq(&reg); errors.Is(err, ErrPermission) {
		t.Skip("ZCRX registration requires CAP_NET_ADMIN")
	} else if err != nil {
		t.Fatal(err)
	}

	r := area.newReceiver(ring, NewContextPools(1), reg.area.RqAreaToken, zcrxIfqRegistrationResult(&reg))
	if r.area.chunkSize != page || r.area.rq.available() != entries {
		t.Fatalf("registered slot size %d, available entries %d", r.area.chunkSize, r.area.rq.available())
	}
	if err := r.Close(); !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("Close before ring stop = %v, want ErrWouldBlock", err)
	}
}

func TestNewZCRXReceiverChunkSizeGate(t *testing.T) {
	ring, query := newZCRXTestRing(t)

	// Linux rejects queue -1 before attaching a device. This distinguishes a
	// registration attempt from an unsupported chunk size on an ordinary host.
	page := os.Getpagesize()
	pool := NewContextPools(1)
	for _, chunk := range []int{0, page} {
		cfg := ZCRXConfig{IfName: "lo", RxQueue: math.MaxUint32, AreaSize: 4 * page, RqEntries: 4, ChunkSize: chunk}
		unsupported := query == nil || query.NrCtrlOpcodes == 0 || (chunk != 0 && query.Features&ZCRX_FEATURE_RX_PAGE_SIZE == 0)
		if unsupported {
			// An unavailable feature must be reported before interface lookup.
			cfg.IfName = "missing/zcrx"
		}
		receiver, err := NewZCRXReceiver(ring, pool, cfg)
		if receiver != nil {
			t.Fatalf("ChunkSize %d: unexpected receiver", chunk)
		}
		if unsupported {
			if !errors.Is(err, ErrNotSupported) {
				t.Fatalf("ChunkSize %d: got %v, want ErrNotSupported", chunk, err)
			}
		} else if !errors.Is(err, ErrInvalidParam) && !errors.Is(err, ErrPermission) {
			t.Fatalf("ChunkSize %d: got %v, want rejected queue or permission denied", chunk, err)
		}
	}
}

func TestNewZCRXReceiverPreservesQueryError(t *testing.T) {
	ring := newRegistrationFailureTestRing()
	ring.ringFd = -2 // Linux permits -1 for ring-independent queries.
	ring.params.flags = IORING_SETUP_CQE32
	_, want := ring.QueryZCRX()
	if want == nil {
		t.Fatal("QueryZCRX succeeded with an invalid ring descriptor")
	}
	receiver, err := NewZCRXReceiver(ring, NewContextPools(1), ZCRXConfig{IfName: "lo"})
	if receiver != nil || !errors.Is(err, want) {
		t.Fatalf("NewZCRXReceiver = (%v, %v), want (nil, %v)", receiver, err, want)
	}
}

// Fill the only SQ slot with the receive, then let the kernel consume it
// after the first cancellation attempt. No cancellation CQE is due yet.
func blockedZCRXStop(t *testing.T, h ZCRXHandler) (*ZCRXReceiver, uint64) {
	t.Helper()
	ring := newWrapperSyntheticSubmitRing(t, 1)
	r := &ZCRXReceiver{ring: ring, pool: NewContextPools(1)}
	if err := r.Start(42, h); err != nil {
		t.Fatal(err)
	}
	receive := ring.sq.sqeAt(0).userData
	if err := r.Stop(); !errors.Is(err, iox.ErrWouldBlock) {
		t.Fatalf("Stop on full SQ = %v, want ErrWouldBlock", err)
	}
	if !r.Active() || r.cancel.pending.Load() || r.pool.ExtendedAvailable() != 0 || ring.sqCount() != 1 {
		t.Fatal("blocked Stop must leave only the receive outstanding")
	}
	*ring.sq.kHead = 1
	return r, receive
}

func TestZCRXReceiverEOFAfterBlockedStop(t *testing.T) {
	h := &zcrxRecordingHandler{}
	r, receive := blockedZCRXStop(t, h)
	eof := zcrxCQE32{base: ioUringCqe{userData: receive}}
	zcrxCQEHandler(r.ring, nil, &eof.base)
	if !r.Stopped() || r.pool.ExtendedAvailable() != 1 || h.stopped != 1 {
		t.Fatal("EOF should retire the receive without a cancellation CQE")
	}
	if len(h.data) != 1 || h.data[0].Len() != 0 {
		t.Fatal("missing EOF buffer")
	}
	if err := h.data[0].Release(); err != nil {
		t.Fatal(err)
	}
}

func TestZCRXReceiverRetainsIdentityUntilCancelCompletion(t *testing.T) {
	for _, originalFirst := range []bool{false, true} {
		name := "cancel_first"
		if originalFirst {
			name = "original_first"
		}
		t.Run(name, func(t *testing.T) {
			h := &zcrxRecordingHandler{}
			r, receive := blockedZCRXStop(t, h)
			if err := r.Stop(); err != nil || r.ring.sqCount() != 1 {
				t.Fatalf("retry Stop: err=%v, queued=%d, want one cancellation", err, r.ring.sqCount())
			}
			cancel := r.ring.sq.sqeAt(0)
			if cancel.opcode != IORING_OP_ASYNC_CANCEL || cancel.addr != receive || cancel.userData == receive {
				t.Fatalf("cancel SQE %+v, want a distinct request targeting %#x", cancel, receive)
			}
			first := ioUringCqe{userData: cancel.userData}
			second := ioUringCqe{userData: receive, res: -int32(ECANCELED)}
			if originalFirst {
				first, second = second, first
			}
			dispatch := func(cqe *ioUringCqe) {
				ext := cqe.Context().ExtSQE()
				CastUserData[Ctx0](ext).Fn(r.ring, &ext.SQE, cqe)
			}
			dispatch(&first)
			if r.Stopped() || r.pool.ExtendedAvailable() != 0 {
				t.Fatal("receiver retired before both completions")
			}
			dispatch(&second)
			if len(h.errors) != 1 || !errors.Is(h.errors[0], ErrCanceled) {
				t.Fatalf("OnError calls: got %v, want [%v]", h.errors, ErrCanceled)
			}
			if !r.Stopped() || r.ext != nil || r.pool.ExtendedAvailable() != 1 || h.stopped != 1 {
				t.Fatal("receiver did not retire exactly once after both completions")
			}
		})
	}
}

func TestZCRXAreaRejectsPartialHugePage(t *testing.T) {
	// One base page is shorter than a huge page, even without a reserved pool.
	page := os.Getpagesize()
	area := zcrxArea{size: page, ringSize: page}
	t.Cleanup(area.unmap)
	err := area.mapRegions(true)
	if errors.Is(err, ErrPermission) || errors.Is(err, ErrNotSupported) || errors.Is(err, ErrNoDevice) {
		t.Skipf("hugetlb memfd unavailable: %v", err)
	}
	if !errors.Is(err, ErrInvalidParam) || area.ptr != nil || area.ringPtr != nil {
		t.Fatalf("partial huge page: area %+v, error %v, want no mappings and ErrInvalidParam", area, err)
	}

	// The sizing failure happens after memfd_create, before either mapping.
	t.Run("memfd closed", func(t *testing.T) {
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Skipf("cannot inspect open descriptors: %v", err)
		}
		for _, fd := range fds {
			target, err := os.Readlink("/proc/self/fd/" + fd.Name())
			if errors.Is(err, os.ErrNotExist) {
				continue // ReadDir closed its own descriptor.
			}
			if err != nil {
				t.Fatal(err)
			}
			if strings.TrimSuffix(target, " (deleted)") == "/memfd:uring-zcrx" {
				t.Fatalf("ZCRX memfd %s still open after rejected area size", fd.Name())
			}
		}
	})
}
