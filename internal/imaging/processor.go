package imaging

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
	"golang.org/x/image/webp"
)

type WatermarkSpec struct {
	Enabled   bool
	Type      string // "text" or "image"
	Text      string
	ImagePath string
	Position  string // "bottom-right", "bottom-left", "top-right", "top-left", "center"
	Opacity   int    // 10..100
	Size      int    // font px or logo width %
	ColorHex  string // "#ffffff"
}

type ProcessOptions struct {
	ConvertToWebP bool
	Quality       int
	Watermark     WatermarkSpec
	Limits        Limits // The zero value selects DefaultLimits().
}

type ProcessedResult struct {
	Data       []byte
	ThumbWebP  []byte
	MimeType   string
	Extension  string
	Width      int
	Height     int
	MD5        string
	SHA1       string
	IsAnimated bool
}

var (
	fontOnce   sync.Once
	cachedFont *opentype.Font
)

func loadWatermarkFont() *opentype.Font {
	fontOnce.Do(func() {
		candidates := []string{
			"/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/truetype/noto/NotoSansCJK-Regular.ttc",
			"/usr/share/fonts/opentype/noto/NotoSansCJKsc-Regular.otf",
			"/usr/share/fonts/truetype/wqy/wqy-zenhei.ttc",
			"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf",
		}
		for _, p := range candidates {
			raw, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			if strings.HasSuffix(strings.ToLower(p), ".ttc") {
				if col, err := opentype.ParseCollection(raw); err == nil && col.NumFonts() > 0 {
					if f, err := col.Font(0); err == nil {
						cachedFont = f
						return
					}
				}
			} else {
				if f, err := opentype.Parse(raw); err == nil {
					cachedFont = f
					return
				}
			}
		}
		if f, err := opentype.Parse(goregular.TTF); err == nil {
			cachedFont = f
		}
	})
	return cachedFont
}

