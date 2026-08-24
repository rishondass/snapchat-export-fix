package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// EncodeSpec selects the video encoder and quality for re-encode operations.
type EncodeSpec struct {
	Codec string   // ffmpeg encoder name, e.g. "libx264" or "h264_nvenc"
	Args  []string // encoder-specific quality args
	// GlobalArgs go before the inputs (e.g. -vaapi_device for VAAPI).
	GlobalArgs []string
	// FilterSuffix is appended to the video filter chain (VAAPI's
	// format=nv12,hwupload); empty for encoders that accept system frames.
	FilterSuffix string
}

// IsHardware reports whether this spec uses a GPU encoder.
func (e EncodeSpec) IsHardware() bool { return e.Codec != "libx264" && e.Codec != "libx265" }

// DefaultEncode is the archival-quality CPU recipe.
func DefaultEncode() EncodeSpec {
	return EncodeSpec{
		Codec: "libx264",
		Args:  []string{"-crf", "17", "-preset", "medium", "-pix_fmt", "yuv420p"},
	}
}

func runFFmpeg(ctx context.Context, ffmpegPath string, args ...string) error {
	full := append([]string{"-y", "-hide_banner", "-loglevel", "error", "-nostdin"}, args...)
	cmd := exec.CommandContext(ctx, ffmpegPath, full...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 800 {
			msg = msg[:800] + "…"
		}
		return fmt.Errorf("ffmpeg %s: %w: %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

// ConcatCopy losslessly joins clips that share codec parameters using the
// concat demuxer. +genpts smooths timestamp discontinuities at boundaries.
func ConcatCopy(ctx context.Context, ffmpegPath string, inputs []string, outPath string) error {
	listPath, err := writeConcatList(inputs, outPath)
	if err != nil {
		return err
	}
	defer os.Remove(listPath)
	return runFFmpeg(ctx, ffmpegPath,
		"-fflags", "+genpts",
		"-f", "concat", "-safe", "0", "-i", listPath,
		"-c", "copy", "-movflags", "+faststart", outPath)
}

// ConcatReencode joins clips whose parameters differ (rare fallback): the
// concat filter normalizes everything through one encode.
func ConcatReencode(ctx context.Context, ffmpegPath string, inputs []string, outPath string, enc EncodeSpec) error {
	args := []string{}
	for _, in := range inputs {
		args = append(args, "-i", in)
	}
	var fc strings.Builder
	for i := range inputs {
		fmt.Fprintf(&fc, "[%d:v:0][%d:a:0]", i, i)
	}
	fmt.Fprintf(&fc, "concat=n=%d:v=1:a=1[v][a]", len(inputs))
	filter := fc.String()
	if enc.FilterSuffix != "" {
		filter = strings.Replace(filter, "[v][a]", "[vc][a];[vc]"+enc.FilterSuffix+"[v]", 1)
	}
	withGlobals := append([]string{}, enc.GlobalArgs...)
	args = append(withGlobals, args...)
	args = append(args, "-filter_complex", filter, "-map", "[v]", "-map", "[a]",
		"-c:v", enc.Codec)
	args = append(args, enc.Args...)
	args = append(args, "-c:a", "aac", "-movflags", "+faststart", outPath)
	return runFFmpeg(ctx, ffmpegPath, args...)
}

// CopySlice cuts [start, start+dur) losslessly (keyframe-snapped input
// seek), used by the compression estimator to sample representative slices.
func CopySlice(ctx context.Context, ffmpegPath, inPath, outPath string, start, dur float64) error {
	return runFFmpeg(ctx, ffmpegPath,
		"-ss", fmt.Sprintf("%.3f", start), "-t", fmt.Sprintf("%.3f", dur),
		"-i", inPath, "-c", "copy", outPath)
}

// Reencode transcodes one clip with the given encoder settings (used to
// bring overlay-less segments to the same parameters as burned siblings so
// the group still concats losslessly, and for the compression slider).
func Reencode(ctx context.Context, ffmpegPath, inPath, outPath string, enc EncodeSpec) error {
	args := append([]string{}, enc.GlobalArgs...)
	args = append(args, "-i", inPath)
	if enc.FilterSuffix != "" {
		args = append(args, "-vf", enc.FilterSuffix)
	}
	args = append(args, "-c:v", enc.Codec)
	args = append(args, enc.Args...)
	args = append(args, "-c:a", "copy", "-movflags", "+faststart", outPath)
	return runFFmpeg(ctx, ffmpegPath, args...)
}

// BurnOverlay composites a transparent PNG over the whole video. The overlay
// is scaled to the (autorotated) video geometry with scale2ref; audio is
// stream-copied. Rotation metadata is consumed by ffmpeg's default
// autorotation so the overlay always lands on upright pixels.
func BurnOverlay(ctx context.Context, ffmpegPath, mainPath, overlayPath, outPath string, enc EncodeSpec) error {
	filter := "[1][0]scale2ref[ovr][base];[base][ovr]overlay=format=auto"
	if enc.FilterSuffix != "" {
		filter += "," + enc.FilterSuffix
	}
	args := append([]string{}, enc.GlobalArgs...)
	args = append(args,
		"-i", mainPath, "-i", overlayPath,
		"-filter_complex", filter,
		"-c:v", enc.Codec,
	)
	args = append(args, enc.Args...)
	args = append(args, "-c:a", "copy", "-movflags", "+faststart", outPath)
	return runFFmpeg(ctx, ffmpegPath, args...)
}

// writeConcatList writes the concat demuxer's input list next to the output.
func writeConcatList(inputs []string, outPath string) (string, error) {
	var sb strings.Builder
	for _, in := range inputs {
		abs, err := filepath.Abs(in)
		if err != nil {
			return "", err
		}
		// concat demuxer single-quote escaping: ' -> '\''
		sb.WriteString("file '" + strings.ReplaceAll(filepath.ToSlash(abs), "'", `'\''`) + "'\n")
	}
	listPath := outPath + ".list.txt"
	if err := os.WriteFile(listPath, []byte(sb.String()), 0o644); err != nil {
		return "", err
	}
	return listPath, nil
}
