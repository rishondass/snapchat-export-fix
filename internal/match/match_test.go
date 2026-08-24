package match_test

import (
	"context"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/report"
)

var base = time.Date(2025, 3, 10, 14, 0, 0, 0, time.UTC)

// scanSpec generates a fixture, scans it, and runs the matcher.
func scanSpec(t *testing.T, spec fixture.Spec, asFolder bool) (*match.Result, *report.Collector) {
	t.Helper()
	dir := t.TempDir()
	var paths []string
	if asFolder {
		if err := fixture.GenerateFolder(dir, spec); err != nil {
			t.Fatal(err)
		}
		paths = []string{dir}
	} else {
		var err error
		paths, err = fixture.GenerateZips(dir, spec)
		if err != nil {
			t.Fatal(err)
		}
	}
	res, err := ingest.Scan(context.Background(), paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(res.Close)
	var w report.Collector
	return match.Match(res.History.Entries, res.Files, &w), &w
}

func confCounts(r *match.Result) map[match.Confidence]int {
	m := make(map[match.Confidence]int)
	for _, mem := range r.Memories {
		m[mem.Confidence]++
	}
	return m
}

func TestExactMatching(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaImage, Lat: 40.0, Lon: -74.0, HasGPS: true, Overlay: true},
		{Time: base.Add(time.Hour), Type: export.MediaVideo},
		{Time: base.Add(2 * time.Hour), Type: export.MediaImage, Thumbnail: true},
	}}
	res, _ := scanSpec(t, spec, false)

	if got := confCounts(res)[match.Exact]; got != 3 {
		t.Fatalf("exact = %d, want 3 (%s)", got, res.Summary())
	}
	if res.Degraded {
		t.Error("should not be degraded")
	}
	var withOverlay, withThumb int
	for _, m := range res.Memories {
		if m.Overlay != nil {
			withOverlay++
		}
		if m.Thumbnail != nil {
			withThumb++
		}
		if m.Entry == nil {
			t.Errorf("%s: no entry", m.Main.MemberPath)
		}
	}
	if withOverlay != 1 || withThumb != 1 {
		t.Errorf("overlay=%d thumb=%d, want 1/1", withOverlay, withThumb)
	}
}

func TestSameSecondCollisionResolvesPositionally(t *testing.T) {
	// Two images captured within the same second: order must come from JSON
	// index (newest-first array → higher index is older).
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaImage, UUID: "aaaaaaaa-0000-4000-8000-000000000001"},
		{Time: base, Type: export.MediaImage, UUID: "bbbbbbbb-0000-4000-8000-000000000002"},
	}}
	res, _ := scanSpec(t, spec, false)
	c := confCounts(res)
	if c[match.Exact] != 2 {
		t.Fatalf("exact = %d, want 2 (%s)", c[match.Exact], res.Summary())
	}
}

func TestMultiZipSplit(t *testing.T) {
	spec := fixture.Spec{SplitZips: 3}
	for i := 0; i < 9; i++ {
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i) * time.Minute), Type: export.MediaImage,
		})
	}
	res, _ := scanSpec(t, spec, false)
	if got := confCounts(res)[match.Exact]; got != 9 {
		t.Fatalf("exact = %d, want 9 across split zips (%s)", got, res.Summary())
	}
}

func TestCalibrationOffsetRezippedArchive(t *testing.T) {
	// Simulate an archive whose DOS mtimes were written in UTC+2 local time.
	spec := fixture.Spec{MtimeOffset: 2 * time.Hour}
	for i := 0; i < 6; i++ {
		spec.Items = append(spec.Items, fixture.Item{
			Time: base.Add(time.Duration(i) * 7 * time.Minute), Type: export.MediaImage,
		})
	}
	res, _ := scanSpec(t, spec, false)
	if res.CalibrationOffset != 2*time.Hour {
		t.Fatalf("calibration = %v, want 2h", res.CalibrationOffset)
	}
	if got := confCounts(res)[match.Exact]; got != 6 {
		t.Fatalf("exact = %d, want 6 after calibration (%s)", got, res.Summary())
	}
}

func TestUnmatchedFileAndMissingFileWarnings(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaImage},
		{Time: base.Add(time.Hour), Type: export.MediaImage, OmitFromJSON: true},
		{Time: base.Add(2 * time.Hour), Type: export.MediaImage, OmitFile: true},
	}}
	res, w := scanSpec(t, spec, false)
	c := confCounts(res)
	if c[match.Exact] != 1 || c[match.Unmatched] != 1 {
		t.Fatalf("got %s, want 1 exact + 1 unmatched", res.Summary())
	}
	if !hasCode(w, report.FileNoEntry) {
		t.Error("missing FILE_NO_ENTRY warning")
	}
	if !hasCode(w, report.EntryNoFile) {
		t.Error("missing ENTRY_NO_FILE warning")
	}
}

func TestDegradedModeFolderWithFlattenedMtimes(t *testing.T) {
	spec := fixture.Spec{FlattenMtimes: true, Items: []fixture.Item{
		// Unique (day,type) buckets -> singleton positional matches.
		{Time: base, Type: export.MediaImage},
		{Time: base.Add(26 * time.Hour), Type: export.MediaImage},
		// Same-day pair: equal counts -> order-inferred.
		{Time: base.Add(50 * time.Hour), Type: export.MediaImage},
		{Time: base.Add(51 * time.Hour), Type: export.MediaImage},
	}}
	res, w := scanSpec(t, spec, true)
	if !res.Degraded {
		t.Fatal("expected degraded mode")
	}
	c := confCounts(res)
	if c[match.OrderInferred] != 4 {
		t.Fatalf("order-inferred = %d, want 4 (%s)", c[match.OrderInferred], res.Summary())
	}
	if !hasCode(w, report.DegradedMtime) {
		t.Error("missing DEGRADED_MTIME warning")
	}
	// Even in degraded mode, capture TIME comes from the JSON entry.
	for _, m := range res.Memories {
		if m.CaptureTime().Hour() == 12 && m.CaptureTime().Minute() == 0 {
			t.Errorf("%s: capture time fell back to noon; entry time should be used", m.Main.MemberPath)
		}
	}
}

func TestDegradedModeCountMismatchGoesAmbiguous(t *testing.T) {
	spec := fixture.Spec{FlattenMtimes: true, Items: []fixture.Item{
		{Time: base, Type: export.MediaImage},
		{Time: base.Add(time.Hour), Type: export.MediaImage},
		{Time: base.Add(2 * time.Hour), Type: export.MediaImage, OmitFromJSON: true},
	}}
	res, _ := scanSpec(t, spec, true)
	if !res.Degraded {
		t.Fatal("expected degraded mode")
	}
	c := confCounts(res)
	// Day has 2 entries, 3 files -> all files ambiguous, date-only.
	if c[match.Ambiguous] != 3 {
		t.Fatalf("ambiguous = %d, want 3 (%s)", c[match.Ambiguous], res.Summary())
	}
	for _, m := range res.Memories {
		if !m.DateOnly() {
			t.Errorf("%s should be date-only", m.Main.MemberPath)
		}
		if m.CaptureTime().Hour() != 12 {
			t.Errorf("date-only capture time should be noon UTC, got %v", m.CaptureTime())
		}
	}
}

func hasCode(w *report.Collector, code report.Code) bool {
	for _, warn := range w.Warnings {
		if warn.Code == code {
			return true
		}
	}
	return false
}