func detectFormat(raw []byte) string {
	if len(raw) >= 3 && raw[0] == 0xFF && raw[1] == 0xD8 && raw[2] == 0xFF {
		return "jpeg"
	}
	if len(raw) >= 8 && bytes.Equal(raw[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		return "png"
	}
	if len(raw) >= 6 && (bytes.Equal(raw[:6], []byte("GIF87a")) || bytes.Equal(raw[:6], []byte("GIF89a"))) {
		return "gif"
	}
	if len(raw) >= 12 && bytes.Equal(raw[:4], []byte("RIFF")) && bytes.Equal(raw[8:12], []byte("WEBP")) {
		return "webp"
	}
	return ""
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// readJPEGExifOrientation inspects JPEG APP1 Exif IFD0 tag 0x0112 (Orientation 1..8).
func readJPEGExifOrientation(raw []byte) int {
	if len(raw) < 12 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return 1
	}
	pos := 2
	for pos+4 <= len(raw) {
		if raw[pos] != 0xFF {
			break
		}
		marker := raw[pos+1]
		if marker == 0xDA || marker == 0xD9 { // SOS or EOI
			break
		}
		if marker == 0xFF {
			pos++
			continue
		}
		segLen := int(binary.BigEndian.Uint16(raw[pos+2 : pos+4]))
		if segLen < 2 || pos+2+segLen > len(raw) {
			break
		}
		if marker == 0xE1 && segLen >= 14 {
			seg := raw[pos+4 : pos+2+segLen]
			if len(seg) >= 14 && bytes.Equal(seg[:6], []byte("Exif\x00\x00")) {
				tiff := seg[6:]
				var bo binary.ByteOrder
				if bytes.Equal(tiff[:2], []byte("II")) {
					bo = binary.LittleEndian
				} else if bytes.Equal(tiff[:2], []byte("MM")) {
					bo = binary.BigEndian
				}
				if bo != nil && bo.Uint16(tiff[2:4]) == 0x002A {
					ifdOff := int(bo.Uint32(tiff[4:8]))
					if ifdOff >= 8 && ifdOff+2 <= len(tiff) {
						numEntries := int(bo.Uint16(tiff[ifdOff : ifdOff+2]))
						base := ifdOff + 2
						for i := 0; i < numEntries && base+12 <= len(tiff); i++ {
							tag := bo.Uint16(tiff[base : base+2])
							if tag == 0x0112 {
								val := int(bo.Uint16(tiff[base+8 : base+10]))
								if val >= 1 && val <= 8 {
									return val
								}
								return 1
							}
							base += 12
						}
					}
				}
			}
		}
		pos += 2 + segLen
	}
	return 1
}

func toNRGBA(src image.Image) *image.NRGBA {
	if dst, ok := src.(*image.NRGBA); ok {
		return dst
	}
	b := src.Bounds()
	dst := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	return dst
}

func applyOrientation(src image.Image, orient int) *image.NRGBA {
	img := toNRGBA(src)
	w := img.Bounds().Dx()
	h := img.Bounds().Dy()
	switch orient {
	case 2: // Flip Horizontal
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(w-1-x, y, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 3: // Rotate 180
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(w-1-x, h-1-y, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 4: // Flip Vertical
		dst := image.NewNRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(x, h-1-y, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 5: // Transpose
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(y, x, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 6: // Rotate 90 CW
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(h-1-y, x, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 7: // Transverse
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(h-1-y, w-1-x, img.NRGBAAt(x, y))
			}
		}
		return dst
	case 8: // Rotate 270 CW
		dst := image.NewNRGBA(image.Rect(0, 0, h, w))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				dst.SetNRGBA(y, w-1-x, img.NRGBAAt(x, y))
			}
		}
		return dst
	default:
		return img
	}
}

func parseHexColor(hexStr string, alpha uint8) color.NRGBA {
	hexStr = strings.TrimPrefix(strings.TrimSpace(hexStr), "#")
	if len(hexStr) == 6 {
		if b, err := hex.DecodeString(hexStr); err == nil {
			return color.NRGBA{R: b[0], G: b[1], B: b[2], A: alpha}
		}
	}
	return color.NRGBA{R: 255, G: 255, B: 255, A: alpha}
}

func calcPosition(canvasW, canvasH, boxW, boxH, pad int, pos string) (int, int) {
	switch pos {
	case "top-left":
		return pad, pad
	case "top-center":
		return (canvasW - boxW) / 2, pad
	case "top-right":
		return canvasW - boxW - pad, pad
	case "center-left":
		return pad, (canvasH - boxH) / 2
	case "center":
		return (canvasW - boxW) / 2, (canvasH - boxH) / 2
	case "center-right":
		return canvasW - boxW - pad, (canvasH - boxH) / 2
	case "bottom-left":
		return pad, canvasH - boxH - pad
	case "bottom-center":
		return (canvasW - boxW) / 2, canvasH - boxH - pad
	default: // bottom-right
		return canvasW - boxW - pad, canvasH - boxH - pad
	}
}

const MaxWatermarkBytes = 8 << 20

func DecodeWatermark(raw []byte) (image.Image, error) {
	if len(raw) > MaxWatermarkBytes {
		return nil, fmt.Errorf("%w：水印文件不得超过 8 MiB", ErrImageLimit)
	}
	if detectFormat(raw) != "png" {
		return nil, fmt.Errorf("%w：水印必须是 PNG", ErrImageFormat)
	}
	limits := DefaultLimits()
	limits.MaxSide, limits.MaxPixels = 1024, 1024*1024
	if _, _, err := preflight(raw, limits); err != nil {
		return nil, err
	}
	logo, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("%w：PNG 水印损坏", ErrImageFormat)
	}
	return logo, nil
}

func loadWatermarkImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w：无法读取 PNG 水印，请重新上传", ErrImageFormat)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, MaxWatermarkBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w：无法读取 PNG 水印", ErrImageFormat)
	}
	return DecodeWatermark(raw)
}

