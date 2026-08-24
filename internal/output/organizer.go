// Package output decides where finished files land and moves them there
// atomically with correct file times.
package output

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"time"
)

// Structure options for the output tree.
const (
	StructureFlat   = "flat"
	StructureYear   = "yyyy"
	StructureYearMo = "yyyy_mm"
)

// DefaultPattern names files by capture time plus a uuid fragment for
// uniqueness and traceability back to the export.
const DefaultPattern = "{yyyy}-{mm}-{dd}_{hh}-{min}-{ss}_{uuid8}"

// Organizer allocates unique relative output paths. Safe for concurrent use.
type Organizer struct {
	structure string
	pattern   string

	mu   sync.Mutex
	used map[string]bool
}

// NewOrganizer validates the structure/pattern and returns an allocator.
func NewOrganizer(structure, pattern string) (*Organizer, error) {
	switch structure {
	case "", StructureFlat:
		structure = StructureFlat
	case StructureYear, StructureYearMo:
	default:
		return nil, fmt.Errorf("unknown folder structure %q", structure)
	}
	if pattern == "" {
		pattern = DefaultPattern
	}
	return &Organizer{structure: structure, pattern: pattern, used: map[string]bool{}}, nil
}

// Reserve returns a unique relative path (forward slashes) for a file.
//   - t: capture time (used for both the name and the folder)
//   - uuid: the export's media uuid ({uuid8} = first 8 chars)
//   - variant: "" for the primary output, e.g. "clean" for the overlay-free
//     copy — appended as a suffix
//   - subdir: optional top-level bucket ("unmatched", "unprocessed"); normal
//     output uses ""
//   - ext: extension without dot
func (o *Organizer) Reserve(t time.Time, uuid, variant, subdir, ext string) string {
	name := o.pattern
	repl := strings.NewReplacer(
		"{yyyy}", t.Format("2006"),
		"{mm}", t.Format("01"),
		"{dd}", t.Format("02"),
		"{hh}", t.Format("15"),
		"{min}", t.Format("04"),
		"{ss}", t.Format("05"),
		"{uuid8}", first8(uuid),
	)
	name = repl.Replace(name)
	if variant != "" {
		name += "-" + variant
	}

	dir := ""
	switch o.structure {
	case StructureYear:
		dir = t.Format("2006")
	case StructureYearMo:
		dir = path.Join(t.Format("2006"), t.Format("01"))
	}
	if subdir != "" {
		dir = path.Join(subdir, dir)
	}

	o.mu.Lock()
	defer o.mu.Unlock()
	candidate := path.Join(dir, name+"."+ext)
	for seq := 1; o.used[candidate]; seq++ {
		candidate = path.Join(dir, fmt.Sprintf("%s_%d.%s", name, seq, ext))
	}
	o.used[candidate] = true
	return candidate
}

// MarkUsed registers an already-existing relative path (outputs from a
// previous run of a resumed job) so Reserve never hands the same name out
// again and overwrites finished work.
func (o *Organizer) MarkUsed(rel string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.used[rel] = true
}

func first8(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8]
}
