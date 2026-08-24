// Package plan holds job planning: compression settings and the
// sampling-based size/time estimator.
package plan

import (
	"fmt"

	"github.com/snapfix/snapfix/internal/tools"
)

// Level is one position of the compression sliders.
type Level string

const (
	Lossless Level = "lossless"
	Low      Level = "low"
	Medium   Level = "medium"
	High     Level = "high"
)

// ParseLevel validates a slider value.
func ParseLevel(s string) (Level, error) {
	switch Level(s) {
	case "", Lossless:
		return Lossless, nil
	case Low, Medium, High:
		return Level(s), nil
	default:
		return "", fmt.Errorf("unknown compression level %q (lossless|low|medium|high)", s)
	}
}

// crf maps levels to x264 CRF. Lossless's value applies only to encodes
// that are technically forced (overlay burn-in, codec-mismatch concat).
var crf = map[Level]string{
	Lossless: "17",
	Low:      "20",
	Medium:   "23",
	High:     "27",
}

// jpegQ maps levels to JPEG quality. Lossless's value applies only to
// forced re-encodes (overlay composites); untouched photos keep their
// original bytes.
var jpegQ = map[Level]int{
	Lossless: 95,
	Low:      90,
	Medium:   82,
	High:     74,
}

// VideoEncode returns the CPU encoder settings for a level. (M6 adds
// hardware-encoder variants of this table.)
func VideoEncode(level Level) tools.EncodeSpec {
	return tools.EncodeSpec{
		Codec: "libx264",
		Args:  []string{"-crf", crf[level], "-preset", "medium", "-pix_fmt", "yuv420p"},
	}
}

// JPEGQuality returns the JPEG quality for composited/recompressed photos.
func JPEGQuality(level Level) int { return jpegQ[level] }

// ForcesVideoReencode reports whether every video must be re-encoded.
func ForcesVideoReencode(level Level) bool { return level != Lossless }

// ForcesImageReencode reports whether every JPEG/WebP must be re-encoded.
func ForcesImageReencode(level Level) bool { return level != Lossless }