func applyWatermark(canvas *image.NRGBA, wm WatermarkSpec) error {
	if !wm.Enabled {
		return nil
	}
	w := canvas.Bounds().Dx()
	h := canvas.Bounds().Dy()
	if w < 180 || h < 100 {
		return nil
	}
	opacity := wm.Opacity
	if opacity <= 0 || opacity > 100 {
		opacity = 65
	}
	alpha := uint8(math.Round(float64(opacity) / 100.0 * 255.0))
	pad := maxInt(16, minInt(w, h)/35)

	if wm.Type == "image" {
		logo, err := loadWatermarkImage(wm.ImagePath)
		if err != nil {
			return err
		}
		pct := wm.Size
		if pct < 3 || pct > 80 {
			pct = 15
		}
		b := logo.Bounds()
		targetW := maxInt(32, w*pct/100)
		targetH := maxInt(1, b.Dy()*targetW/b.Dx())
		if maxH := h - 2*pad; targetH > maxH {
			targetW, targetH = maxInt(1, b.Dx()*maxH/b.Dy()), maxH
		}
		scaled := image.NewNRGBA(image.Rect(0, 0, targetW, targetH))
		xdraw.ApproxBiLinear.Scale(scaled, scaled.Bounds(), logo, b, xdraw.Src, nil)
		ox, oy := calcPosition(w, h, targetW, targetH, pad, wm.Position)
		mask := image.NewUniform(color.Alpha{A: alpha})
		draw.DrawMask(canvas, image.Rect(ox, oy, ox+targetW, oy+targetH), scaled, image.Point{}, mask, image.Point{}, draw.Over)
		return nil
	}

	txt := strings.TrimSpace(wm.Text)
	if txt == "" {
		return nil
	}
	fnt := loadWatermarkFont()
	if fnt == nil {
		return nil
	}
	fontPx := float64(wm.Size)
	if fontPx < 10 || fontPx > 200 {
		fontPx = 24
	}
	// Scale subtly with high-res images so 24px doesn't look microscopic on 4K photos
	if w > 1600 {
		fontPx = fontPx * float64(w) / 1400.0
	}
	face, err := opentype.NewFace(fnt, &opentype.FaceOptions{
		Size:    fontPx,
		DPI:     72,
		Hinting: font.HintingFull,
	})
	if err != nil {
		return nil
	}
	defer face.Close()

	adv := font.MeasureString(face, txt).Ceil()
	asc := face.Metrics().Ascent.Ceil()
	desc := face.Metrics().Descent.Ceil()
	boxH := asc + desc
	ox, oy := calcPosition(w, h, adv, boxH, pad, wm.Position)
	if ox < 4 {
		ox = 4
	}
	if oy < 4 {
		oy = 4
	}

	fg := parseHexColor(wm.ColorHex, alpha)
	shadowAlpha := uint8(float64(alpha) * 0.65)
	shadow := color.NRGBA{R: 0, G: 0, B: 0, A: shadowAlpha}

	baselineY := oy + asc
	// Drop shadow for crisp visibility on light screenshots
	dShadow := &font.Drawer{
		Dst:  canvas,
		Src:  image.NewUniform(shadow),
		Face: face,
		Dot:  fixed.P(ox+1, baselineY+1),
	}
	dShadow.DrawString(txt)

	dMain := &font.Drawer{
		Dst:  canvas,
		Src:  image.NewUniform(fg),
		Face: face,
		Dot:  fixed.P(ox, baselineY),
	}
	dMain.DrawString(txt)
	return nil
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// For unmodified JPEGs the only pixel output is a thumbnail. Scale directly
// from the decoder's planes when x/image has a fast path for the layout.
func prepareCanvas(src image.Image, format string, orient int, opts ProcessOptions) (image.Image, error) {
	if y, ok := src.(*image.YCbCr); ok && format == "jpeg" && orient == 1 && !opts.Watermark.Enabled && !opts.ConvertToWebP {
		switch y.SubsampleRatio {
		case image.YCbCrSubsampleRatio420, image.YCbCrSubsampleRatio422,
			image.YCbCrSubsampleRatio444, image.YCbCrSubsampleRatio440:
			return y, nil
		}
	}
	canvas := applyOrientation(src, orient)
	if err := applyWatermark(canvas, opts.Watermark); err != nil {
		return nil, err
	}
	return canvas, nil
}

func resizeMax(src image.Image, maxDim int) *image.NRGBA {
	w := src.Bounds().Dx()
	h := src.Bounds().Dy()
	if w <= maxDim && h <= maxDim {
		return toNRGBA(src)
	}
	var nw, nh int
	if w >= h {
		nw = maxDim
		nh = maxInt(1, h*maxDim/w)
	} else {
		nh = maxDim
		nw = maxInt(1, w*maxDim/h)
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), xdraw.Src, nil)
	return dst
}

