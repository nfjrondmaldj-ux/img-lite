package imaging

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
)

// DecodeConfig may stop at SOF or the first SOS. Walk the remaining framing
// too: image/jpeg can revisit the image for each scan, even for sequential
// JPEGs. Charge a full canvas per SOS without decoding coefficients.
func inspectJPEG(raw []byte, cfg image.Config, limits Limits) error {
	if len(raw) < 2 || raw[0] != 0xff || raw[1] != 0xd8 || cfg.Width <= 0 || cfg.Height <= 0 {
		return ErrImageFormat
	}
	canvas := uint64(cfg.Width) * uint64(cfg.Height)
	scans := 0
	inScan, seenFrame := false, false
	for raw = raw[2:]; len(raw) > 0; {
		if inScan {
			i := bytes.IndexByte(raw, 0xff)
			if i < 0 {
				return ErrImageFormat
			}
			raw = raw[i:]
		}
		if raw[0] != 0xff {
			return ErrImageFormat
		}
		for len(raw) > 0 && raw[0] == 0xff { // marker prefix and fill bytes
			raw = raw[1:]
		}
		if len(raw) == 0 {
			return ErrImageFormat
		}
		marker := raw[0]
		raw = raw[1:]
		if inScan && (marker == 0 || marker >= 0xd0 && marker <= 0xd7) {
			continue // stuffed byte or restart marker
		}
		inScan = false
		if marker == 0xd9 { // image/jpeg stops at the first EOI
			if scans == 0 {
				return ErrImageFormat
			}
			return nil
		}
		if len(raw) < 2 {
			return ErrImageFormat
		}
		n := int(binary.BigEndian.Uint16(raw))
		if n < 2 || n > len(raw) {
			return ErrImageFormat
		}
		switch marker {
		case 0xc0, 0xc1, 0xc2: // SOF already validated by DecodeConfig
			if seenFrame {
				return ErrImageFormat
			}
			seenFrame = true
		case 0xda: // SOS length includes the length field and selector pairs
			if !seenFrame || n < 8 || n > 14 || n != 6+2*int(raw[2]) {
				return ErrImageFormat
			}
			scans++
			if scans > limits.MaxJPEGScans || uint64(scans) > limits.MaxJPEGWork/canvas {
				return fmt.Errorf("%w：JPEG 扫描次数或累计处理量过高", ErrImageLimit)
			}
			inScan = true
		case 0xc4, 0xdb, 0xdd, 0xfe: // DHT, DQT, DRI, COM
		default:
			if marker < 0xe0 || marker > 0xef { // APP0..APP15
				return ErrImageFormat
			}
		}
		raw = raw[n:]
	}
	return ErrImageFormat
}
