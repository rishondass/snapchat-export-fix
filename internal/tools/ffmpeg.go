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
// M5 (compression levels) and M6 (GPU encoders) extend this table; the M4
// default is visually-lossless software x264.
type EncodeSpec struct {
	Codec string   // ffmpeg encoder name, e.g. "libx264"
	Args  []string // encoder-specific quality args
}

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
	args = append(args, "-filter_complex", fc.String(), "-map", "[v]", "-map", "[a]",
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
// the group still concats losslessly).
func Reencode(ctx context.Context, ffmpegPath, inPath, outPath string, enc EncodeSpec) error {
	args := []string{"-i", inPath, "-c:v", enc.Codec}
	args = append(args, enc.Args...)
	args = append(args, "-c:a", "copy", "-movflags", "+faststart", outPath)
	return runFFmpeg(ctx, ffmpegPath, args...)
}

// BurnOverlay composites a transparent PNG over the whole video. The overlay
// is scaled to the (autorotated) video geometry with scale2ref; audio is
// stream-copied. Rotation metadata is consumed by ffmpeg's default
// autorotation so the overlay always lands on upright pixels.
func BurnOverlay(ctx context.Context, ffmpegPath, mainPath, overlayPath, outPath string, enc EncodeSpec) error {
	args := []string{
		"-i", mainPath, "-i", overlayPath,
		"-filter_complex", "[1][0]scale2ref[ovr][base];[base][ovr]overlay=format=auto",
		"-c:v", enc.Codec,
	}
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
