package imaging

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"os/exec"
	"testing"

	"golang.org/x/image/webp"
)

func originalJPEGFixture(t testing.TB, w, h int) []byte {
	t.Helper()
	src := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	for i := range src.Y {
		src.Y[i] = uint8(i%w/9 + i/w/6)
	}
	for i := range src.Cb {
		src.Cb[i] = uint8(85 + i%src.CStride/20)
		src.Cr[i] = 145
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestOriginalJPEGScanPrivacy(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	original := originalJPEGFixture(t, 48, 32)
	prefix := original[:len(original)-2]
	var meta []byte
	for _, marker := range []byte{0xe1, 0xec, 0xed, 0xfe} {
		meta = append(meta, 0xff, marker, 0, 6, 'X', 0xff, 0xd9, 'Y')
	}
	raw := bytes.Join([][]byte{prefix, meta, {0xff, 0xd9}, []byte("private tail")}, nil)
	out, err := ProcessImage(raw, ProcessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Data, original) {
		t.Error("post-scan metadata or trailer retained, or JPEG bytes changed")
	}

	// Exercise framing without requiring the synthetic second scan to decode.
	scan := original[bytes.Index(original, []byte{0xff, 0xda}):]
	stuffed := []byte{0xff, 0, 0xd9, 0xff, 0xff, 0xd0, 0xff, 0}
	two := bytes.Join([][]byte{prefix, stuffed, meta, scan}, nil)
	if got, ok := stripJPEGMetadataLossless(two); !ok || !bytes.Equal(got, bytes.Join([][]byte{prefix, stuffed, scan}, nil)) {
		t.Error("scan boundary not cleaned losslessly")
	}
	if _, ok := stripJPEGMetadataLossless(two[:len(two)-1]); ok {
		t.Error("accepted truncated second scan")
	}
}

func TestOriginalJPEGThumbnail(t *testing.T) {
	// Keep the thumbnail codec deterministic regardless of installed tools.
	t.Setenv("PATH", t.TempDir())
	original := originalJPEGFixture(t, 880, 440)
	// Insert an APP1 segment. The compressed image data must survive unchanged.
	raw := append([]byte{0xff, 0xd8, 0xff, 0xe1, 0, 8, 'X', 'M', 'P', 'x', 'y', 'z'}, original[2:]...)
	blocked := errors.New("inspection rejected image")
	if out, err := ProcessImageContext(context.Background(), raw, ProcessOptions{}, func(image.Image) error { return blocked }); out != nil || !errors.Is(err, blocked) {
		t.Fatalf("inspection bypass: %v", err)
	}
	out, err := ProcessImage(raw, ProcessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Data, original) || out.MimeType != "image/jpeg" || out.Width != 880 || out.Height != 440 {
		t.Fatal("original JPEG changed or retained APP1")
	}
	thumb, err := jpeg.Decode(bytes.NewReader(out.ThumbWebP))
	if err != nil || thumb.Bounds() != image.Rect(0, 0, 440, 220) {
		t.Fatalf("invalid thumbnail: %v", err)
	}
	// Compare against the existing full-canvas path, including chroma.
	decoded, err := jpeg.Decode(bytes.NewReader(original))
	if err != nil {
		t.Fatal(err)
	}
	canvas, err := prepareCanvas(decoded, "jpeg", 1, ProcessOptions{})
	if err != nil || canvas != decoded {
		t.Fatalf("expected reuse of decoded JPEG: %v", err)
	}
	// Direct YCbCr scaling retains higher precision than the old 8-bit
	// conversion. Compare before lossy encoding, then check the output bytes.
	got := resizeMax(canvas, 440)
	ref := resizeMax(toNRGBA(decoded), 440)
	var maxDelta int
	for i, v := range ref.Pix {
		delta := int(v) - int(got.Pix[i])
		maxDelta = max(maxDelta, delta, -delta)
	}
	t.Logf("max channel delta: %d/255", maxDelta)
	if maxDelta > 2 {
		t.Fatal("thumbnail color drift")
	}
	want, err := encodeWebP(context.Background(), got, 78)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.ThumbWebP, want) {
		t.Fatal("unexpected thumbnail encoding")
	}
}

func TestOriginalJPEGPortraitWebP(t *testing.T) {
	if _, err := exec.LookPath("cwebp"); err != nil {
		t.Skip("cwebp not installed")
	}
	raw := originalJPEGFixture(t, 241, 482)
	out, err := ProcessImage(raw, ProcessOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(out.Data, raw) || out.Width != 241 || out.Height != 482 {
		t.Fatal("portrait original changed")
	}
	thumb, err := webp.Decode(bytes.NewReader(out.ThumbWebP))
	if err != nil {
		t.Fatal(err)
	}
	if got := thumb.Bounds(); got != image.Rect(0, 0, 220, 440) {
		t.Fatalf("portrait thumbnail bounds: %v", got)
	}
}

func TestOriginalJPEGSubsampling(t *testing.T) {
	for _, tc := range []struct {
		ratio image.YCbCrSubsampleRatio
		reuse bool
	}{
		{image.YCbCrSubsampleRatio420, true},
		{image.YCbCrSubsampleRatio422, true},
		{image.YCbCrSubsampleRatio444, true},
		{image.YCbCrSubsampleRatio440, true},
		{image.YCbCrSubsampleRatio411, false},
		{image.YCbCrSubsampleRatio410, false},
	} {
		t.Run(tc.ratio.String(), func(t *testing.T) {
			src := image.NewYCbCr(image.Rect(0, 0, 97, 151), tc.ratio)
			for i := range src.Y {
				src.Y[i] = byte(80 + i%src.YStride)
			}
			for i := range src.Cb {
				src.Cb[i] = byte(90 + i%src.CStride/2)
				src.Cr[i] = byte(100 + i/src.CStride/2)
			}
			canvas, err := prepareCanvas(src, "jpeg", 1, ProcessOptions{})
			if err != nil || (canvas == src) != tc.reuse {
				t.Fatalf("unexpected canvas: %T, %v", canvas, err)
			}
			got, want := resizeMax(canvas, 75), resizeMax(toNRGBA(src), 75)
			for i, v := range want.Pix {
				if d := int(got.Pix[i]) - int(v); d < -2 || d > 2 {
					t.Fatalf("channel %d: got %d, want %d ±2", i, got.Pix[i], v)
				}
			}
		})
	}
}

func TestOriginalJPEGCanvasGuards(t *testing.T) {
	src := image.NewYCbCr(image.Rect(0, 0, 480, 240), image.YCbCrSubsampleRatio420)
	for _, tc := range []struct {
		format string
		orient int
		opts   ProcessOptions
	}{
		{"jpeg", 6, ProcessOptions{}},
		{"jpeg", 1, ProcessOptions{ConvertToWebP: true}},
		{"webp", 1, ProcessOptions{}},
	} {
		got, err := prepareCanvas(src, tc.format, tc.orient, tc.opts)
		if _, ok := got.(*image.NRGBA); err != nil || !ok {
			t.Fatalf("unexpected canvas for %+v: %T %v", tc, got, err)
		}
		if tc.orient == 6 && got.Bounds() != image.Rect(0, 0, 240, 480) {
			t.Fatal("rotation lost")
		}
	}
	wm := WatermarkSpec{Enabled: true, Type: "image", ImagePath: t.TempDir() + "/missing.png"}
	if _, err := prepareCanvas(src, "jpeg", 1, ProcessOptions{Watermark: wm}); err == nil {
		t.Fatal("watermark bypassed")
	}
}

func BenchmarkOriginalJPEG8MP(b *testing.B) {
	raw := originalJPEGFixture(b, 4000, 2000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := ProcessImage(raw, ProcessOptions{})
		if err != nil {
			b.Fatal(err)
		}
		if !bytes.Equal(out.Data, raw) || len(out.ThumbWebP) == 0 {
			b.Fatal("invalid output")
		}
	}
}
