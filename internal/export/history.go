// Package export parses Snapchat "Download My Data" memories_history.json.
package export

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// MediaType classifies a saved memory.
type MediaType int

const (
	MediaUnknown MediaType = iota
	MediaImage
	MediaVideo
)

func (t MediaType) String() string {
	switch t {
	case MediaImage:
		return "image"
	case MediaVideo:
		return "video"
	default:
		return "unknown"
	}
}

// Entry is one memory from memories_history.json. The export carries no
// filename or media-ID field, so entries are later joined to files by
// timestamp (see internal/match).
type Entry struct {
	// JSONIndex is the position in the "Saved Media" array. The array is
	// ordered newest-first, so a LOWER index means a NEWER memory; on
	// identical timestamps, descending index preserves chronological order.
	JSONIndex int
	Timestamp time.Time // capture time, always UTC
	Type      MediaType
	Lat, Lon  float64
	HasGPS    bool // false when Location was empty or 0.0, 0.0
}

// History is the parsed memories_history.json.
type History struct {
	Entries []Entry
}

type rawHistory struct {
	SavedMedia []rawEntry `json:"Saved Media"`
}

type rawEntry struct {
	Date             string `json:"Date"`
	MediaType        string `json:"Media Type"`
	Location         string `json:"Location"`
	DownloadLink     string `json:"Download Link"`
	MediaDownloadURL string `json:"Media Download Url"`
}

var locationRe = regexp.MustCompile(`(-?\d+(?:\.\d+)?),\s*(-?\d+(?:\.\d+)?)`)

// ParseHistory reads memories_history.json. Unparseable individual entries
// yield an error only for structural problems; per-entry oddities are
// preserved as zero-value fields so callers can warn instead of aborting.
func ParseHistory(r io.Reader) (*History, error) {
	var raw rawHistory
	dec := json.NewDecoder(r)
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse memories_history.json: %w", err)
	}
	if raw.SavedMedia == nil {
		return nil, fmt.Errorf(`parse memories_history.json: missing "Saved Media" array`)
	}
	h := &History{Entries: make([]Entry, 0, len(raw.SavedMedia))}
	for i, re := range raw.SavedMedia {
		e := Entry{JSONIndex: i, Type: parseMediaType(re.MediaType)}
		ts, err := ParseDate(re.Date)
		if err != nil {
			return nil, fmt.Errorf("entry %d: %w", i, err)
		}
		e.Timestamp = ts
		e.Lat, e.Lon, e.HasGPS = parseLocation(re.Location)
		h.Entries = append(h.Entries, e)
	}
	return h, nil
}

// ParseDate parses the export's "YYYY-MM-DD HH:MM:SS UTC" format.
func ParseDate(s string) (time.Time, error) {
	s = strings.TrimSpace(s)
	trimmed := strings.TrimSuffix(s, " UTC")
	ts, err := time.ParseInLocation("2006-01-02 15:04:05", trimmed, time.UTC)
	if err != nil {
		return time.Time{}, fmt.Errorf("unrecognized Date %q: %w", s, err)
	}
	return ts, nil
}

func parseMediaType(s string) MediaType {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "image", "photo": // "PHOTO" appears in pre-2021 exports
		return MediaImage
	case "video":
		return MediaVideo
	default:
		return MediaUnknown
	}
}

// parseLocation handles `Latitude, Longitude: 41.32, -105.57`, bare
// `41.32, -105.57`, and treats empty or 0,0 as no GPS.
func parseLocation(s string) (lat, lon float64, ok bool) {
	m := locationRe.FindStringSubmatch(s)
	if m == nil {
		return 0, 0, false
	}
	lat, err1 := strconv.ParseFloat(m[1], 64)
	lon, err2 := strconv.ParseFloat(m[2], 64)
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	if lat == 0 && lon == 0 {
		return 0, 0, false
	}
	if lat < -90 || lat > 90 || lon < -180 || lon > 180 {
		return 0, 0, false
	}
	return lat, lon, true
}
