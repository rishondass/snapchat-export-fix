// Package match joins memories_history.json entries to media files.
//
// The export provides no filename or ID linkage, so the join is by capture
// timestamp: zip member mtimes equal the capture time at 2-second DOS
// resolution, the filename's date prefix is the UTC capture date, and
// chronological order disambiguates same-second collisions.
package match

import (
	"fmt"
	"sort"
	"time"

	"github.com/snapfix/snapfix/internal/export"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/report"
)

// Confidence grades how a memory's entry↔file association was made.
type Confidence int

const (
	// Exact: timestamp within ±2s with date-prefix and type agreement.
	Exact Confidence = iota
	// Loose: matched in the ±5s relaxation pass.
	Loose
	// OrderInferred: degraded mode, positional match within a same-count
	// (day, type) bucket — order is plausible but unproven.
	OrderInferred
	// Ambiguous: degraded mode leftover; only the capture DATE is trusted.
	Ambiguous
	// Unmatched: file has no JSON entry at all; only filename date known.
	Unmatched
)

func (c Confidence) String() string {
	switch c {
	case Exact:
		return "exact"
	case Loose:
		return "loose"
	case OrderInferred:
		return "order-inferred"
	case Ambiguous:
		return "ambiguous"
	case Unmatched:
		return "unmatched"
	default:
		return "unknown"
	}
}

// Memory is one output-producing media item: a main file, its optional
// overlay/thumbnail siblings, and the JSON entry it was matched to (if any).
type Memory struct {
	Entry      *export.Entry
	Main       ingest.MediaFile
	Overlay    *ingest.MediaFile
	Thumbnail  *ingest.MediaFile
	Confidence Confidence
}

// CaptureTime returns the best-known capture instant (UTC). For Ambiguous
// and Unmatched memories only the date is meaningful; noon UTC is used so a
// timezone shift in either direction cannot move the file across dates.
func (m *Memory) CaptureTime() time.Time {
	if m.Entry != nil && (m.Confidence == Exact || m.Confidence == Loose || m.Confidence == OrderInferred) {
		return m.Entry.Timestamp
	}
	d, err := time.ParseInLocation("2006-01-02", m.Main.DatePrefix, time.UTC)
	if err != nil {
		return time.Time{}
	}
	return d.Add(12 * time.Hour)
}

// DateOnly reports whether only the capture date (not time) is trustworthy.
func (m *Memory) DateOnly() bool {
	return m.Confidence == Ambiguous || m.Confidence == Unmatched
}

// GPS returns coordinates when the matched entry carries them.
func (m *Memory) GPS() (lat, lon float64, ok bool) {
	if m.Entry == nil || !m.Entry.HasGPS {
		return 0, 0, false
	}
	return m.Entry.Lat, m.Entry.Lon, true
}

// IsVideo reports whether the memory's main media is a video.
func (m *Memory) IsVideo() bool { return m.Main.IsVideo() }

// Result is the outcome of matching one job's inputs.
type Result struct {
	Memories []*Memory
	// Degraded is true when file mtimes were unusable (pre-extracted folder)
	// and positional per-day matching was used.
	Degraded bool
	// CalibrationOffset was subtracted from every file mtime before
	// comparison (non-zero for archives written with local-time DOS stamps).
	CalibrationOffset time.Duration
}

const (
	exactTolerance = 2 * time.Second
	looseTolerance = 5 * time.Second
)

// Match joins entries to main files and attaches overlay/thumbnail siblings.
// Emitted warnings go to w.
func Match(entries []export.Entry, files []ingest.MediaFile, w *report.Collector) *Result {
	mains, overlays, thumbs := splitRoles(files)
	res := &Result{}

	// Attach siblings by (date prefix, uuid) — the only exact join available.
	overlayByKey := indexByKey(overlays)
	thumbByKey := indexByKey(thumbs)
	mainKeys := make(map[string]bool, len(mains))
	for i := range mains {
		mainKeys[siblingKey(mains[i])] = true
	}
	for key, ov := range overlayByKey {
		if !mainKeys[key] {
			w.Add(report.OrphanOverlay, report.SevWarn, ov.MemberPath,
				"overlay has no matching -main file")
		}
	}

	memories := make([]*Memory, len(mains))
	for i := range mains {
		mem := &Memory{Main: mains[i], Confidence: Unmatched}
		key := siblingKey(mains[i])
		if ov, ok := overlayByKey[key]; ok {
			o := ov
			mem.Overlay = &o
		}
		if th, ok := thumbByKey[key]; ok {
			t := th
			mem.Thumbnail = &t
		}
		memories[i] = mem
	}

	// Sort entries chronologically. The JSON array is newest-first, so on
	// equal timestamps a HIGHER index is OLDER: ascending ts, descending idx.
	entOrder := make([]int, len(entries))
	for i := range entOrder {
		entOrder[i] = i
	}
	sort.SliceStable(entOrder, func(a, b int) bool {
		ea, eb := entries[entOrder[a]], entries[entOrder[b]]
		if !ea.Timestamp.Equal(eb.Timestamp) {
			return ea.Timestamp.Before(eb.Timestamp)
		}
		return ea.JSONIndex > eb.JSONIndex
	})

	res.CalibrationOffset = calibrate(entries, memories)

	if isDegraded(memories, res.CalibrationOffset) {
		res.Degraded = true
		w.Add(report.DegradedMtime, report.SevWarn, "",
			"file modification times do not carry capture times (pre-extracted input?); falling back to per-day positional matching — re-select the original export zips for exact matching")
		matchDegraded(entries, entOrder, memories, w)
	} else {
		matchByTimestamp(entries, entOrder, memories, res.CalibrationOffset, w)
	}

	for _, mem := range memories {
		if mem.Confidence == Unmatched {
			w.Add(report.FileNoEntry, report.SevWarn, mem.Main.MemberPath,
				"media file has no memories_history.json entry; only the filename date is known")
		}
		if mem.Entry != nil && !mem.Entry.HasGPS {
			w.Add(report.GPSMissing, report.SevInfo, mem.Main.MemberPath,
				"no GPS recorded for this memory")
		}
	}

	// Stable output order: capture time, then member path.
	sort.SliceStable(memories, func(a, b int) bool {
		ta, tb := memories[a].CaptureTime(), memories[b].CaptureTime()
		if !ta.Equal(tb) {
			return ta.Before(tb)
		}
		return memories[a].Main.MemberPath < memories[b].Main.MemberPath
	})
	res.Memories = memories
	return res
}

