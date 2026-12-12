// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring_test

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"
	"unsafe"

	"code.hybscloud.com/iofd"
	"code.hybscloud.com/iox"
	"code.hybscloud.com/uring"
	"code.hybscloud.com/zcall"
)

func TestSupportsOpcodeCommandTargets(t *testing.T) {
	fd, peer := newTestTCPPair(t)
	if n, err := peer.Write([]byte("probe")); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	var peek [5]byte
	if n, errno := zcall.Recvfrom(uintptr(fd), peek[:], zcall.MSG_PEEK|zcall.MSG_WAITALL, nil, nil); n != 5 || errno != 0 {
		t.Fatal(n, errno)
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()

	for _, wide := range []bool{false, true} {
		t.Run(fmt.Sprintf("SQE128=%t", wide), func(t *testing.T) {
			ring := newTestRing(t, func(o *uring.Options) { o.SQE128 = wide })
			const ordinary, wideOp = uring.IORING_OP_URING_CMD, uring.IORING_OP_URING_CMD128
			supported := ring.SupportsOpcode(wideOp)
			commands := []struct {
				name   string
				op     uint8
				usable bool
				submit func(uring.SQEContext, uint32, []byte, ...uring.OpOptionFunc) error
			}{
				{"ordinary", ordinary, true, ring.UringCmd},
				{"inline", ordinary, wide, ring.UringCmdInline},
				{"wide", wideOp, wide && supported, ring.UringCmd128},
			}
			for _, target := range []struct {
				fd   int32
				want int32
			}{{int32(fd), 5}, {int32(reader.Fd()), -int32(zcall.EOPNOTSUPP)}} {
				ctx := uring.ForFD(target.fd)
				for _, cmd := range commands {
					space := ring.SQAvailable()
					err := cmd.submit(ctx, uring.SOCKET_URING_OP_SIOCINQ, nil)
					if !cmd.usable {
						if !errors.Is(err, uring.ErrNotSupported) || ring.SQAvailable() != space {
							t.Fatalf("%s command consumed space or returned %v", cmd.name, err)
						}
						continue
					}
					if err != nil {
						t.Fatalf("%s command: %v", cmd.name, err)
					}
					cqe := waitForCQEs(t, ring, 1)[0]
					if cqe.Context() != ctx.WithOp(cmd.op) || cqe.Res != target.want || cqe.HasMore() {
						t.Fatalf("%s fd %d: got %+v, want opcode %d result %d", cmd.name, target.fd, cqe, cmd.op, target.want)
					}
					if !ring.SupportsOpcode(ordinary) || ring.SupportsOpcode(wideOp) != supported {
						t.Fatalf("%s command changed the startup probe", cmd.name)
					}
				}
			}
		})
	}
}

func TestImmediateTimeout(t *testing.T) {
	ring := newTestRing(t)
	timer := uring.PackDirect(uring.IORING_OP_TIMEOUT, 0, 1, 0)
	immediate := uring.WithTimeoutFlags(uring.IORING_TIMEOUT_IMMEDIATE_ARG)
	if err := ring.Timeout(timer, time.Millisecond, immediate, uring.WithCount(0)); err != nil {
		t.Fatal(err)
	}
	first := waitForCQEs(t, ring, 1)[0]
	if first.Context() != timer || first.HasMore() {
		t.Fatalf("unexpected timer completion: %+v", first)
	}
	if first.Res == -int32(zcall.EINVAL) {
		// TIMEOUT itself is available even when the immediate flag is rejected.
		if err := ring.Timeout(timer, time.Millisecond, uring.WithCount(0)); err != nil {
			t.Fatal(err)
		}
		requireTerminalResults(t, ring, map[uring.SQEContext]int32{timer: -int32(zcall.ETIME)})
		t.Skip("kernel rejected the immediate argument")
	}
	if first.Res != -int32(zcall.ETIME) {
		t.Fatalf("immediate expiry: %+v", first)
	}
	if err := ring.Timeout(timer, time.Millisecond, immediate, uring.WithTimeoutMultishot(), uring.WithCount(2)); err != nil {
		t.Fatal(err)
	}
	for i, cqe := range waitForCQEs(t, ring, 2) {
		if cqe.Context() != timer || cqe.Res != -int32(zcall.ETIME) || cqe.HasMore() != (i == 0) {
			t.Fatalf("periodic expiry %d: %+v", i, cqe)
		}
	}
	update := uring.PackDirect(uring.IORING_OP_TIMEOUT_REMOVE, 0, 2, 0)
	for _, absolute := range []bool{false, true} {
		if err := ring.Timeout(timer, time.Hour, uring.WithCount(0), uring.WithTimeoutRealTime()); err != nil {
			t.Fatal(err)
		}
		d := time.Millisecond
		if absolute {
			d = time.Duration(time.Now().UnixNano())
		}
		if err := ring.TimeoutUpdate(update, timer.Raw(), d, absolute, immediate); err != nil {
			t.Fatal(err)
		}
		requireTerminalResults(t, ring, map[uring.SQEContext]int32{timer: -int32(zcall.ETIME), update: 0})
	}

	fds, err := newUnixSocketPairForTest()
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestFds(fds)
	recv := uring.PackDirect(uring.IORING_OP_RECV, uring.IOSQE_IO_LINK, 3, int32(fds[0]))
	link := uring.PackDirect(uring.IORING_OP_LINK_TIMEOUT, 0, 4, 0)
	if err := ring.ReceiveFD(recv, fds[0], ring.RegisteredBuffer(0)[:1]); err != nil {
		t.Fatal(err)
	}
	if err := ring.LinkTimeout(link, time.Millisecond, immediate); err != nil {
		t.Fatal(err)
	}
	requireTerminalResults(t, ring, map[uring.SQEContext]int32{recv: -int32(zcall.ECANCELED), link: -int32(zcall.ETIME)})
}

func TestFixedSocketFD(t *testing.T) {
	for _, receive := range []bool{false, true} {
		for index := range 2 {
			t.Run(fmt.Sprintf("recv=%t/buffer=%d", receive, index), func(t *testing.T) {
				fds, err := newUnixSocketPairForTest()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { closeTestFds(fds) })
				ring := newTestRing(t, testTwoRegisteredBuffersOptions, func(o *uring.Options) { o.NotifySucceed = true })
				fd := fds[0]
				ctx := uring.PackDirect(0, 0, 42, 0)
				if index == 1 {
					if err := ring.RegisterFiles([]int32{int32(fd)}); err != nil {
						t.Fatal(err)
					}
					fd = 0
					ctx = ctx.OrFlags(uring.IOSQE_FIXED_FILE)
				}
				other := ring.RegisteredBuffer(1 - index)[:6]
				copy(other, "unused")
				buf := ring.RegisteredBuffer(index)[:6]
				copy(buf, "[....]")
				opts := []uring.OpOptionFunc{uring.WithOffset(1), uring.WithN(4), uring.WithIOPrio(uring.IORING_RECVSEND_POLL_FIRST)}
				want := int32(4)
				if receive {
					if n, errno := writeTestFD(fds[1], []byte("abc")); n != 3 || errno != 0 {
						t.Fatal(n, errno)
					}
					closeTestFD(fds[1])
					fds[1] = iofd.InvalidFD
					want = 3 // EOF after a short receive, even with MSG_WAITALL.
					ctx = ctx.WithOp(uring.IORING_OP_RECV)
					err = ring.ReceiveFixedFD(ctx, fd, index, opts...)
				} else {
					copy(buf[1:], "abcd")
					ctx = ctx.WithOp(uring.IORING_OP_SEND)
					err = ring.SendFixedFD(ctx, fd, index, opts...)
				}
				completion := func(err error) uring.CQEView {
					t.Helper()
					if err != nil {
						t.Fatal(err)
					}
					cqe := waitForCQEs(t, ring, 1)[0]
					if cqe.Context() != ctx.WithFD(fd) || cqe.HasMore() || cqe.IsNotification() {
						t.Fatalf("unexpected completion: %+v", cqe)
					}
					return cqe
				}
				cqe := completion(err)
				rejected := cqe.Res == -int32(zcall.EINVAL)
				if rejected {
					// After the terminal rejection, exercise the same fd and range
					// with ordinary address import before skipping the fixed case.
					if receive {
						cqe = completion(ring.ReceiveFD(ctx, fd, buf, opts...))
					} else {
						cqe = completion(ring.SendFD(ctx, fd, buf, opts...))
					}
				}
				if cqe.Res != want || string(other) != "unused" {
					t.Fatalf("result %d, other buffer %q", cqe.Res, other)
				}
				if receive {
					if string(buf) != "[abc.]" {
						t.Fatalf("received %q", buf)
					}
				} else {
					var data [4]byte
					if n, errno := readTestFD(fds[1], data[:]); n != 4 || errno != 0 || string(data[:]) != "abcd" {
						t.Fatalf("peer read %q, n=%d errno=%d", data, n, errno)
					}
				}
				if rejected {
					t.Skip("kernel rejected fixed-buffer socket I/O, ordinary I/O passed")
				}
			})
		}
	}
}

