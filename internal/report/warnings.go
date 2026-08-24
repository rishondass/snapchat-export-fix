// Package report defines the typed warning codes surfaced to users.
package report

import "fmt"

// Code identifies a warning class. Codes are stable API: the frontend and
// docs reference them by name.
type Code string

const (
	EntryNoFile           Code = "ENTRY_NO_FILE"
	FileNoEntry           Code = "FILE_NO_ENTRY"
	AmbiguousMatch        Code = "AMBIGUOUS_MATCH"
	LooseMatch            Code = "LOOSE_MATCH"
	DegradedMtime         Code = "DEGRADED_MTIME"
	UnreadableFile        Code = "UNREADABLE_FILE"
	CodecMismatchReencode Code = "CODEC_MISMATCH_REENCODE"
	OverlayDimMismatch    Code = "OVERLAY_DIM_MISMATCH"
	OrientationSuspect    Code = "ORIENTATION_SUSPECT"
	GPSMissing            Code = "GPS_MISSING"
	SegmentGroupUncertain Code = "SEGMENT_GROUP_UNCERTAIN"
	TZFallbackUsed        Code = "TZ_FALLBACK_USED"
	HWAccelFallback       Code = "HWACCEL_FALLBACK"
	OrphanOverlay         Code = "ORPHAN_OVERLAY"
	MetadataWriteFailed   Code = "METADATA_WRITE_FAILED"
)

// Severity ranks a warning.
type Severity int

const (
	SevInfo Severity = iota
	SevWarn
	SevError
)

func (s Severity) String() string {
	switch s {
	case SevInfo:
		return "info"
	case SevWarn:
		return "warn"
	case SevError:
		return "error"
	default:
		return "unknown"
	}
}

// Warning is one user-facing diagnostic tied to a job and optionally a unit.
type Warning struct {
	Code     Code     `json:"code"`
	Severity Severity `json:"severity"`
	Message  string   `json:"message"`
	// Subject names what the warning is about (a member path, an entry
	// timestamp, a group id) so rows are actionable without unit linkage.
	Subject string `json:"subject,omitempty"`
	UnitID  int64  `json:"unitId,omitempty"`
}

func (w Warning) String() string {
	return fmt.Sprintf("[%s] %s: %s (%s)", w.Severity, w.Code, w.Message, w.Subject)
}

// Collector accumulates warnings; safe for single-goroutine planning use.
// The executor uses the store-backed sink instead.
type Collector struct {
	Warnings []Warning
}

func (c *Collector) Add(code Code, sev Severity, subject, format string, args ...any) {
	c.Warnings = append(c.Warnings, Warning{
		Code:     code,
		Severity: sev,
		Subject:  subject,
		Message:  fmt.Sprintf(format, args...),
	})
}

// CountBySeverity returns how many warnings exist at each severity.
func (c *Collector) CountBySeverity() map[Severity]int {
	m := make(map[Severity]int)
	for _, w := range c.Warnings {
		m[w.Severity]++
	}
	return m
}
