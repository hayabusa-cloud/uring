// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build unix

package uring

import (
	"os"

	"code.hybscloud.com/iobuf"
)

// AlignedMemBlock returns iobuf.PageSize bytes aligned to the larger of
// iobuf.PageSize and the system page size.
func AlignedMemBlock() []byte {
	size := iobuf.PageSize
	return iobuf.AlignedMem(int(size), max(size, uintptr(os.Getpagesize())))
}
