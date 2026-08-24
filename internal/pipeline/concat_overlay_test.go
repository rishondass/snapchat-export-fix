//go:build integration

package pipeline_test

import (
	"context"
	"image"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "image/jpeg"
	_ "image/png"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// runPipeline generates + scans + matches + groups + runs in one go.
func runPipeline(t *testing.T, spec fixture.Spec, opts pipeline.Options) (string, *pipeline.Stats, *report.Collector) {
	t.Helper()
	dir := t.TempDir()
	zips, err := fixture.GenerateZips(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	scan, err := ingest.Scan(context.Background(), zips)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scan.Close)

	var warns report.Collector
	mres := match.Match(scan.History.Entries, scan.Files, &warns)
	groups := group.Segments(mres.Memories, group.DefaultGap, mres.Degraded, &warns)

	outDir := filepath.Join(dir, "out")
	opts.OutDir = outDir
	if opts.FallbackTZ == "" {
		opts.FallbackTZ = "UTC"
	}
	stats, err := pipeline.Run(context.Background(), scan, mres, groups, opts, &warns)
	if err != nil {
		t.Fatal(err)
	}
	return outDir, stats, &warns
}

func listOutputs(t *testing.T, outDir string) []string {
	t.Helper()
	var files []string
	err := filepath.Walk(outDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(outDir, p)
		files = append(files, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestSegmentConcat(t *testing.T) {
	toolPaths := requireTools(t)
	videoBytes := makeRealMP4(t, toolPaths.FFmpeg)

	spec := fixture.Spec{VideoBytes: videoBytes}
	spec.MultiSnap(captureUTC, 3, 10*time.Second, 34.0522, -118.2437)

	outDir, stats, _ := runPipeline(t, spec, pipeline.Options{
		MergeSegments: true, OverlayMode: pipeline.OverlayCleanOnly,
	})
	if stats.Failed.Load() != 0 || stats.Done.Load() != 1 {
		t.Fatalf("done=%d failed=%d, want one merged unit", stats.Done.Load(), stats.Failed.Load())
	}
	outs := listOutputs(t, outDir)
	if len(outs) != 1 {
		t.Fatalf("outputs = %v, want exactly one merged file", outs)
	}

	// Duration must be ≈ 3 × 0.5s.
	joined := filepath.Join(outDir, filepath.FromSlash(outs[0]))
	info, err := tools.Probe(context.Background(), toolPaths.FFprobe, joined)
	if err != nil {
		t.Fatal(err)
	}
	if info.DurationS < 1.2 || info.DurationS > 1.9 {
		t.Errorf("joined duration = %.2fs, want ≈1.5s", info.DurationS)
	}

	// Metadata: group capture time + GPS must be present.
	tags := readTags(t, toolPaths.ExifTool, joined)
	assertTag(t, tags, "QuickTime:CreateDate", "2023:06:15 18:30:00")
	if got, ok := tags["Keys:GPSCoordinates"]; !ok || !strings.Contains(anyString(got), "34.0522") {
		t.Errorf("Keys:GPSCoordinates = %v", got)
	}
}

func TestOverlayModesOnImages(t *testing.T) {
	requireTools(t)

	newSpec := func() fixture.Spec {
		return fixture.Spec{Items: []fixture.Item{
			{Time: captureUTC, Type: export.MediaImage, Overlay: true,
				UUID: "aaaa1111-0000-4000-8000-000000000001"},
		}}
	}

	t.Run("burnin_keep_clean produces two outputs", func(t *testing.T) {
		outDir, stats, _ := runPipeline(t, newSpec(), pipeline.Options{OverlayMode: pipeline.OverlayBurnKeepClean})
		if stats.Failed.Load() != 0 {
			t.Fatal("unit failed")
		}
		outs := listOutputs(t, outDir)
		if len(outs) != 2 {
			t.Fatalf("outputs = %v, want burned + clean", outs)
		}
		var clean, burned string
		for _, o := range outs {
			if strings.Contains(o, "-clean") {
				clean = o
			} else {
				burned = o
			}
		}
		if clean == "" || burned == "" {
			t.Fatalf("outputs = %v, want one -clean variant", outs)
		}
		// The burned image must actually differ (white caption bar pixels).
		if !hasWhiteCenter(t, filepath.Join(outDir, burned)) {
			t.Error("burned image lacks overlay pixels")
		}
		if hasWhiteCenter(t, filepath.Join(outDir, clean)) {
			t.Error("clean image unexpectedly contains overlay pixels")
		}
	})

	t.Run("burnin_only produces one burned output", func(t *testing.T) {
		outDir, _, _ := runPipeline(t, newSpec(), pipeline.Options{OverlayMode: pipeline.OverlayBurnOnly})
		outs := listOutputs(t, outDir)
		if len(outs) != 1 || strings.Contains(outs[0], "-clean") {
			t.Fatalf("outputs = %v, want single burned file", outs)
		}
	})

	t.Run("clean_only ignores the overlay", func(t *testing.T) {
		outDir, _, _ := runPipeline(t, newSpec(), pipeline.Options{OverlayMode: pipeline.OverlayCleanOnly})
		outs := listOutputs(t, outDir)
		if len(outs) != 1 {
			t.Fatalf("outputs = %v, want single clean file", outs)
		}
		if hasWhiteCenter(t, filepath.Join(outDir, outs[0])) {
			t.Error("clean output contains overlay pixels")
		}
	})
}

func TestVideoOverlayBurnIn(t *testing.T) {
	toolPaths := requireTools(t)
	videoBytes := makeRealMP4(t, toolPaths.FFmpeg)

	spec := fixture.Spec{VideoBytes: videoBytes, Items: []fixture.Item{
		{Time: captureUTC, Type: export.MediaVideo, Overlay: true,
			UUID: "bbbb2222-0000-4000-8000-000000000002"},
	}}
	outDir, stats, _ := runPipeline(t, spec, pipeline.Options{OverlayMode: pipeline.OverlayBurnKeepClean})
	if stats.Failed.Load() != 0 {
		t.Fatal("unit failed")
	}
	outs := listOutputs(t, outDir)
	if len(outs) != 2 {
		t.Fatalf("outputs = %v, want burned + clean", outs)
	}
	for _, o := range outs {
		tags := readTags(t, toolPaths.ExifTool, filepath.Join(outDir, o))
		assertTag(t, tags, "QuickTime:CreateDate", "2023:06:15 18:30:00")
	}
}

func TestGroupWithOverlayBurnsAndConcats(t *testing.T) {
	toolPaths := requireTools(t)
	videoBytes := makeRealMP4(t, toolPaths.FFmpeg)

	spec := fixture.Spec{VideoBytes: videoBytes}
	spec.MultiSnap(captureUTC, 2, 10*time.Second, 34.0522, -118.2437)
	spec.Items[0].Overlay = true // only the first segment has a caption

	outDir, stats, _ := runPipeline(t, spec, pipeline.Options{
		MergeSegments: true, OverlayMode: pipeline.OverlayBurnKeepClean,
	})
	if stats.Failed.Load() != 0 || stats.Done.Load() != 1 {
		t.Fatalf("done=%d failed=%d", stats.Done.Load(), stats.Failed.Load())
	}
	outs := listOutputs(t, outDir)
	if len(outs) != 2 {
		t.Fatalf("outputs = %v, want burned join + clean join", outs)
	}
	for _, o := range outs {
		p := filepath.Join(outDir, filepath.FromSlash(o))
		info, err := tools.Probe(context.Background(), toolPaths.FFprobe, p)
		if err != nil {
			t.Fatal(err)
		}
		if info.DurationS < 0.8 || info.DurationS > 1.4 {
			t.Errorf("%s duration = %.2fs, want ≈1.0s", o, info.DurationS)
		}
	}
}

// hasWhiteCenter checks for the fixture overlay's white bar at image center.
func hasWhiteCenter(t *testing.T, path string) bool {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	r, g, bl, _ := img.At(b.Min.X+b.Dx()/2, b.Min.Y+b.Dy()/2).RGBA()
	return r > 0xE000 && g > 0xE000 && bl > 0xE000
}

func anyString(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}