func encodeWebP(ctx context.Context, img *image.NRGBA, quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = 85
	}
	cwebpPath, err := exec.LookPath("cwebp")
	if err != nil {
		// Fallback if cwebp binary is absent in local dev environment: encode high-quality JPEG
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
			return nil, err
		}
		return buf.Bytes(), nil
	}

	tmpDir, err := os.MkdirTemp("", "imglite_*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	inFile := filepath.Join(tmpDir, "in.png")
	outFile := filepath.Join(tmpDir, "out.webp")

	f, err := os.Create(inFile)
	if err != nil {
		return nil, err
	}
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	err = enc.Encode(f, img)
	closeErr := f.Close()
	if err != nil {
		return nil, err
	}
	if closeErr != nil {
		return nil, closeErr
	}

	deadline, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(deadline, cwebpPath, "-quiet", "-q", fmt.Sprintf("%d", quality), "-metadata", "none", inFile, "-o", outFile)
	err = cmd.Run()
	if deadline.Err() != nil {
		return nil, fmt.Errorf("WebP 转码超时或已取消：%w", deadline.Err())
	}
	if err != nil {
		return nil, fmt.Errorf("WebP 转码失败：%w", err)
	}
	data, err := os.ReadFile(outFile)
	if err != nil {
		return nil, fmt.Errorf("WebP 转码未生成输出")
	}
	return data, nil
}

func hashes(b []byte) (string, string) {
	m := md5.Sum(b)
	s := sha1.Sum(b)
	return hex.EncodeToString(m[:]), hex.EncodeToString(s[:])
}

// stripJPEGMetadataLossless removes APP1 (EXIF/GPS/XMP), APP12, APP13 (IPTC/Photoshop),
// and COM (comment) segments directly at the binary marker level without touching DCT scan pixels.
func stripJPEGMetadataLossless(raw []byte) ([]byte, bool) {
	if len(raw) < 4 || raw[0] != 0xFF || raw[1] != 0xD8 {
		return nil, false
	}
	out := make([]byte, 0, len(raw))
	keep := 0 // Start of the next unchanged span, including entropy-coded bytes.
	inScan, seenFrame, seenScan := false, false, false
	for pos := 2; pos < len(raw); {
		if inScan {
			i := bytes.IndexByte(raw[pos:], 0xff)
			if i < 0 {
				return nil, false
			}
			pos += i
		}
		if raw[pos] != 0xff {
			return nil, false
		}
		for pos < len(raw) && raw[pos] == 0xff {
			pos++
		}
		if pos == len(raw) {
			return nil, false
		}
		marker := raw[pos]
		pos++
		if inScan && (marker == 0 || marker >= 0xd0 && marker <= 0xd7) {
			continue // Stuffed byte or restart; preserve the entire span.
		}
		inScan = false
		if marker == 0xd9 && seenScan {
			return append(out, raw[keep:pos]...), true
		}
		if len(raw)-pos < 2 {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(raw[pos:]))
		if n < 2 || n > len(raw)-pos {
			return nil, false
		}
		switch marker {
		case 0xc0, 0xc1, 0xc2:
			if seenFrame {
				return nil, false
			}
			seenFrame = true
		case 0xda:
			if !seenFrame || n < 8 || n > 14 || n != 6+2*int(raw[pos+2]) {
				return nil, false
			}
			inScan, seenScan = true, true
		case 0xe1, 0xec, 0xed, 0xfe:
			out = append(out, raw[keep:pos-2]...)
			keep = pos + n
		case 0xc4, 0xdb, 0xdd:
		default:
			if marker < 0xe0 || marker > 0xef {
				return nil, false
			}
		}
		pos += n
	}
	return nil, false
}