func TestFixedSocketFDRefusal(t *testing.T) {
	ring := newTestRing(t)
	ctx := uring.ForFD(0)
	space := ring.SQAvailable()
	for _, submit := range []func(uring.SQEContext, iofd.FD, int, ...uring.OpOptionFunc) error{ring.SendFixedFD, ring.ReceiveFixedFD} {
		for _, err := range []error{
			submit(ctx, 0, -1),
			submit(ctx, 0, ring.RegisteredBufferCount()),
			submit(ctx, 0, 0, uring.WithOffset(-1)),
			submit(ctx, 0, 0, uring.WithOffset(1), uring.WithN(len(ring.RegisteredBuffer(0)))),
			submit(ctx, 0, 0, uring.WithN(-1)),
			submit(ctx.OrFlags(uring.IOSQE_BUFFER_SELECT), 0, 0),
			submit(ctx, 0, 0, uring.WithIOPrio(uring.IORING_RECVSEND_BUNDLE)),
		} {
			if !errors.Is(err, uring.ErrInvalidParam) || ring.SQAvailable() != space {
				t.Fatalf("bad range or mode: %v, space %d", err, ring.SQAvailable())
			}
		}
	}
	for range space {
		if err := ring.Nop(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := ring.SendFixedFD(ctx, 0, 0); !iox.IsWouldBlock(err) {
		t.Fatalf("send on full SQ: %v", err)
	}
	if err := ring.ReceiveFixedFD(ctx, 0, 0); !iox.IsWouldBlock(err) {
		t.Fatalf("receive on full SQ: %v", err)
	}
	waitForCQEs(t, ring, space)
}

func TestRegisterBufRingWithMinLeft(t *testing.T) {
	for _, flags := range []uint16{uring.IOU_PBUF_RING_INC, uring.IOU_PBUF_RING_INC | uring.IOU_PBUF_RING_MMAP} {
		for _, minLeft := range []uint32{0, 2, 3} {
			t.Run(fmt.Sprintf("flags=%d/minLeft=%d", flags, minLeft), func(t *testing.T) {
				const gid = 100
				ring := newTestRing(t)
				if _, err := ring.RegisterBufRingWithMinLeft(1, gid, flags&^uring.IOU_PBUF_RING_INC, 1); !errors.Is(err, uring.ErrInvalidParam) {
					t.Fatalf("threshold without incremental mode: %v", err)
				}
				buffers, err := ring.RegisterBufRingWithMinLeft(1, gid, flags, minLeft)
				if minLeft != 0 && errors.Is(err, uring.ErrInvalidParam) {
					if _, err := ring.RegisterBufRingWithFlags(1, gid, flags); err != nil {
						t.Fatalf("reuse group after rejection: %v", err)
					}
					t.Skip("kernel rejected nonzero min_left")
				}
				if err != nil {
					t.Fatal(err)
				}
				fds, err := newUnixSocketPairForTest()
				if err != nil {
					t.Fatal(err)
				}
				defer closeTestFds(fds)
				backing := make([]byte, 8)
				receiver := uring.NewIncrementalReceiver(ring, uring.NewContextPools(1), gid, len(backing), backing, 1)
				released := true
				last := "gh"
				if minLeft > 2 {
					last = "ghijklmn" // Fill the newly published buffer from the start.
				}
				for i, payload := range []string{"abcdef", last} {
					if released {
						if err := buffers.Add(backing, 0, 0); err != nil {
							t.Fatal(err)
						}
						if err := buffers.Advance(1); err != nil {
							t.Fatal(err)
						}
					}
					if n, errno := writeTestFD(fds[1], []byte(payload)); n != len(payload) || errno != 0 {
						t.Fatal(n, errno)
					}
					h := new(testIncHandler)
					if err := receiver.Recv(fds[0], h); err != nil {
						t.Fatal(err)
					}
					cqe := waitForCQEs(t, ring, 1)[0]
					wantMore := i == 0 && minLeft <= 2
					if !cqe.HasBuffer() || cqe.HasMore() || cqe.HasBufferMore() != wantMore {
						t.Fatalf("payload %q: result %d flags %#x", payload, cqe.Res, cqe.Flags)
					}
					if !receiver.HandleCQE(cqe) || string(h.received) != payload || h.lastHasMore.Load() != wantMore {
						t.Fatalf("got %q, want %q with bufferMore=%t", h.received, payload, wantMore)
					}
					released = !wantMore
				}
			})
		}
	}
}

func TestQueryRingLayouts(t *testing.T) {
	ring := newTestRing(t)

	// A 16-byte result can be an SCQ record or a prefix of the ZCRX record.
	// Compare the fields with a direct query for the intended selector.
	query := func(op uint32, dst unsafe.Pointer, size uintptr) uint32 {
		t.Helper()
		var pin runtime.Pinner
		pin.Pin(dst)
		defer pin.Unpin()
		hdr := uring.QueryHdr{QueryOp: op, QueryData: uint64(uintptr(dst)), Size: uint32(size)}
		if _, errno := zcall.IoUringRegister(uintptr(ring.RingFD()), uring.IORING_REGISTER_QUERY, unsafe.Pointer(&hdr), 0); errno != 0 {
			t.Fatalf("query %d: errno %d", op, errno)
		}
		if hdr.Result == -int32(zcall.EOPNOTSUPP) && hdr.Size == 0 {
			return 0
		}
		if hdr.Result != 0 || hdr.Size != uint32(size) {
			t.Fatalf("query %d: result %d, size %d, want 0 and %d", op, hdr.Result, hdr.Size, size)
		}
		return hdr.Size
	}

	var scq uring.QuerySCQ
	scq.ResultSize = query(uring.IO_URING_QUERY_SCQ, unsafe.Pointer(&scq), unsafe.Offsetof(scq.ResultSize))
	if got, err := ring.QuerySCQ(); scq.ResultSize == 0 {
		if got != nil || !errors.Is(err, uring.ErrNotSupported) {
			t.Errorf("QuerySCQ: got %+v, %v, want nil, ErrNotSupported", got, err)
		}
	} else if err != nil || got == nil || *got != scq {
		t.Errorf("QuerySCQ: got %+v, %v, want %+v", got, err, scq)
	}

	var zcrx uring.QueryZCRX
	zcrx.ResultSize = query(uring.IO_URING_QUERY_ZCRX, unsafe.Pointer(&zcrx), unsafe.Offsetof(zcrx.ResultSize))
	if got, err := ring.QueryZCRX(); zcrx.ResultSize == 0 {
		if got != nil || !errors.Is(err, uring.ErrNotSupported) {
			t.Errorf("QueryZCRX: got %+v, %v, want nil, ErrNotSupported", got, err)
		}
	} else if err != nil || got == nil || *got != zcrx {
		t.Errorf("QueryZCRX: got %+v, %v, want %+v", got, err, zcrx)
	}
	t.Logf("kernel query sizes: SCQ=%d ZCRX=%d", scq.ResultSize, zcrx.ResultSize)
}
