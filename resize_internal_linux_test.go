// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring

import (
	"runtime"
	"testing"
	"time"
	"unsafe"

	"code.hybscloud.com/iox"
	"code.hybscloud.com/zcall"
)

func TestResizeRingsIndirectArray(t *testing.T) {
	for _, width := range []struct {
		name string
		flag uint32
	}{{"CQE16", 0}, {"CQE32", IORING_SETUP_CQE32}} {
		t.Run(width.name, func(t *testing.T) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ring, err := newIoUring(8, func(p *ioUringParams) {
				p.flags = IORING_SETUP_SINGLE_ISSUER | IORING_SETUP_DEFER_TASKRUN | width.flag
			})
			if err != nil {
				t.Fatal(err)
			}
			defer ring.stop()
			for _, size := range []struct{ sq, cq uint32 }{{1, 1}, {1, 2}, {2, 2}, {8, 32}} {
				layout := ioUringParams{flags: IORING_SETUP_CQSIZE | width.flag, cqEntries: size.cq}
				fd, err := ioUringSetup(size.sq, &layout)
				if err != nil {
					t.Fatal(err)
				}
				zcall.Close(uintptr(fd))
				if err := ring.resizeRings(size.sq, size.cq); err != nil {
					t.Fatal(err)
				}
				if got := ring.params.sqOff.array; got != layout.sqOff.array {
					t.Fatalf("resize to %d/%d: SQ array offset %d, setup returned %d", size.sq, size.cq, got, layout.sqOff.array)
				}
				ctx := PackDirect(IORING_OP_NOP, 0, 0, int32(size.sq+size.cq))
				if err := ring.nop(ctx); err != nil {
					t.Fatal(err)
				}
				var cqes [1]CQEView
				if err := ring.enter(); err != nil {
					t.Fatal(err)
				}
				if n, err := ring.waitBatch(cqes[:]); err != nil || n != 1 || cqes[0].Context() != ctx || cqes[0].Res != 0 {
					t.Fatalf("resize to %d/%d: first completion count %d, CQE %+v, error %v", size.sq, size.cq, n, cqes[0], err)
				}
			}
		})
	}
}