// stripPNGMetadataLossless removes eXIf, tEXt, zTXt, iTXt, and tIME chunks without re-encoding IDAT pixels.
func stripPNGMetadataLossless(raw []byte) ([]byte, bool) {
	sig := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
	if len(raw) < 8 || !bytes.Equal(raw[:8], sig) {
		return nil, false
	}
	var out bytes.Buffer
	out.Grow(len(raw))
	out.Write(sig)

	pos := 8
	for pos+12 <= len(raw) {
		chunkLen := int(binary.BigEndian.Uint32(raw[pos : pos+4]))
		if chunkLen < 0 || pos+12+chunkLen > len(raw) {
			return nil, false
		}
		chunkType := string(raw[pos+4 : pos+8])
		totalChunk := 12 + chunkLen
		switch chunkType {
		case "eXIf", "tEXt", "zTXt", "iTXt", "tIME":
			// Strip privacy metadata chunks
		default:
			out.Write(raw[pos : pos+totalChunk])
		}
		pos += totalChunk
		if chunkType == "IEND" {
			return out.Bytes(), true
		}
	}
	return nil, false
}

// stripWebPMetadataLossless removes RIFF EXIF and XMP chunks from static WebP without re-encoding VP8/VP8L.
func stripWebPMetadataLossless(raw []byte) ([]byte, bool) {
	if len(raw) < 12 || !bytes.Equal(raw[:4], []byte("RIFF")) || !bytes.Equal(raw[8:12], []byte("WEBP")) {
		return nil, false
	}
	var chunks bytes.Buffer
	chunks.WriteString("WEBP")
	pos := 12
	for pos+8 <= len(raw) {
		fourCC := string(raw[pos : pos+4])
		cLen := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		padded := cLen + (cLen & 1)
		if cLen < 0 || pos+8+padded > len(raw) {
			return nil, false
		}
		if fourCC != "EXIF" && fourCC != "XMP " {
			chunks.Write(raw[pos : pos+8+padded])
		}
		pos += 8 + padded
	}
	var out bytes.Buffer
	out.WriteString("RIFF")
	var sizeBuf [4]byte
	binary.LittleEndian.PutUint32(sizeBuf[:], uint32(chunks.Len()))
	out.Write(sizeBuf[:])
	out.Write(chunks.Bytes())
	return out.Bytes(), true
}

func ProcessImage(raw []byte, opts ProcessOptions) (*ProcessedResult, error) {
	return ProcessImageContext(context.Background(), raw, opts, nil)
}

