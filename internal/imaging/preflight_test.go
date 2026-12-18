package imaging

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestProcessImageDimensionLimit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := ProcessImage(testPNG(t, 4096, 1), ProcessOptions{}); err != nil {
		t.Fatalf("exactly at maximum width: %v", err)
	}
	if _, err := ProcessImage(testPNG(t, 4097, 1), ProcessOptions{}); err == nil || !strings.Contains(err.Error(), "图片超过资源上限") {
		t.Fatalf("width one unit over maximum: got %v, want resource limit", err)
	}
}

func testGIF(t *testing.T, frames, w, h int) []byte {
	t.Helper()
	p := color.Palette{color.Black, color.White}
	g := &gif.GIF{Config: image.Config{ColorModel: p, Width: w, Height: h}}
	for range frames {
		g.Image = append(g.Image, image.NewPaletted(image.Rect(0, 0, w, h), p))
		g.Delay = append(g.Delay, 1)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestProcessImageGIFFrameLimit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	raw := testGIF(t, 100, 2, 2)
	got, err := ProcessImage(raw, ProcessOptions{ConvertToWebP: true})
	if err != nil || !got.IsAnimated || !bytes.Equal(raw, got.Data) {
		t.Fatalf("accepted animation must preserve GIF bytes: %v", err)
	}
	if _, err := ProcessImage(testGIF(t, 101, 2, 2), ProcessOptions{}); err == nil || !strings.Contains(err.Error(), "图片超过资源上限") {
		t.Fatalf("one frame over maximum: got %v, want resource limit", err)
	}
}

func TestProcessImageRejectsNonPNGWatermark(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 10, 10)), nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "watermark.png")
	if err := os.WriteFile(path, b.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	raw := testPNG(t, 200, 112)
	opts := ProcessOptions{Watermark: WatermarkSpec{Enabled: true, Type: "image", ImagePath: path}}
	if _, err := ProcessImage(raw, opts); !errors.Is(err, ErrImageFormat) {
		t.Fatalf("non-PNG watermark must not be decoded or silently skipped: %v", err)
	}
	if err := os.WriteFile(path, testPNG(t, 10, 10), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessImage(raw, opts); err != nil {
		t.Fatalf("valid PNG watermark: %v", err)
	}
}

func TestPreflightSmallPixelAndMemoryBoundaries(t *testing.T) {
	raw := testPNG(t, 4, 3)
	limits := DefaultLimits()
	limits.MaxSide = 4
	limits.MaxPixels = 12
	limits.MaxMemory = 16<<20 + 3*uint64(len(raw)) + 32*12
	if _, _, err := preflight(raw, limits); err != nil {
		t.Fatalf("exactly at dimensions, pixel and memory ceilings: %v", err)
	}
	smaller := limits
	smaller.MaxMemory--
	if _, _, err := preflight(raw, smaller); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("one byte over estimate ceiling: %v", err)
	}
	smaller = limits
	smaller.MaxPixels--
	if _, _, err := preflight(raw, smaller); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("one pixel over ceiling: %v", err)
	}
	if _, _, err := preflight(raw[:len(raw)-1], limits); !errors.Is(err, ErrImageFormat) {
		t.Fatalf("missing last PNG byte: %v", err)
	}
}

func TestPreflightSmallGIFWorkBoundary(t *testing.T) {
	raw := testGIF(t, 3, 4, 3)
	limits := DefaultLimits()
	limits.MaxSide, limits.MaxPixels, limits.MaxGIFFrames, limits.MaxGIFWork = 4, 12, 3, 36
	if _, _, err := preflight(raw, limits); err != nil {
		t.Fatalf("GIF at cumulative canvas cap: %v", err)
	}
	limits.MaxGIFWork--
	if _, _, err := preflight(raw, limits); !errors.Is(err, ErrImageLimit) {
		t.Fatalf("GIF one canvas pixel over cumulative cap: %v", err)
	}
	limits.MaxGIFWork++
	if _, _, err := preflight(raw[:len(raw)-1], limits); !errors.Is(err, ErrImageFormat) {
		t.Fatalf("missing GIF trailer: %v", err)
	}
}

func TestPreflightGIFExtensions(t *testing.T) {
	raw := testGIF(t, 1, 2, 2)
	// Insert after the logical screen descriptor and global color table.
	pos := 13 + 3*(2<<(raw[10]&7))
	for _, tt := range []struct {
		name string
		ext  string
		ok   bool
	}{
		{"comment", "\x21\xfe\x02hi\x00", true},
		{"plain text", "\x21\x01\x0c" + strings.Repeat("\x00", 12) + "\x01a\x00", true},
		{"Adobe application", "\x21\xff\x0a0123456789\x00", true},
		{"short text header", "\x21\x01\x01x\x00", false},
		{"empty application header", "\x21\xff\x00", false},
		{"short control", "\x21\xf9\x01x\x00", false},
		{"extra control block", "\x21\xf9\x04\x00\x00\x00\x00\x01x\x00", false},
		{"unknown", "\x21\x77\x00", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			data := bytes.Join([][]byte{raw[:pos], []byte(tt.ext), raw[pos:]}, nil)
			_, _, err := preflight(data, DefaultLimits())
			if !tt.ok {
				if !errors.Is(err, ErrImageFormat) {
					t.Fatalf("want format error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if g, err := gif.DecodeAll(bytes.NewReader(data)); err != nil || len(g.Image) != 1 {
				t.Fatalf("expected one decodable frame: %v", err)
			}
		})
	}
}

func TestProcessNormalFormats(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	var j bytes.Buffer
	if err := jpeg.Encode(&j, image.NewRGBA(image.Rect(0, 0, 24, 24)), nil); err != nil {
		t.Fatal(err)
	}
	// 24×24 synthetic solid color with alpha, generated using cwebp.
	w, err := base64.StdEncoding.DecodeString("UklGRmoAAABXRUJQVlA4WAoAAAAQAAAAFwAAFwAAQUxQSAoAAAABB9DuiAhERP8DVlA4IDoAAAAwAwCdASoYABgAPpFCnEolo6KhqAgAsBIJZQDIEoAAQFBQAP7paR/+CC2o9MOPD+IXexlim/wAAAAA")
	if err != nil {
		t.Fatal(err)
	}
	for mime, raw := range map[string][]byte{
		"image/jpeg": j.Bytes(), "image/png": testPNG(t, 24, 24), "image/gif": testGIF(t, 1, 24, 24), "image/webp": w,
	} {
		got, err := ProcessImage(raw, ProcessOptions{})
		if err != nil || got.MimeType != mime || got.Width != 24 || got.Height != 24 || len(got.ThumbWebP) == 0 {
			t.Fatalf("%s did not round-trip: %v", mime, err)
		}
	}
}