func splitRoles(files []ingest.MediaFile) (mains, overlays, thumbs []ingest.MediaFile) {
	for _, f := range files {
		switch f.Role {
		case ingest.RoleMain:
			mains = append(mains, f)
		case ingest.RoleOverlay:
			overlays = append(overlays, f)
		case ingest.RoleThumbnail:
			thumbs = append(thumbs, f)
		}
	}
	return
}

func siblingKey(f ingest.MediaFile) string { return f.DatePrefix + "_" + f.UUID }

func indexByKey(files []ingest.MediaFile) map[string]ingest.MediaFile {
	m := make(map[string]ingest.MediaFile, len(files))
	for _, f := range files {
		m[siblingKey(f)] = f
	}
	return m
}

// typeCompatible checks entry media type against the file's extension class.
func typeCompatible(e *export.Entry, f *ingest.MediaFile) bool {
	switch e.Type {
	case export.MediaImage:
		return f.IsImage()
	case export.MediaVideo:
		return f.IsVideo()
	default:
		return true
	}
}

// calibrate finds the modal whole-hour offset between file mtimes and their
// nearest entry timestamps. DOS zip timestamps are zone-less; Snapchat writes
// UTC (offset 0), but a re-zipped archive on a local-time machine shifts all
// mtimes by a whole number of hours. Returns the offset to SUBTRACT from
// mtimes.
func calibrate(entries []export.Entry, memories []*Memory) time.Duration {
	if len(entries) == 0 || len(memories) == 0 {
		return 0
	}
	ts := make([]int64, 0, len(entries))
	for i := range entries {
		ts = append(ts, entries[i].Timestamp.Unix())
	}
	sort.Slice(ts, func(a, b int) bool { return ts[a] < ts[b] })

	votes := make(map[int64]int)
	const maxSample = 512
	step := len(memories)/maxSample + 1
	for i := 0; i < len(memories); i += step {
		mt := memories[i].Main.ModTime.Unix()
		nearest := nearestTS(ts, mt)
		delta := mt - nearest
		hours := (delta + signAdjust(delta)) / 3600
		// Only count clean shifts: within tolerance of a whole hour.
		rem := delta - hours*3600
		if rem < -30 || rem > 30 {
			continue
		}
		votes[hours]++
	}
	var best int64
	bestN := 0
	for h, n := range votes {
		if n > bestN || (n == bestN && absI64(h) < absI64(best)) {
			best, bestN = h, n
		}
	}
	if bestN == 0 {
		return 0
	}
	return time.Duration(best) * time.Hour
}

func signAdjust(d int64) int64 {
	if d >= 0 {
		return 1800
	}
	return -1800
}

func absI64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func nearestTS(sorted []int64, v int64) int64 {
	i := sort.Search(len(sorted), func(i int) bool { return sorted[i] >= v })
	if i == 0 {
		return sorted[0]
	}
	if i == len(sorted) {
		return sorted[len(sorted)-1]
	}
	if v-sorted[i-1] <= sorted[i]-v {
		return sorted[i-1]
	}
	return sorted[i]
}

// isDegraded reports whether mtimes are unusable: fewer than half of the
// main files have a (calibrated) mtime on the same UTC date as their
// filename's date prefix.
func isDegraded(memories []*Memory, offset time.Duration) bool {
	if len(memories) == 0 {
		return false
	}
	good := 0
	for _, m := range memories {
		mt := m.Main.ModTime.Add(-offset)
		if mt.UTC().Format("2006-01-02") == m.Main.DatePrefix {
			good++
		}
	}
	return good*2 < len(memories)
}

