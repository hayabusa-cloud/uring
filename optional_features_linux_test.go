// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring_test

import (
	"errors"
	"fmt"
	"os"
	"testing"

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
