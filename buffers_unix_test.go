// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build unix

package uring_test

import (
	"os"
	"testing"
	"unsafe"

	"code.hybscloud.com/iobuf"
	"code.hybscloud.com/uring"
)

func TestAlignedMemBlock(t *testing.T) {
	page := uintptr(os.Getpagesize())
	// A single allocation can land on a system page boundary by chance.
	for range 4 {
		block := uring.AlignedMemBlock()
		if got, want := len(block), int(iobuf.PageSize); got != want {
			t.Fatalf("block length = %d, want %d", got, want)
		}
		addr := uintptr(unsafe.Pointer(unsafe.SliceData(block)))
		if addr%page != 0 || addr%iobuf.PageSize != 0 {
			t.Fatalf("block address %#x, system page size %d, iobuf page size %d", addr, page, iobuf.PageSize)
		}
	}
}