// matchByTimestamp performs the primary two-pass tolerance assignment.
func matchByTimestamp(entries []export.Entry, entOrder []int, memories []*Memory, offset time.Duration, w *report.Collector) {
	// Files sorted by calibrated mtime then name for positional tie-breaks.
	fileOrder := make([]int, len(memories))
	for i := range fileOrder {
		fileOrder[i] = i
	}
	mtime := func(fi int) time.Time { return memories[fi].Main.ModTime.Add(-offset) }
	sort.SliceStable(fileOrder, func(a, b int) bool {
		ta, tb := mtime(fileOrder[a]), mtime(fileOrder[b])
		if !ta.Equal(tb) {
			return ta.Before(tb)
		}
		return memories[fileOrder[a]].Main.MemberPath < memories[fileOrder[b]].Main.MemberPath
	})

	entryUsed := make([]bool, len(entries))
	for _, pass := range []struct {
		tol  time.Duration
		conf Confidence
	}{{exactTolerance, Exact}, {looseTolerance, Loose}} {
		lo := 0
		for _, ei := range entOrder {
			if entryUsed[ei] {
				continue
			}
			e := &entries[ei]
			// Advance the window past files that are already assigned or too
			// old to match this or any later entry (entries are visited in
			// ascending timestamp order).
			for lo < len(fileOrder) {
				mem := memories[fileOrder[lo]]
				if mem.Confidence == Unmatched && !mtime(fileOrder[lo]).Before(e.Timestamp.Add(-looseTolerance)) {
					break
				}
				lo++
			}
			for fj := lo; fj < len(fileOrder); fj++ {
				mem := memories[fileOrder[fj]]
				ft := mtime(fileOrder[fj])
				if ft.After(e.Timestamp.Add(pass.tol)) {
					break
				}
				if mem.Confidence != Unmatched {
					continue
				}
				if ft.Before(e.Timestamp.Add(-pass.tol)) {
					continue
				}
				if mem.Main.DatePrefix != e.Timestamp.UTC().Format("2006-01-02") {
					continue
				}
				if !typeCompatible(e, &mem.Main) {
					continue
				}
				mem.Entry = e
				mem.Confidence = pass.conf
				entryUsed[ei] = true
				if pass.conf == Loose {
					w.Add(report.LooseMatch, report.SevInfo, mem.Main.MemberPath,
						"matched to JSON entry at relaxed ±5s tolerance")
				}
				break
			}
		}
	}

	for _, ei := range entOrder {
		if !entryUsed[ei] {
			e := entries[ei]
			w.Add(report.EntryNoFile, report.SevInfo,
				e.Timestamp.Format("2006-01-02 15:04:05"),
				"JSON entry (%s) has no media file in the provided sources", e.Type)
		}
	}
}

// matchDegraded assigns per (UTC day, type-class) bucket when mtimes are
// unusable. Equal-count buckets match positionally (OrderInferred); others
// match only when unambiguous (single entry + single file), everything else
// stays date-only (Ambiguous).
func matchDegraded(entries []export.Entry, entOrder []int, memories []*Memory, w *report.Collector) {
	type key struct {
		day     string
		isVideo bool
	}
	entBuckets := make(map[key][]int)
	for _, ei := range entOrder { // already chronological
		e := entries[ei]
		if e.Type == export.MediaUnknown {
			continue // cannot bucket without a type; leaves entry unmatched
		}
		k := key{e.Timestamp.UTC().Format("2006-01-02"), e.Type == export.MediaVideo}
		entBuckets[k] = append(entBuckets[k], ei)
	}
	memBuckets := make(map[key][]*Memory)
	for _, m := range memories {
		k := key{m.Main.DatePrefix, m.Main.IsVideo()}
		memBuckets[k] = append(memBuckets[k], m)
	}
	for k, mems := range memBuckets {
		// Positional order within a day: filename (uuid) — arbitrary but
		// deterministic; flagged OrderInferred accordingly.
		sort.Slice(mems, func(a, b int) bool { return mems[a].Main.MemberPath < mems[b].Main.MemberPath })
		ents := entBuckets[k]
		switch {
		case len(ents) == len(mems):
			for i := range mems {
				mems[i].Entry = &entries[ents[i]]
				mems[i].Confidence = OrderInferred
			}
			if len(mems) > 1 {
				w.Add(report.AmbiguousMatch, report.SevWarn, k.day,
					"%d same-day items matched positionally (order inferred, not proven)", len(mems))
			}
		case len(ents) == 1 && len(mems) == 1:
			mems[0].Entry = &entries[ents[0]]
			mems[0].Confidence = OrderInferred
		default:
			for _, m := range mems {
				m.Confidence = Ambiguous
			}
			w.Add(report.AmbiguousMatch, report.SevWarn, k.day,
				"day has %d entries but %d files; capture dates kept, times dropped", len(ents), len(mems))
		}
	}
}

// Summary renders per-confidence counts for reports.
func (r *Result) Summary() string {
	counts := make(map[Confidence]int)
	for _, m := range r.Memories {
		counts[m.Confidence]++
	}
	return fmt.Sprintf("exact=%d loose=%d order-inferred=%d ambiguous=%d unmatched=%d",
		counts[Exact], counts[Loose], counts[OrderInferred], counts[Ambiguous], counts[Unmatched])
}