// ProcessImageContext runs preflight before decoding. Inspect receives only
// the already-decoded image (first frame for GIF), before transformations.
func ProcessImageContext(ctx context.Context, raw []byte, opts ProcessOptions, inspect func(image.Image) error) (*ProcessedResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	format, cfg, preflightErr := preflight(raw, opts.Limits)
	if preflightErr != nil {
		return nil, preflightErr
	}
	if opts.Quality <= 0 || opts.Quality > 100 {
		opts.Quality = 85
	}

	var decoded image.Image
	var err error
	orient := 1
	if format == "gif" {
		limits := opts.Limits
		if limits == (Limits{}) {
			limits = DefaultLimits()
		}
		// Reuse the global header and each frame's own extensions/local palette.
		// gif.Decode stops after one image. Never keep a slice of decoded frames.
		frames := 0
		err = walkGIF(raw, cfg, limits.forGIF(), func(header, frame []byte) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			img, e := gif.Decode(io.MultiReader(bytes.NewReader(header), bytes.NewReader(frame)))
			if e != nil {
				return fmt.Errorf("%w：GIF 解码失败", ErrImageFormat)
			}
			if frames == 0 {
				decoded = img
			}
			frames++
			return nil
		})
		if err != nil {
			return nil, err
		}
		if frames > 1 {
			if inspect != nil {
				if err := inspect(decoded); err != nil {
					return nil, err
				}
			}
			firstFrame := toNRGBA(decoded)
			thumbImg := resizeMax(firstFrame, 440)
			thumbBytes, err := encodeWebP(ctx, thumbImg, 78)
			if err != nil {
				return nil, err
			}
			m5, s1 := hashes(raw)
			return &ProcessedResult{
				Data:       raw,
				ThumbWebP:  thumbBytes,
				MimeType:   "image/gif",
				Extension:  "gif",
				Width:      cfg.Width,
				Height:     cfg.Height,
				MD5:        m5,
				SHA1:       s1,
				IsAnimated: true,
			}, nil
		}
	}

	// Decode static image + EXIF orientation auto-rotation.
	switch format {
	case "jpeg":
		orient = readJPEGExifOrientation(raw)
		decoded, err = jpeg.Decode(bytes.NewReader(raw))
	case "png":
		decoded, err = png.Decode(bytes.NewReader(raw))
	case "webp":
		decoded, err = webp.Decode(bytes.NewReader(raw))
	}
	if err != nil {
		return nil, fmt.Errorf("%w：%s 解码失败", ErrImageFormat, format)
	}
	if inspect != nil {
		if err := inspect(decoded); err != nil {
			return nil, err
		}
	}

	canvas, err := prepareCanvas(decoded, format, orient, opts)
	if err != nil {
		return nil, err
	}

	w := canvas.Bounds().Dx()
	h := canvas.Bounds().Dy()

	// 4. Generate 440px fast thumbnail
	thumbCanvas := resizeMax(canvas, 440)
	thumbBytes, err := encodeWebP(ctx, thumbCanvas, 78)
	if err != nil {
		return nil, err
	}

	// 5. Encode final output
	var outBytes []byte
	var outMime, outExt string

	hasCwebp, _ := exec.LookPath("cwebp")
	if opts.ConvertToWebP && hasCwebp != "" {
		outBytes, err = encodeWebP(ctx, toNRGBA(canvas), opts.Quality)
		if err != nil {
			return nil, err
		}
		outMime = "image/webp"
		outExt = "webp"
	} else if !opts.ConvertToWebP && !opts.Watermark.Enabled && orient == 1 {
		// True 100% Lossless Original Path with byte-level EXIF/GPS/XMP privacy stripping!
		switch format {
		case "jpeg":
			if clean, ok := stripJPEGMetadataLossless(raw); ok {
				outBytes = clean
				outMime = "image/jpeg"
				outExt = "jpg"
			}
		case "png":
			if clean, ok := stripPNGMetadataLossless(raw); ok {
				outBytes = clean
				outMime = "image/png"
				outExt = "png"
			}
		case "webp":
			if clean, ok := stripWebPMetadataLossless(raw); ok {
				outBytes = clean
				outMime = "image/webp"
				outExt = "webp"
			}
		case "gif":
			outBytes = raw
			outMime = "image/gif"
			outExt = "gif"
		}
		if len(outBytes) == 0 {
			var buf bytes.Buffer
			if format == "png" {
				err = png.Encode(&buf, canvas)
				outMime, outExt = "image/png", "png"
			} else {
				err = jpeg.Encode(&buf, toNRGBA(canvas), &jpeg.Options{Quality: 96})
				outMime, outExt = "image/jpeg", "jpg"
			}
			if err != nil {
				return nil, err
			}
			outBytes = buf.Bytes()
		}
	} else {
		// Re-encode when watermark was drawn onto pixels or JPEG needed EXIF orientation auto-rotation
		var buf bytes.Buffer
		switch format {
		case "png":
			err = png.Encode(&buf, canvas)
			outMime = "image/png"
			outExt = "png"
		case "webp":
			if hasCwebp != "" {
				outBytes, err = encodeWebP(ctx, toNRGBA(canvas), maxInt(opts.Quality, 95))
				outMime, outExt = "image/webp", "webp"
			} else {
				err = png.Encode(&buf, canvas)
				outMime, outExt = "image/png", "png"
			}
		case "gif":
			err = gif.Encode(&buf, canvas, nil)
			outMime = "image/gif"
			outExt = "gif"
		default: // jpeg
			q := opts.Quality
			if !opts.ConvertToWebP && q < 95 {
				q = 95
			}
			err = jpeg.Encode(&buf, canvas, &jpeg.Options{Quality: q})
			outMime = "image/jpeg"
			outExt = "jpg"
		}
		if err != nil {
			return nil, err
		}
		if len(outBytes) == 0 {
			outBytes = buf.Bytes()
		}
	}

	m5, s1 := hashes(outBytes)
	return &ProcessedResult{
		Data:       outBytes,
		ThumbWebP:  thumbBytes,
		MimeType:   outMime,
		Extension:  outExt,
		Width:      w,
		Height:     h,
		MD5:        m5,
		SHA1:       s1,
		IsAnimated: false,
	}, nil
}
