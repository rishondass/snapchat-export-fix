package tools

import (
	"context"
	"log/slog"
	"runtime"
)

// HWVendor identifies a hardware encoder family.
type HWVendor string

const (
	HWNone         HWVendor = "none"
	HWNVENC        HWVendor = "nvenc"
	HWQSV          HWVendor = "qsv"
	HWVAAPI        HWVendor = "vaapi"
	HWAMF          HWVendor = "amf"
	HWVideoToolbox HWVendor = "videotoolbox"
)

// HWAccel describes a probed, working hardware encoder.
type HWAccel struct {
	Vendor  HWVendor
	Encoder string // h264 encoder name
	// DefaultSessions bounds concurrent encodes: consumer NVIDIA drivers cap
	// NVENC sessions (3 on older drivers); other vendors tolerate more.
	DefaultSessions int
}

// candidateOrder lists vendors worth probing on this OS, best first.
func candidateOrder() []HWVendor {
	switch runtime.GOOS {
	case "windows":
		return []HWVendor{HWNVENC, HWQSV, HWAMF}
	case "darwin":
		return []HWVendor{HWVideoToolbox}
	default:
		return []HWVendor{HWNVENC, HWQSV, HWVAAPI}
	}
}

func vendorAccel(v HWVendor) HWAccel {
	switch v {
	case HWNVENC:
		return HWAccel{Vendor: v, Encoder: "h264_nvenc", DefaultSessions: 3}
	case HWQSV:
		return HWAccel{Vendor: v, Encoder: "h264_qsv", DefaultSessions: 4}
	case HWVAAPI:
		return HWAccel{Vendor: v, Encoder: "h264_vaapi", DefaultSessions: 4}
	case HWAMF:
		return HWAccel{Vendor: v, Encoder: "h264_amf", DefaultSessions: 3}
	case HWVideoToolbox:
		return HWAccel{Vendor: v, Encoder: "h264_videotoolbox", DefaultSessions: 4}
	}
	return HWAccel{Vendor: HWNone}
}

// HWEncodeSpec returns the encoder invocation for a vendor at a quality tier
// index (0=lossless-forced .. 3=high; the caller maps slider levels).
func HWEncodeSpec(v HWVendor, tier int) EncodeSpec {
	if tier < 0 {
		tier = 0
	}
	if tier > 3 {
		tier = 3
	}
	pick := func(vals [4]string) string { return vals[tier] }
	switch v {
	case HWNVENC:
		return EncodeSpec{
			Codec: "h264_nvenc",
			Args: []string{"-preset", "p6", "-rc", "vbr",
				"-cq", pick([4]string{"19", "23", "26", "30"}), "-b:v", "0", "-pix_fmt", "yuv420p"},
		}
	case HWQSV:
		return EncodeSpec{
			Codec: "h264_qsv",
			Args:  []string{"-global_quality", pick([4]string{"19", "23", "26", "30"}), "-pix_fmt", "nv12"},
		}
	case HWVAAPI:
		return EncodeSpec{
			Codec:        "h264_vaapi",
			Args:         []string{"-qp", pick([4]string{"19", "23", "26", "30"})},
			GlobalArgs:   []string{"-vaapi_device", "/dev/dri/renderD128"},
			FilterSuffix: "format=nv12,hwupload",
		}
	case HWAMF:
		q := pick([4]string{"19", "23", "26", "30"})
		return EncodeSpec{
			Codec: "h264_amf",
			Args:  []string{"-quality", "quality", "-rc", "cqp", "-qp_i", q, "-qp_p", q},
		}
	case HWVideoToolbox:
		return EncodeSpec{
			Codec: "h264_videotoolbox",
			Args:  []string{"-q:v", pick([4]string{"65", "55", "45", "35"}), "-pix_fmt", "yuv420p"},
		}
	}
	return EncodeSpec{}
}

// ProbeHWAccel finds a WORKING hardware encoder: listing in `ffmpeg
// -encoders` is not enough (encoders enumerate without drivers/devices), so
// each candidate runs a real 0.2s synthetic encode and must exit cleanly.
// prefer narrows the search to one vendor; HWNone disables probing.
func ProbeHWAccel(ctx context.Context, ffmpegPath string, prefer HWVendor) *HWAccel {
	if ffmpegPath == "" || prefer == HWNone {
		return nil
	}
	candidates := candidateOrder()
	if prefer != "" {
		candidates = []HWVendor{prefer}
	}
	for _, v := range candidates {
		if err := probeEncode(ctx, ffmpegPath, v); err != nil {
			slog.Debug("hwaccel probe failed", "vendor", v, "err", err)
			continue
		}
		acc := vendorAccel(v)
		slog.Info("hardware encoder available", "vendor", v, "encoder", acc.Encoder)
		return &acc
	}
	return nil
}

func probeEncode(ctx context.Context, ffmpegPath string, v HWVendor) error {
	spec := HWEncodeSpec(v, 1)
	args := append([]string{}, spec.GlobalArgs...)
	args = append(args, "-f", "lavfi", "-i", "testsrc=duration=0.2:size=256x256:rate=30")
	if spec.FilterSuffix != "" {
		args = append(args, "-vf", spec.FilterSuffix)
	}
	args = append(args, "-c:v", spec.Codec)
	args = append(args, spec.Args...)
	args = append(args, "-f", "null", "-")
	return runFFmpeg(ctx, ffmpegPath, args...)
}
