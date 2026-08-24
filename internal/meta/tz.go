// Package meta plans metadata writes: GPS→timezone resolution and the exact
// exiftool tag arguments that make Google Photos, Apple Photos, and Immich
// recognize capture dates and locations.
package meta

import (
	"fmt"
	"sync"
	"time"

	"github.com/ringsaturn/tzf"
	_ "time/tzdata" // tz database independent of the OS (Windows, scratch containers)
)

// TZResolver maps GPS coordinates to IANA timezones, with a configured
// fallback for memories without GPS.
type TZResolver struct {
	finder   tzf.F
	fallback *time.Location

	mu    sync.Mutex
	cache map[string]*time.Location
}

// NewTZResolver builds the resolver. fallbackTZ is an IANA name ("UTC",
// "America/New_York"); empty means UTC.
func NewTZResolver(fallbackTZ string) (*TZResolver, error) {
	finder, err := tzf.NewDefaultFinder()
	if err != nil {
		return nil, fmt.Errorf("init timezone finder: %w", err)
	}
	fb := time.UTC
	if fallbackTZ != "" {
		fb, err = time.LoadLocation(fallbackTZ)
		if err != nil {
			return nil, fmt.Errorf("unknown fallback timezone %q: %w", fallbackTZ, err)
		}
	}
	return &TZResolver{finder: finder, fallback: fb, cache: map[string]*time.Location{}}, nil
}

// Fallback returns the configured no-GPS timezone.
func (r *TZResolver) Fallback() *time.Location { return r.fallback }

// Resolve returns the local timezone at (lat, lon), or the fallback when
// hasGPS is false or the point is unmapped (open ocean).
// The second return reports whether the fallback was used.
func (r *TZResolver) Resolve(lat, lon float64, hasGPS bool) (*time.Location, bool) {
	if !hasGPS {
		return r.fallback, true
	}
	name := r.finder.GetTimezoneName(lon, lat) // tzf takes lng first
	if name == "" {
		return r.fallback, true
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if loc, ok := r.cache[name]; ok {
		return loc, false
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return r.fallback, true
	}
	r.cache[name] = loc
	return loc, false
}
