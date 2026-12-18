package imaging

import (
	"image"
	"io"
)

// ValidateHeader rejects oversized inputs while they are still on disk.
// This is only an early geometry check: ProcessImageContext must still
// perform full preflight and inspection before accepting any image.
func ValidateHeader(r io.Reader, size int, limits Limits) error {
	if limits == (Limits{}) {
		limits = DefaultLimits()
	}
	cfg, format, err := image.DecodeConfig(r)
	if err != nil {
		return ErrImageFormat
	}
	if format == "gif" {
		limits = limits.forGIF()
	}
	return inspectGeometry(cfg.Width, cfg.Height, size, limits)
}
