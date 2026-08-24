package group_test

import (
	"context"
	"testing"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/fixture"
	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/report"
)

var base = time.Date(2025, 8, 1, 9, 30, 0, 0, time.UTC)

func matchSpec(t *testing.T, spec fixture.Spec) (*match.Result, *report.Collector) {
	t.Helper()
	dir := t.TempDir()
	paths, err := fixture.GenerateZips(dir, spec)
	if err != nil {
		t.Fatal(err)
	}
	res, err := ingest.Scan(context.Background(), paths)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(res.Close)
	var w report.Collector
	return match.Match(res.History.Entries, res.Files, &w), &w
}

func TestMultiSnapGrouping(t *testing.T) {
	spec := fixture.Spec{}
	spec.MultiSnap(base, 4, 10*time.Second, 34.05, -118.24)
	// A lone video an hour later must not join.
	spec.Items = append(spec.Items, fixture.Item{
		Time: base.Add(time.Hour), Type: export.MediaVideo, Lat: 34.05, Lon: -118.24, HasGPS: true,
	})
	res, w := matchSpec(t, spec)
	groups := group.Segments(res.Memories, group.DefaultGap, res.Degraded, w)

	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	g := groups[0]
	if len(g.Memories) != 4 {
		t.Fatalf("segments = %d, want 4", len(g.Memories))
	}
	if g.Uncertain {
		t.Error("GPS-confirmed group should not be uncertain")
	}
	for i := 1; i < len(g.Memories); i++ {
		if g.Memories[i].CaptureTime().Before(g.Memories[i-1].CaptureTime()) {
			t.Error("segments out of order")
		}
	}
	if !g.CaptureTime().Equal(base) {
		t.Errorf("group capture time = %v, want %v", g.CaptureTime(), base)
	}
}

func TestGapBoundarySplits(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaVideo},
		{Time: base.Add(11 * time.Second), Type: export.MediaVideo}, // beyond 10s gap
	}}
	res, w := matchSpec(t, spec)
	groups := group.Segments(res.Memories, group.DefaultGap, res.Degraded, w)
	if len(groups) != 0 {
		t.Fatalf("groups = %d, want 0 (11s gap must split)", len(groups))
	}
}

func TestGPSMismatchSplitsGroup(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaVideo, Lat: 34.05, Lon: -118.24, HasGPS: true},
		{Time: base.Add(8 * time.Second), Type: export.MediaVideo, Lat: 40.71, Lon: -74.00, HasGPS: true},
	}}
	res, w := matchSpec(t, spec)
	groups := group.Segments(res.Memories, group.DefaultGap, res.Degraded, w)
	if len(groups) != 0 {
		t.Fatalf("groups = %d, want 0 (different GPS must split)", len(groups))
	}
}

func TestNoGPSGroupIsUncertain(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaVideo},
		{Time: base.Add(9 * time.Second), Type: export.MediaVideo},
	}}
	res, w := matchSpec(t, spec)
	groups := group.Segments(res.Memories, group.DefaultGap, res.Degraded, w)
	if len(groups) != 1 {
		t.Fatalf("groups = %d, want 1", len(groups))
	}
	if !groups[0].Uncertain {
		t.Error("group without GPS confirmation must be uncertain")
	}
	found := false
	for _, warn := range w.Warnings {
		if warn.Code == report.SegmentGroupUncertain {
			found = true
		}
	}
	if !found {
		t.Error("missing SEGMENT_GROUP_UNCERTAIN warning")
	}
}

func TestImagesNeverGroup(t *testing.T) {
	spec := fixture.Spec{Items: []fixture.Item{
		{Time: base, Type: export.MediaImage},
		{Time: base.Add(5 * time.Second), Type: export.MediaImage},
	}}
	res, w := matchSpec(t, spec)
	groups := group.Segments(res.Memories, group.DefaultGap, res.Degraded, w)
	if len(groups) != 0 {
		t.Fatalf("groups = %d, want 0 for images", len(groups))
	}
}
