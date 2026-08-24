package export

import (
	"strings"
	"testing"
	"time"
)

func TestParseHistory(t *testing.T) {
	src := `{
	  "Saved Media": [
	    {"Date": "2026-05-13 05:03:26 UTC", "Media Type": "Video", "Location": "Latitude, Longitude: 41.322487, -105.57241", "Download Link": "", "Media Download Url": ""},
	    {"Date": "2020-01-02 10:20:30 UTC", "Media Type": "PHOTO", "Location": ""},
	    {"Date": "2019-07-04 00:00:00 UTC", "Media Type": "Image", "Location": "Latitude, Longitude: 0.0, 0.0"}
	  ]
	}`
	h, err := ParseHistory(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(h.Entries) != 3 {
		t.Fatalf("want 3 entries, got %d", len(h.Entries))
	}

	e0 := h.Entries[0]
	want := time.Date(2026, 5, 13, 5, 3, 26, 0, time.UTC)
	if !e0.Timestamp.Equal(want) {
		t.Errorf("timestamp = %v, want %v", e0.Timestamp, want)
	}
	if e0.Type != MediaVideo {
		t.Errorf("type = %v, want video", e0.Type)
	}
	if !e0.HasGPS || e0.Lat != 41.322487 || e0.Lon != -105.57241 {
		t.Errorf("gps = %v %v %v", e0.Lat, e0.Lon, e0.HasGPS)
	}

	if h.Entries[1].Type != MediaImage {
		t.Errorf("legacy PHOTO should parse as image, got %v", h.Entries[1].Type)
	}
	if h.Entries[1].HasGPS {
		t.Error("empty location should have no GPS")
	}
	if h.Entries[2].HasGPS {
		t.Error("0,0 location should count as no GPS")
	}
}

func TestParseHistoryMissingArray(t *testing.T) {
	if _, err := ParseHistory(strings.NewReader(`{}`)); err == nil {
		t.Fatal("want error for missing Saved Media")
	}
}

func TestParseDateRejectsGarbage(t *testing.T) {
	if _, err := ParseDate("yesterday"); err == nil {
		t.Fatal("want error")
	}
}
