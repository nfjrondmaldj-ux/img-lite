package imaging

import (
	"context"
	"encoding/binary"
	"errors"
	"image"
	"math"
	"testing"
)

func TestGIFUploadLimits(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxSide, limits.MaxPixels, limits.MaxMemory = 8192, 32_000_000, 1024<<20
	// Raising the static limits alone must not change animation limits.
	if got := limits.forGIF().MaxMemory; got != 320<<20 {
		t.Fatalf("GIF memory cap: %d", got)
	}
	for _, tc := range []struct {
		name         string
		w, h, frames int
		want         error
	}{
		{"exact", 4000, 2000, 3, nil},
		{"width", 4097, 1, 1, ErrImageLimit},
		{"height", 1, 4097, 1, ErrImageLimit},
		{"pixels", 4000, 2001, 1, ErrImageLimit},
		{"work", 4000, 2000, 4, ErrImageLimit},
		{"frames", 1, 1, 101, ErrImageLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Sparse 1x1 frames: only the logical canvas is large.
			raw := testGIF(t, tc.frames, 1, 1)
			binary.LittleEndian.PutUint16(raw[6:], uint16(tc.w))
			binary.LittleEndian.PutUint16(raw[8:], uint16(tc.h))
			if err := ValidateUpload(raw, limits); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestUploadLimits(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	wide := testPNG(t, 4097, 1)
	jpeg := testProgressiveJPEG(t, 3)
	expanded := DefaultLimits()
	expanded.MaxSide = 4097
	small := DefaultLimits()
	small.MaxPixels = 64
	small.MaxJPEGWork = 3*64 - 1
	lowMemory := DefaultLimits()
	lowMemory.MaxMemory = 16<<20 + 3*uint64(len(jpeg)) + 32*64 - 1
	for _, tc := range []struct {
		name   string
		raw    []byte
		limits Limits
		want   error
	}{
		{"zero defaults", jpeg, Limits{}, nil},
		{"default side", wide, Limits{}, ErrImageLimit},
		{"expanded side", wide, expanded, nil},
		{"small pixels", testPNG(t, 13, 5), small, ErrImageLimit},
		{"small scan budget", jpeg, small, ErrImageLimit},
		{"small memory", jpeg, lowMemory, ErrImageLimit},
		{"unknown format", []byte("not an image"), expanded, ErrImageFormat},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateUpload(tc.raw, tc.limits); !errors.Is(err, tc.want) {
				t.Errorf("validate: got %v, want %v", err, tc.want)
			}
			inspected := false
			out, err := ProcessImageContext(context.Background(), tc.raw, ProcessOptions{Limits: tc.limits}, func(image.Image) error {
				inspected = true
				return nil
			})
			if !errors.Is(err, tc.want) || inspected != (tc.want == nil) || (out != nil) != inspected {
				t.Fatalf("process: got %v, inspected=%v, want %v", err, inspected, tc.want)
			}
		})
	}
	if _, err := DecodeWatermark(testPNG(t, 1025, 1)); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("watermark side limit: %v", err)
	}
}

func TestGeometryArithmeticBoundaries(t *testing.T) {
	limits := DefaultLimits()
	limits.MaxSide, limits.MaxPixels, limits.MaxMemory = math.MaxInt, math.MaxUint64, math.MaxUint64
	if math.MaxInt == math.MaxInt32 {
		t.Skip("overflow cases require 64-bit int")
	}
	side := uint64(1) << 32
	for _, tc := range []struct{ w, h, size int }{
		{int(side), int(side), 0},           // pixel count wraps to zero
		{1 << 30, 1 << 29, 0},               // 32 bytes/pixel wraps to zero
		{1, 1, int(limits.MaxMemory/3) + 1}, // input accounting wraps
	} {
		if err := inspectGeometry(tc.w, tc.h, tc.size, limits); !errors.Is(err, ErrImageLimit) {
			t.Errorf("%+v: got %v, want resource limit", tc, err)
		}
	}
}
