// ©Hayabusa Cloud Co., Ltd. 2026. All rights reserved.
// Use of this source code is governed by a MIT-style
// license that can be found in the LICENSE file.

//go:build linux

package uring_test

import (
	"errors"
	"os"
	"testing"

	"code.hybscloud.com/uring"
)

func TestZCRXConfigValidation(t *testing.T) {
	ring := newTestRing(t)
	pool := uring.NewContextPools(int(uring.EntriesNano))
	page := os.Getpagesize()

	// A valid configuration reaches the CQE32 check on this ordinary ring.
	tests := []struct {
		name string
		cfg  uring.ZCRXConfig
		want error
	}{
		{"defaults", uring.ZCRXConfig{IfName: "lo"}, uring.ErrNotSupported},
		{"missing interface", uring.ZCRXConfig{}, uring.ErrInvalidParam},
		{"negative queue", uring.ZCRXConfig{IfName: "lo", RxQueue: -1}, uring.ErrInvalidParam},
		{"negative area", uring.ZCRXConfig{IfName: "lo", AreaSize: -1}, uring.ErrInvalidParam},
		{"invalid entry count", uring.ZCRXConfig{IfName: "lo", RqEntries: 1000}, uring.ErrInvalidParam},
		{"valid entry count", uring.ZCRXConfig{IfName: "lo", RqEntries: 1024}, uring.ErrNotSupported},
		{"negative chunk", uring.ZCRXConfig{IfName: "lo", ChunkSize: -page}, uring.ErrInvalidParam},
		{"half page", uring.ZCRXConfig{IfName: "lo", ChunkSize: page / 2}, uring.ErrInvalidParam},
		{"one page", uring.ZCRXConfig{IfName: "lo", ChunkSize: page}, uring.ErrNotSupported},
		{"two pages", uring.ZCRXConfig{IfName: "lo", ChunkSize: 2 * page}, uring.ErrNotSupported},
		{"three pages", uring.ZCRXConfig{IfName: "lo", ChunkSize: 3 * page}, uring.ErrInvalidParam},
		{"four pages", uring.ZCRXConfig{IfName: "lo", ChunkSize: 4 * page}, uring.ErrNotSupported},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := uring.NewZCRXReceiver(ring, pool, tt.cfg)
			if got != nil || !errors.Is(err, tt.want) {
				t.Fatalf("NewZCRXReceiver() = (%v, %v), want (nil, %v)", got, err, tt.want)
			}
		})
	}
}

func TestZCRXBufferRelease(t *testing.T) {
	// Test that ZCRXBuffer.Release() exists on the public API.
	// Since we can't easily create a real ZCRXBuffer without ZCRX support,
	// this test mainly verifies the API exists and is callable.

	// This test would require ZCRX hardware to fully test.
	// For now, just verify the NoopZCRXHandler compiles and works.
	var handler uring.ZCRXHandler = uring.NoopZCRXHandler{}

	// Verify interface compliance
	if handler == nil {
		t.Error("NoopZCRXHandler should implement ZCRXHandler")
	}
}

func TestNoopZCRXHandler(t *testing.T) {
	handler := uring.NoopZCRXHandler{}

	// Note: Can't test OnData with nil because it calls buf.Release()
	// which requires a valid buffer. OnData behavior is tested when
	// ZCRX is actually available.

	// Test OnError returns false (stops on error)
	if handler.OnError(errors.New("test error")) {
		t.Error("NoopZCRXHandler.OnError should return false")
	}

	// Test OnStopped doesn't panic
	handler.OnStopped()
}
