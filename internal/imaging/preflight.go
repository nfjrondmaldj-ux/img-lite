package imaging

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
)

var (
	ErrImageLimit  = errors.New("图片超过资源上限")
	ErrImageFormat = errors.New("图片格式错误或不支持")
)

// Limits bound one decode job. The estimate is deliberately conservative;
// it is an admission bound, not an operating-system memory guarantee.
type Limits struct {
	MaxSide      int
	MaxPixels    uint64
	MaxMemory    uint64
	MaxGIFFrames int
	MaxGIFWork   uint64
	MaxJPEGScans int
	MaxJPEGWork  uint64
}

func DefaultLimits() Limits {
	return Limits{
		MaxSide: 4096, MaxPixels: 8_000_000, MaxMemory: 320 << 20,
		MaxGIFFrames: 100, MaxGIFWork: 24_000_000,
		// Allow twelve full-size scans (common progressive JPEGs use ten).
		MaxJPEGScans: 32, MaxJPEGWork: 96_000_000,
	}
}

func inspectGeometry(w, h, rawBytes int, limits Limits) error {
	if w <= 0 || h <= 0 {
		return ErrImageFormat
	}
	if w > limits.MaxSide || h > limits.MaxSide {
		return fmt.Errorf("%w：宽、高各不得超过 %d 像素", ErrImageLimit, limits.MaxSide)
	}
	if uint64(w) > limits.MaxPixels/uint64(h) {
		return fmt.Errorf("%w：总像素不得超过 %d", ErrImageLimit, limits.MaxPixels)
	}
	// Allow for decoded pixels, orientation, resize scratch and encoding;
	// account for retained input and transient encoded byte slices separately.
	const fixed = 16 << 20
	if limits.MaxMemory < fixed || uint64(rawBytes) > (limits.MaxMemory-fixed)/3 ||
		uint64(w)*uint64(h) > (limits.MaxMemory-fixed-3*uint64(rawBytes))/32 {
		return fmt.Errorf("%w：预计解码内存过高", ErrImageLimit)
	}
	return nil
}

const (
	GIFFrameCeiling = 300
	GIFWorkCeiling  = 100_000_000
)

// GIF has independent animation limits. Keep the legacy canvas and memory caps.
func (l Limits) forGIF() Limits {
	d := DefaultLimits()
	l.MaxSide = min(l.MaxSide, d.MaxSide)
	l.MaxPixels = min(l.MaxPixels, d.MaxPixels)
	l.MaxMemory = min(l.MaxMemory, d.MaxMemory)
	l.MaxGIFFrames = min(l.MaxGIFFrames, GIFFrameCeiling)
	l.MaxGIFWork = min(l.MaxGIFWork, GIFWorkCeiling)
	return l
}

// ValidateUpload checks the format and resource budgets without decoding pixels.
// A zero Limits value selects DefaultLimits().
func ValidateUpload(raw []byte, limits Limits) error {
	_, _, err := preflight(raw, limits)
	return err
}

