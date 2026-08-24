//go:build integration

package pipeline_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/pipeline"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// capture: 2023-06-15 18:30:00 UTC.
// NYC is EDT (-04:00) → local 14:30. LA is PDT (-07:00) → local 11:30.
var captureUTC = time.Date(2023, 6, 15, 18, 30, 0, 0, time.UTC)

func requireTools(t *testing.T) tools.Paths {
	t.Helper()
	p := tools.Detect("")
	if missing := p.Missing(); len(missing) > 0 {
		t.Skipf("missing tools: %v", missing)
	}
	return p
}

// makeRealMP4 encodes a 0.5s test clip.
func makeRealMP4(t *testing.T, ffmpeg string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "clip.mp4")
	cmd := exec.Command(ffmpeg, "-y", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc=duration=0.5:size=320x240:rate=30",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=0.5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", out)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg test clip: %v\n%s", err, b)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// readTags shells exiftool for ground truth (deliberately NOT via our pool).
// QuickTimeUTC is intentionally NOT set: QuickTime dates come back as the
// raw stored value, so the assertion checks the actual bytes on disk
// independent of the test machine's timezone.
func readTags(t *testing.T, exiftool, file string) map[string]any {
	t.Helper()
	cmd := exec.Command(exiftool, "-j", "-G1", "-n", file)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("exiftool read %s: %v", file, err)
	}
	var arr []map[string]any
	if err := json.Unmarshal(out, &arr); err != nil || len(arr) != 1 {
		t.Fatalf("exiftool json: %v", err)
	}
	return arr[0]
}

func TestGoldenMetadata(t *testing.T) {
	toolPaths := requireTools(t)
	videoBytes := makeRealMP4(t, toolPaths.FFmpeg)

	spec := fixture.Spec{
		VideoBytes: videoBytes,
		Items: []fixture.Item{
			{Time: captureUTC, Type: export.MediaImage, Lat: 40.7128, Lon: -74.0060, HasGPS: true,
				UUID: "11111111-0000-4000-8000-000000000001"},
			{Time: captureUTC.Add(time.Hour), Type: export.MediaVideo, Lat: 34.0522, Lon: -118.2437, HasGPS: true,
				UUID: "22222222-0000-4000-8000-000000000002"},
			{Time: captureUTC.Add(2 * time.Hour), Type: export.MediaImage,
				UUID: "33333333-0000-4000-8000-000000000003"},
		},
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
	if got := mres.Summary(); !strings.Contains(got, "exact=3") {
		t.Fatalf("match failed: %s", got)
	}

	outDir := filepath.Join(dir, "out")
	stats, err := pipeline.Run(context.Background(), scan, mres, nil, pipeline.Options{
		OutDir: outDir, FallbackTZ: "UTC",
	}, &warns)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Failed.Load() != 0 || stats.Done.Load() != 3 {
		t.Fatalf("done=%d failed=%d, want 3/0; warnings: %v",
			stats.Done.Load(), stats.Failed.Load(), warns.Warnings)
	}

	outputs := map[string]string{} // uuid8 -> path
	err = filepath.Walk(outDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		for _, u := range []string{"11111111", "22222222", "33333333"} {
			if strings.Contains(filepath.Base(p), u) {
				outputs[u] = p
			}
		}
		return nil
	})
	if err != nil || len(outputs) != 3 {
		t.Fatalf("outputs found: %v (err %v)", outputs, err)
	}

	t.Run("image with GPS gets local time, offset, and GPS", func(t *testing.T) {
		tags := readTags(t, toolPaths.ExifTool, outputs["11111111"])
		assertTag(t, tags, "ExifIFD:DateTimeOriginal", "2023:06:15 14:30:00")
		assertTag(t, tags, "ExifIFD:OffsetTimeOriginal", "-04:00")
		// Raw GPS rationals are unsigned; the hemisphere lives in the Ref tags.
		assertNear(t, tags, "GPS:GPSLatitude", 40.7128)
		assertTag(t, tags, "GPS:GPSLatitudeRef", "N")
		assertNear(t, tags, "GPS:GPSLongitude", 74.0060)
		assertTag(t, tags, "GPS:GPSLongitudeRef", "W")
	})

	t.Run("video gets UTC CreateDate, Keys CreationDate, Keys+UserData GPS", func(t *testing.T) {
		tags := readTags(t, toolPaths.ExifTool, outputs["22222222"])
		// Raw mvhd CreateDate must hold the true UTC capture instant.
		assertTag(t, tags, "QuickTime:CreateDate", "2023:06:15 19:30:00")
		// Apple Photos' authoritative tag: local LA time with offset.
		if got := fmt.Sprint(tags["Keys:CreationDate"]); !strings.HasPrefix(got, "2023:06:15 12:30:00-07:00") {
			t.Errorf("Keys:CreationDate = %q, want 2023:06:15 12:30:00-07:00", got)
		}
		if got := fmt.Sprint(tags["Keys:GPSCoordinates"]); !strings.Contains(got, "34.0522") {
			t.Errorf("Keys:GPSCoordinates = %q", got)
		}
		if got := fmt.Sprint(tags["UserData:GPSCoordinates"]); !strings.Contains(got, "34.0522") {
			t.Errorf("UserData:GPSCoordinates = %q", got)
		}
		// The trap this architecture exists to avoid: ItemList-only GPS.
		if _, exists := tags["ItemList:GPSCoordinates"]; exists {
			if _, keysOK := tags["Keys:GPSCoordinates"]; !keysOK {
				t.Error("GPS landed only in ItemList — Apple Photos would ignore it")
			}
		}
	})

	t.Run("image without GPS gets fallback-tz time and no GPS tags", func(t *testing.T) {
		tags := readTags(t, toolPaths.ExifTool, outputs["33333333"])
		assertTag(t, tags, "ExifIFD:DateTimeOriginal", "2023:06:15 20:30:00")
		if _, ok := tags["GPS:GPSLatitude"]; ok {
			t.Error("GPS tags must not be written without coordinates")
		}
	})

	t.Run("file mtimes equal capture times", func(t *testing.T) {
		info, err := os.Stat(outputs["11111111"])
		if err != nil {
			t.Fatal(err)
		}
		if !info.ModTime().UTC().Equal(captureUTC) {
			t.Errorf("mtime = %v, want %v", info.ModTime().UTC(), captureUTC)
		}
	})
}

func assertTag(t *testing.T, tags map[string]any, key, want string) {
	t.Helper()
	got, ok := tags[key]
	if !ok {
		t.Errorf("%s missing", key)
		return
	}
	if fmt.Sprint(got) != want {
		t.Errorf("%s = %q, want %q", key, got, want)
	}
}

func assertNear(t *testing.T, tags map[string]any, key string, want float64) {
	t.Helper()
	got, ok := tags[key].(float64)
	if !ok {
		t.Errorf("%s missing or not numeric (%v)", key, tags[key])
		return
	}
	if diff := got - want; diff > 0.0005 || diff < -0.0005 {
		t.Errorf("%s = %v, want ≈%v", key, got, want)
	}
}