// Inspect the actual mapped ABI on a real ring. Invalid-FD command completion
// permits checking all 80 command bytes without requiring a particular device.
func TestResizeRingsPendingStorage(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	ring, err := New(testMinimalBufferOptions, func(o *Options) {
		o.MultiIssuers = false
		o.NotifySucceed = true
		o.SQE128 = true
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := ring.Start(); err != nil {
		t.Fatal(err)
	}
	defer ring.Stop()
	ind, ext := ring.IndirectSQE(), ring.ExtSQE()
	defer ring.PutIndirectSQE(ind)
	defer ring.PutExtSQE(ext)
	ext.UserData[0] = 0xa5
	timer := PackIndirect(ind)
	update := PackExtended(ext)
	command := PackDirect(IORING_OP_URING_CMD, 0, 0, -1)
	if err := ring.Timeout(timer, time.Hour, WithCount(0)); err != nil {
		t.Fatal(err)
	}
	if err := ring.TimeoutUpdate(update, timer.Raw(), time.Millisecond, false); err != nil {
		t.Fatal(err)
	}
	var payload [80]byte
	for i := range payload {
		payload[i] = byte(i + 1)
	}
	if err := ring.UringCmdInline(command, 17, payload[:]); err != nil {
		t.Fatal(err)
	}
	wantCommand := *ring.sq.sqe128At(2)
	sendMsg, recvMsg := &Msghdr{}, &Msghdr{}
	send := PackDirect(IORING_OP_SENDMSG, 0, 0, -1)
	recv := PackDirect(IORING_OP_RECVMSG, 0, 0, -1)
	if err := ring.SendMsgHeader(send, -1, sendMsg); err != nil {
		t.Fatal(err)
	}
	fd := &mockPollFd{fd: -1}
	if err := ring.RecvMsg(recv, fd, recvMsg); err != nil {
		t.Fatal(err)
	}
	for _, size := range []uint32{64, 32, 128} {
		if err := ring.ResizeRings(size, size*2); err != nil {
			t.Fatal(err)
		}
		if got := *ring.sq.sqe128At(2); got != wantCommand {
			t.Errorf("resize to %d changed the 128-byte command SQE", size)
		}
		timerAddr := uint64(uintptr(unsafe.Pointer(&ring.submit.keepAlive[0].timespec)))
		updateAddr := uint64(uintptr(unsafe.Pointer(&ring.submit.keepAlive[1].timespec)))
		if ring.sq.sqeAt(0).addr != timerAddr || ind.addr != timerAddr {
			t.Errorf("resize to %d: timeout SQE or Indirect snapshot lost staged timespec", size)
		}
		if ring.sq.sqeAt(1).off != updateAddr || ext.SQE.off != updateAddr {
			t.Errorf("resize to %d: update SQE or Extended snapshot lost staged timespec", size)
		}
		if ext.UserData[0] != 0xa5 {
			t.Error("resize changed Extended user data")
		}
		for i, msg := range []*Msghdr{sendMsg, recvMsg} {
			keep := &ring.submit.keepAlive[3+i]
			if !keep.active || keep.message != msg || keep.ext != nil || ring.sq.sqeAt(uint32(3+i)).addr != uint64(uintptr(unsafe.Pointer(msg))) {
				t.Errorf("resize to %d lost message root or address in slot %d", size, 3+i)
			}
		}
		runtime.GC()
	}
	want := map[uint64]int32{
		timer.Raw():   -int32(zcall.ETIME),
		update.Raw():  0,
		command.Raw(): -int32(zcall.EBADF),
		send.Raw():    -int32(zcall.EBADF),
		recv.Raw():    -int32(zcall.EBADF),
	}
	var cqes [5]CQEView
	var backoff iox.Backoff
	deadline := time.Now().Add(3 * time.Second)
	for remaining := len(want); remaining > 0 && time.Now().Before(deadline); {
		n, err := ring.Wait(cqes[:])
		if err != nil && err != iox.ErrWouldBlock {
			t.Fatal(err)
		}
		if n == 0 {
			backoff.Wait()
			continue
		}
		backoff.Reset()
		for _, cqe := range cqes[:n] {
			remaining--
			id := cqe.Context().Raw()
			res, ok := want[id]
			if !ok || cqe.Res != res {
				t.Errorf("completion %#x: result %d, expected %v", id, cqe.Res, want)
			}
			delete(want, id)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing completions: %v", want)
	}
}

func TestResizeRingsPendingImmediateTimeouts(t *testing.T) {
	// Keep the ring disabled. Relocation must preserve the encoded values
	// even on kernels that cannot execute immediate timers.
	ring, err := New(testMinimalBufferOptions, func(o *Options) { o.MultiIssuers = false })
	if err != nil {
		t.Fatal(err)
	}
	defer ring.Stop()
	ind, ext := ring.IndirectSQE(), ring.ExtSQE()
	defer ring.PutIndirectSQE(ind)
	defer ring.PutExtSQE(ext)

	// Give each duration the same bits as the slot's original timespec address.
	duration := func(i int) time.Duration {
		return time.Duration(uintptr(unsafe.Pointer(&ring.submit.keepAlive[i].timespec)))
	}
	timer, update, link := duration(0), duration(1), duration(3)
	immediate := WithTimeoutFlags(IORING_TIMEOUT_IMMEDIATE_ARG)
	ctx := PackIndirect(ind)
	if err := ring.Timeout(ctx, timer, immediate, WithCount(0)); err != nil {
		t.Fatal(err)
	}
	if err := ring.TimeoutUpdate(PackExtended(ext), ctx.Raw(), update, false, immediate); err != nil {
		t.Fatal(err)
	}
	if err := ring.Nop(PackDirect(IORING_OP_NOP, IOSQE_IO_LINK, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := ring.LinkTimeout(ForFD(0), link, immediate); err != nil {
		t.Fatal(err)
	}
	if err := ring.ResizeRings(2*uint32(ring.Features.SQEntries), 0); err != nil {
		t.Fatal(err)
	}
	if ring.sq.sqeAt(0).addr != uint64(timer) || ind.addr != uint64(timer) {
		t.Error("resize changed immediate timeout")
	}
	if ring.sq.sqeAt(1).off != uint64(update) || ext.SQE.off != uint64(update) {
		t.Error("resize changed immediate timeout update")
	}
	if ring.sq.sqeAt(3).addr != uint64(link) {
		t.Error("resize changed immediate linked timeout")
	}
}
