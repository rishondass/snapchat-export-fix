// Package group detects Multi-Snap recordings that Snapchat exported as
// separate ~10-second clips and groups them for concatenation.
//
// Segments carry no explicit linkage (different UUIDs, separate JSON
// entries), so grouping is heuristic: consecutive videos whose capture
// timestamps are within a small gap — confirmed by identical GPS when both
// sides have it — belong to one recording.
package group

import (
	"math"
	"time"

	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/report"
)

// DefaultGap is the proven Multi-Snap segment spacing threshold.
const DefaultGap = 10 * time.Second

// gpsEpsilonDeg: segments of one recording report the same coordinates;
// allow a hair of float noise.
const gpsEpsilonDeg = 0.0005

// Group is an ordered run of video memories treated as one recording.
type Group struct {
	ID int
	// Memories in playback order (ascending capture time).
	Memories []*match.Memory
	// Uncertain marks groups formed without GPS confirmation or from
	// degraded-confidence matches; the UI lets users disable these.
	Uncertain bool
}

// CaptureTime is the group's capture instant: the earliest segment's.
func (g *Group) CaptureTime() time.Time { return g.Memories[0].CaptureTime() }

// GPS returns the earliest segment's coordinates.
func (g *Group) GPS() (lat, lon float64, ok bool) { return g.Memories[0].GPS() }

// Segments finds multi-snap groups among the given memories (which must be
// in ascending capture-time order, as produced by match.Match). Only groups
// with 2+ segments are returned; single videos are not groups.
func Segments(memories []*match.Memory, gap time.Duration, degraded bool, w *report.Collector) []*Group {
	if gap <= 0 {
		gap = DefaultGap
	}
	var groups []*Group
	var run []*match.Memory

	flush := func() {
		if len(run) >= 2 {
			g := &Group{ID: len(groups) + 1, Memories: run}
			g.Uncertain = degraded || !gpsConfirmed(run)
			if g.Uncertain {
				reason := "no GPS confirmation"
				if degraded {
					reason = "matching ran in degraded mode"
				}
				w.Add(report.SegmentGroupUncertain, report.SevWarn,
					g.Memories[0].Main.MemberPath,
					"segment group of %d clips is heuristic (%s); review before merging", len(run), reason)
			}
			groups = append(groups, g)
		}
		run = nil
	}

	for _, m := range memories {
		if !m.IsVideo() || m.DateOnly() {
			// Date-only items have no usable time; never group them.
			flush()
			continue
		}
		if len(run) == 0 {
			run = []*match.Memory{m}
			continue
		}
		prev := run[len(run)-1]
		delta := m.CaptureTime().Sub(prev.CaptureTime())
		if delta >= 0 && delta <= gap && gpsCompatible(prev, m) {
			run = append(run, m)
			continue
		}
		flush()
		run = []*match.Memory{m}
	}
	flush()
	return groups
}

// gpsCompatible: when BOTH segments carry GPS, they must agree; if either
// lacks GPS the timestamp heuristic stands alone.
func gpsCompatible(a, b *match.Memory) bool {
	alat, alon, aok := a.GPS()
	blat, blon, bok := b.GPS()
	if !aok || !bok {
		return true
	}
	return math.Abs(alat-blat) <= gpsEpsilonDeg && math.Abs(alon-blon) <= gpsEpsilonDeg
}

// gpsConfirmed: every adjacent pair had GPS on both sides and agreed.
func gpsConfirmed(run []*match.Memory) bool {
	for i := 1; i < len(run); i++ {
		_, _, aok := run[i-1].GPS()
		_, _, bok := run[i].GPS()
		if !aok || !bok {
			return false
		}
	}
	return true
}
