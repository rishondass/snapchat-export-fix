//go:build integration

package pipeline_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// TestGPUEncodePath runs the pipeline with the GPU lane active (skipped on
// machines with no working hardware encoder) and verifies the compressed
// output decodes and the run used no CPU fallback warnings.
func TestGPUEncodePath(t *testing.T) {
	toolPaths := requireTools(t)
	hw := tools.ProbeHWAccel(context.Background(), toolPaths.FFmpeg, "")
	if hw == nil {
		t.Skip("no working hardware encoder on this machine")
	}
	t.Logf("testing with %s (%s)", hw.Vendor, hw.Encoder)

	// 720p clip so the hardware encoder does real work.
	clip := filepath.Join(t.TempDir(), "clip.mp4")
	cmd := exec.Command(toolPaths.FFmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=1280x720:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-c:v", "libx264", "-crf", "28", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", clip)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, b)
	}
	videoBytes, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}

	spec := fixture.Spec{VideoBytes: videoBytes, Items: []fixture.Item{
		{Time: captureUTC, Type: export.MediaVideo, Overlay: true,
			UUID: "eeee9999-0000-4000-8000-000000000001"},
		{Time: captureUTC.Add(time.Hour), Type: export.MediaVideo,
			UUID: "ffff8888-0000-4000-8000-000000000002"},
	}}

	outDir, stats, warns := runPipeline(t, spec, pipeline.Options{
		OverlayMode:      pipeline.OverlayBurnOnly,
		VideoCompression: plan.Medium,
		HWAccel:          string(hw.Vendor),
	})
	if stats.Failed.Load() != 0 {
		t.Fatalf("failed=%d warnings=%v", stats.Failed.Load(), warns.Warnings)
	}
	for _, w := range warns.Warnings {
		if w.Code == report.HWAccelFallback {
			t.Errorf("unexpected CPU fallback: %s", w)
		}
	}

	outs := listOutputs(t, outDir)
	if len(outs) != 2 {
		t.Fatalf("outputs = %v, want 2", outs)
	}
	for _, o := range outs {
		p := filepath.Join(outDir, filepath.FromSlash(o))
		info, err := tools.Probe(context.Background(), toolPaths.FFprobe, p)
		if err != nil {
			t.Fatalf("probe %s: %v", o, err)
		}
		if info.VCodec != "h264" {
			t.Errorf("%s codec = %s, want h264", o, info.VCodec)
		}
		if info.DurationS < 1.5 || info.DurationS > 2.5 {
			t.Errorf("%s duration = %.2f, want ≈2s", o, info.DurationS)
		}
	}
}
