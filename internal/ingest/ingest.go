// Package ingest abstracts the two input shapes — export zips and
// pre-extracted folders — behind one Source interface. Zips are never fully
// extracted: listing reads only the central directory, and members are
// streamed out per work unit.
package ingest

import (
	"context"
	"io"
	"regexp"
	"strings"
	"time"
)

// Role is the media file's role within one memory.
type Role int

const (
	RoleMain Role = iota
	RoleOverlay
	RoleThumbnail
)

func (r Role) String() string {
	switch r {
	case RoleMain:
		return "main"
	case RoleOverlay:
		return "overlay"
	case RoleThumbnail:
		return "thumbnail"
	default:
		return "unknown"
	}
}

// MediaFile is one media member found in a source's memories/ folder.
type MediaFile struct {
	SourceID   string
	MemberPath string    // path inside the source (zip member name or relative file path)
	UUID       string    // the <uuid> between the date prefix and the role suffix
	DatePrefix string    // "YYYY-MM-DD" from the filename (UTC capture date)
	Role       Role
	Ext        string    // lowercase, without dot
	Size       int64
	ModTime    time.Time // zip member mtime ≈ capture time (2s DOS resolution)
}

// IsVideo reports whether the extension is a video container.
func (m *MediaFile) IsVideo() bool {
	switch m.Ext {
	case "mp4", "mov", "m4v", "webm", "mkv", "avi":
		return true
	}
	return false
}

// IsImage reports whether the extension is an image format.
func (m *MediaFile) IsImage() bool {
	switch m.Ext {
	case "jpg", "jpeg", "png", "webp", "gif", "heic":
		return true
	}
	return false
}

// Source is a single input container (one zip or one folder).
type Source interface {
	// ID uniquely identifies the source within a job (its path).
	ID() string
	// List returns all recognized media files. Metadata only — no data read.
	List(ctx context.Context) ([]MediaFile, error)
	// OpenMember streams one member's bytes.
	OpenMember(ctx context.Context, memberPath string) (io.ReadCloser, error)
	// HistoryJSON streams json/memories_history.json if this source has it,
	// else returns nil (not an error).
	HistoryJSON(ctx context.Context) (io.ReadCloser, error)
	// Fingerprint changes when the source content changes; used to refuse
	// resuming a job whose inputs were swapped.
	Fingerprint() (string, error)
	Close() error
}

// mediaNameRe matches `YYYY-MM-DD_<uuid>-main.<ext>` and its overlay and
// thumbnail siblings. Some export eras used `_overlay` instead of `-overlay`,
// so both separators are accepted.
var mediaNameRe = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})_(.+?)[-_](main|overlay|thumbnail)\.([A-Za-z0-9]+)$`)

// ParseMediaName parses a base filename (no directories) into its parts.
// ok is false for files that are not memory media (e.g. index.html).
func ParseMediaName(base string) (datePrefix, uuid string, role Role, ext string, ok bool) {
	m := mediaNameRe.FindStringSubmatch(base)
	if m == nil {
		return "", "", 0, "", false
	}
	switch m[3] {
	case "main":
		role = RoleMain
	case "overlay":
		role = RoleOverlay
	case "thumbnail":
		role = RoleThumbnail
	}
	return m[1], m[2], role, strings.ToLower(m[4]), true
}

// isMemoriesMember reports whether a member path lives under a memories/
// directory (any nesting, e.g. "memories/x.jpg" or "mydata~123/memories/x.jpg").
func isMemoriesMember(memberPath string) bool {
	p := strings.ReplaceAll(memberPath, "\\", "/")
	for _, seg := range strings.Split(p, "/") {
		if seg == "memories" {
			return true
		}
	}
	return false
}

// historyMemberPath returns true when the member is memories_history.json
// under a json/ directory (or at the root, defensively).
func isHistoryMember(memberPath string) bool {
	p := strings.ToLower(strings.ReplaceAll(memberPath, "\\", "/"))
	return strings.HasSuffix(p, "memories_history.json")
}
