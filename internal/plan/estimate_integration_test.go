//go:build integration

package plan_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// TestEstimatorAccuracy runs the sampling estimator, then actually processes
// the same export at the same level, and requires the projection to land
// within ±15% of reality (the CI gate from the design).
func TestEstimatorAccuracy(t *testing.T) {
	toolPaths := tools.Detect("")
	if missing := toolPaths.Missing(); len(missing) > 0 {
		t.Skipf("missing tools: %v", missing)
	}

	// A 3s clip so the estimator slices rather than using whole files.
	clip := filepath.Join(t.TempDir(), "clip.mp4")
	cmd := exec.Command(toolPaths.FFmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=3:size=640x480:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=3",
		"-c:v", "libx264", "-crf", "30", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", clip)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v\n%s", err, b)
	}
	videoBytes, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}

	base := time.Date(2024, 4, 1, 10, 0, 0, 0, time.UTC)
	spec := fixture.Spec{VideoBytes: videoBytes}
	for i := 0; i < 6; i++ {
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i) * time.Hour), Type: export.MediaVideo,
		})
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i)*time.Hour + 30*time.Minute), Type: export.MediaImage,
		})
	}

	dir := t.TempDir()
	zips, err := fixture.GenerateZips(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := ingest.Scan(context.Background(), zips)
	if err != nil {
		t.Fatal(err)
	}
	defer scan.Close()
	var warns report.Collector
	mres := match.Match(scan.History.Entries, scan.Files, &warns)
	groups := group.Segments(mres.Memories, group.DefaultGap, mres.Degraded, &warns)
	if len(groups) != 0 {
		t.Fatalf("unexpected groups: %d", len(groups))
	}

	est, err := plan.RunEstimate(context.Background(), scan, mres,
		plan.Medium, plan.Medium, toolPaths, plan.EstimateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if est.VideoSamples == 0 || est.ImageSamples == 0 {
		t.Fatalf("no samples measured: %+v", est)
	}

	outDir := filepath.Join(dir, "out")
	stats, err := pipeline.Run(context.Background(), scan, mres, groups, pipeline.Options{
		OutDir: outDir, FallbackTZ: "UTC",
		OverlayMode:      pipeline.OverlayCleanOnly,
		VideoCompression: plan.Medium,
		ImageCompression: plan.Medium,
	}, &warns)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Failed.Load() != 0 {
		t.Fatalf("failed units: %d (%v)", stats.Failed.Load(), warns.Warnings)
	}

	var actual int64
	err = filepath.Walk(outDir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			actual += info.Size()
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	diffPct := 100 * (float64(est.ProjectedBytes) - float64(actual)) / float64(actual)
	t.Logf("projected=%d actual=%d diff=%.1f%% margin=±%.1f%% (video ratio %.3f, image ratio %.3f)",
		est.ProjectedBytes, actual, diffPct, est.ErrorMarginPct, est.VideoRatio, est.ImageRatio)
	if diffPct > 15 || diffPct < -15 {
		t.Errorf("estimate off by %.1f%%, gate is ±15%%", diffPct)
	}
}