func preflight(raw []byte, limits Limits) (string, image.Config, error) {
	if limits == (Limits{}) {
		limits = DefaultLimits()
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || detectFormat(raw) != format || format == "" {
		return "", image.Config{}, ErrImageFormat
	}
	if format == "gif" {
		limits = limits.forGIF()
	}
	if err := inspectGeometry(cfg.Width, cfg.Height, len(raw), limits); err != nil {
		return "", image.Config{}, err
	}
	switch format {
	case "jpeg":
		if err := inspectJPEG(raw, cfg, limits); err != nil {
			return "", image.Config{}, err
		}
	case "gif":
		if err := walkGIF(raw, cfg, limits, nil); err != nil {
			return "", image.Config{}, err
		}
	case "png", "webp":
		if err := inspectChunks(raw, format); err != nil {
			return "", image.Config{}, err
		}
	}
	return format, cfg, nil
}

// walkGIF walks framing and skips data sub-blocks without allocating or
// decompressing pixels. Count logical canvas pixels per frame (including
// offset/sparse frames), as well as bounding all decoded frame allocations.
func walkGIF(raw []byte, cfg image.Config, limits Limits, visit func(header, frame []byte) error) error {
	if len(raw) < 13 {
		return ErrImageFormat
	}
	pos := 13
	skipPalette := func(flags byte) {
		if flags&0x80 != 0 {
			pos += 3 * (2 << (flags & 7))
		}
	}
	skipBlocks := func() bool {
		for pos < len(raw) {
			n := int(raw[pos])
			pos++
			if n == 0 {
				return true
			}
			pos += n
		}
		return false
	}
	skipPalette(raw[10])
	headerEnd, start := pos, pos
	canvas := uint64(cfg.Width) * uint64(cfg.Height)
	frames := 0
	var framePixels uint64
	remaining := limits.MaxMemory - (16<<20 + 3*uint64(len(raw)) + 32*canvas)
	for pos < len(raw) {
		kind := raw[pos]
		pos++
		switch kind {
		case 0x3b: // trailer
			if frames == 0 || pos != len(raw) {
				return ErrImageFormat
			}
			return nil
		case 0x21: // extension label and at least a size byte
			if len(raw)-pos < 2 {
				return ErrImageFormat
			}
			label := raw[pos]
			pos++
			// image/gif consumes fixed headers before reading sub-blocks.
			// A zero header size must not be mistaken for a terminator.
			switch label {
			case 0xf9: // graphic control: exactly four bytes and a terminator
				if len(raw)-pos < 6 || raw[pos] != 4 || raw[pos+5] != 0 {
					return ErrImageFormat
				}
				pos += 6
				continue
			case 0x01: // plain text: decoder always consumes size + 12 bytes
				if raw[pos] != 12 {
					return ErrImageFormat
				}
			case 0xff: // application identifier (Adobe also uses 10)
				if raw[pos] != 11 && raw[pos] != 10 {
					return ErrImageFormat
				}
			case 0xfe: // comment: sub-blocks only
			default:
				return ErrImageFormat
			}
			if !skipBlocks() {
				return ErrImageFormat
			}
		case 0x2c: // frame descriptor and image data
			if len(raw)-pos < 9 {
				return ErrImageFormat
			}
			u16 := binary.LittleEndian.Uint16
			x, y := int(u16(raw[pos:])), int(u16(raw[pos+2:]))
			w, h := int(u16(raw[pos+4:])), int(u16(raw[pos+6:]))
			if w == 0 || h == 0 || x+w > cfg.Width || y+h > cfg.Height {
				return ErrImageFormat
			}
			flags := raw[pos+8]
			pos += 9
			skipPalette(flags)
			frames++
			framePixels += uint64(w) * uint64(h)
			// Per-frame overhead includes a palette, frame objects and bookkeeping.
			if frames > limits.MaxGIFFrames || uint64(frames) > limits.MaxGIFWork/canvas ||
				framePixels+uint64(frames)*8192 > remaining {
				return fmt.Errorf("%w：GIF 帧数或累计处理量过高", ErrImageLimit)
			}
			if pos >= len(raw) || raw[pos] < 2 || raw[pos] > 8 {
				return ErrImageFormat
			}
			pos++ // LZW minimum code size
			if !skipBlocks() {
				return ErrImageFormat
			}
			if visit != nil {
				if err := visit(raw[:headerEnd], raw[start:pos]); err != nil {
					return err
				}
			}
			start = pos
		default:
			return ErrImageFormat
		}
	}
	return ErrImageFormat
}

// The available decoders cannot validate/decode all APNG or animated WebP
// frames. Reject those pipelines explicitly instead of flattening an image
// or accepting bytes whose frame dimensions/content were not checked.
func inspectChunks(raw []byte, format string) error {
	if format == "webp" {
		if len(raw) < 12 || uint64(binary.LittleEndian.Uint32(raw[4:8]))+8 != uint64(len(raw)) {
			return ErrImageFormat
		}
		for pos := 12; pos < len(raw); {
			if len(raw)-pos < 8 {
				return ErrImageFormat
			}
			size := uint64(binary.LittleEndian.Uint32(raw[pos+4:]))
			padded := size + (size & 1)
			if padded > uint64(len(raw)-pos-8) {
				return ErrImageFormat
			}
			switch string(raw[pos : pos+4]) {
			case "ANIM", "ANMF":
				return fmt.Errorf("%w：暂不接受动画 WebP", ErrImageFormat)
			case "VP8X":
				if size != 10 || pos != 12 {
					return ErrImageFormat
				}
				if raw[pos+8]&0x02 != 0 {
					return fmt.Errorf("%w：暂不接受动画 WebP", ErrImageFormat)
				}
			}
			pos += 8 + int(padded)
		}
		return nil
	}
	for pos := 8; len(raw)-pos >= 12; {
		size := uint64(binary.BigEndian.Uint32(raw[pos:]))
		if size > uint64(len(raw)-pos-12) {
			return ErrImageFormat
		}
		switch string(raw[pos+4 : pos+8]) {
		case "acTL", "fcTL", "fdAT":
			return fmt.Errorf("%w：暂不接受 APNG 动画", ErrImageFormat)
		case "IEND":
			if size == 0 && pos+12 == len(raw) {
				return nil
			}
			return ErrImageFormat
		}
		pos += 12 + int(size)
	}
	return ErrImageFormat
}
