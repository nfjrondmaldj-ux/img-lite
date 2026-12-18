package imaging

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"testing"
)

// Split a neutral gray 8x8 block into one DC scan and disjoint AC bands.
// Keep the encoder's standard luminance tables and component selector.
func testProgressiveJPEG(t *testing.T, scans int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	raw := b.Bytes()
	sof := bytes.Index(raw, []byte{0xff, 0xc0})
	sos := bytes.Index(raw, []byte{0xff, 0xda})
	if sof < 0 || sos < 0 || scans < 2 || scans > 64 {
		t.Fatal("unexpected JPEG fixture")
	}
	raw[sof+1] = 0xc2
	out := raw[:sos:sos]
	for i := 0; i < scans; i++ {
		end, data := byte(i), byte(0xaf) // AC end-of-band (1010 + padding)
		if i == 0 {
			data = 0x3f // DC delta zero (00 + padding)
		} else if i == scans-1 {
			end = 63
		}
		out = append(out, raw[sos:sos+7]...)
		out = append(out, byte(i), end, 0, data)
	}
	return append(out, 0xff, 0xd9)
}

func TestPreflightJPEGScanLimit(t *testing.T) {
	for _, n := range []int{10, 32, 33} {
		raw := testProgressiveJPEG(t, n)
		if _, err := jpeg.Decode(bytes.NewReader(raw)); err != nil {
			t.Fatalf("%d-scan fixture: %v", n, err)
		}
		_, _, err := preflight(raw, DefaultLimits())
		if n <= 32 && err != nil || n > 32 && !errors.Is(err, ErrImageLimit) {
			t.Fatalf("%d scans: %v", n, err)
		}
	}
}

func TestPreflightJPEGWork(t *testing.T) {
	raw := testProgressiveJPEG(t, 2)
	limits := DefaultLimits()
	limits.MaxJPEGWork = 2 * 8 * 8
	if _, _, err := preflight(raw, limits); err != nil {
		t.Fatalf("exactly at work limit: %v", err)
	}
	limits.MaxJPEGWork--
	if _, _, err := preflight(raw, limits); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("one pixel over cumulative limit: %v", err)
	}
}

func TestPreflightJPEGMarkers(t *testing.T) {
	raw := testProgressiveJPEG(t, 2)
	// Ignore marker-like data in APP1, byte stuffing and restart markers
	// within entropy data, and marker fill bytes before the second SOS.
	second := bytes.LastIndex(raw, []byte{0xff, 0xda})
	data := bytes.Join([][]byte{raw[:2], {0xff, 0xe1, 0, 6, 0xff, 0xda, 0xff, 0xd9},
		raw[2:second], {0xff, 0, 0xda, 0xff, 0xd0, 0xff}, raw[second:]}, nil)
	limits := DefaultLimits()
	limits.MaxJPEGScans = 2
	if _, _, err := preflight(data, limits); err != nil {
		t.Fatalf("false scan count: %v", err)
	}
	limits.MaxJPEGScans--
	if _, _, err := preflight(data, limits); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("missed second scan: %v", err)
	}
}

func TestPreflightJPEGFraming(t *testing.T) {
	raw := testProgressiveJPEG(t, 2)
	beforeEOI := raw[: len(raw)-2 : len(raw)-2]
	for _, suffix := range []string{"", "\xff", "\xff\xfe\x00\x01\xff\xd9", "\xff\xda\x00\x08\xff\xd9"} {
		if _, _, err := preflight(append(beforeEOI, suffix...), DefaultLimits()); !errors.Is(err, ErrImageFormat) {
			t.Errorf("invalid final segment %x: got %v", suffix, err)
		}
	}
}
