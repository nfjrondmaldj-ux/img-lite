package imaging

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"image"
	"testing"
)

func TestGIFExpanded(t *testing.T) {
	l := DefaultLimits()
	l.MaxGIFFrames = 300
	l.MaxGIFWork = 100_000_000
	for _, x := range []struct {
		n, w int
		ok   bool
	}{{300, 1, true}, {301, 1, false}, {200, 500, true}, {200, 501, false}} {
		raw := testGIF(t, x.n, 1, 1)
		binary.LittleEndian.PutUint16(raw[6:], uint16(x.w))
		binary.LittleEndian.PutUint16(raw[8:], 1000)
		if err := ValidateUpload(raw, l); (x.ok && err != nil) || (!x.ok && !errors.Is(err, ErrImageLimit)) {
			t.Errorf("%v: %v", x, err)
		}
	}
	raw := testGIF(t, 300, 8, 8)
	calls := 0
	result, err := ProcessImageContext(context.Background(), raw, ProcessOptions{Limits: l}, func(i image.Image) error { calls++; return nil })
	if err != nil || calls != 1 || !result.IsAnimated || !bytes.Equal(result.Data, raw) || len(result.ThumbWebP) == 0 {
		t.Fatalf("animation: %v, inspections %d", err, calls)
	}
	// Preserve the length and terminator, invalidate LZW in the last frame only.
	raw[len(raw)-4] = 255
	if err := ValidateUpload(raw, l); err != nil {
		t.Fatal(err)
	}
	_, err = ProcessImageContext(context.Background(), raw, ProcessOptions{Limits: l}, nil)
	if !errors.Is(err, ErrImageFormat) {
		t.Fatal("bad last frame accepted", err)
	}
}
