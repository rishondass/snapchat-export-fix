// Package pipeline executes the repair plan: extract → verify → merge
// segments → composite overlays → write metadata → finalize, with bounded
// parallelism.
package pipeline

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"golang.org/x/sync/errgroup"
	"golang.org/x/sync/semaphore"

	"github.com/snapfix/snapfix/internal/group"
	"github.com/snapfix/snapfix/internal/ingest"
	"github.com/snapfix/snapfix/internal/match"
	"github.com/snapfix/snapfix/internal/meta"
	"github.com/snapfix/snapfix/internal/output"
	"github.com/snapfix/snapfix/internal/plan"
	"github.com/snapfix/snapfix/internal/report"
	"github.com/snapfix/snapfix/internal/tools"
)

// Overlay handling modes (chosen by the user at import).
const (
	OverlayBurnKeepClean = "burnin_keep_clean"
	OverlayBurnOnly      = "burnin_only"
	OverlayCleanOnly     = "clean_only"
)

// Options configures one run.
type Options struct {
	OutDir      string `json:"outDir"`
	TempDir     string `json:"tempDir,omitempty"`     // "" = OS temp
	FallbackTZ  string `json:"fallbackTz,omitempty"`  // IANA name for memories without GPS
	Workers     int    `json:"workers,omitempty"`     // 0 = min(16, 2×NumCPU)
	ExifWorkers int    `json:"exifWorkers,omitempty"` // 0 = 3
	Structure   string `json:"folderStructure,omitempty"`
	Pattern     string `json:"filenamePattern,omitempty"`

	OverlayMode   string `json:"overlayMode,omitempty"` // Overlay* constants
	MergeSegments bool   `json:"mergeSegments"`
	GapSeconds    int    `json:"gapSeconds,omitempty"` // multi-snap window; 0 = 10

	// Compression sliders (plan.Lossless when unset).
	VideoCompression plan.Level `json:"videoCompression,omitempty"`
	ImageCompression plan.Level `json:"imageCompression,omitempty"`

	// HWAccel: "auto" (default) probes for a working GPU encoder, "none"
	// forces CPU, or a vendor name (nvenc|qsv|vaapi|amf|videotoolbox).
	HWAccel string `json:"hwaccel,omitempty"`
	// GPUSessions bounds concurrent GPU encodes; 0 = vendor default.
	GPUSessions int `json:"gpuSessions,omitempty"`
	// EncodeCPUSlots bounds concurrent CPU encodes; 0 = max(1, NumCPU/2).
	EncodeCPUSlots int `json:"encodeCpuSlots,omitempty"`
	// MaxTempBytes bounds total scratch space held by in-flight units;
	// 0 = 20 GiB. Oversized units clamp to the budget and run alone.
	MaxTempBytes int64 `json:"maxTempBytes,omitempty"`
}

func (o *Options) defaults() {
	if o.Workers <= 0 {
		o.Workers = min(16, 2*runtime.NumCPU())
	}
	if o.ExifWorkers <= 0 {
		o.ExifWorkers = 3
	}
	if o.OverlayMode == "" {
		o.OverlayMode = OverlayBurnKeepClean
	}
	if o.VideoCompression == "" {
		o.VideoCompression = plan.Lossless
	}
	if o.ImageCompression == "" {
		o.ImageCompression = plan.Lossless
	}
	if o.HWAccel == "" {
		o.HWAccel = "auto"
	}
	if o.EncodeCPUSlots <= 0 {
		o.EncodeCPUSlots = max(1, runtime.NumCPU()/2)
	}
	if o.MaxTempBytes <= 0 {
		o.MaxTempBytes = 20 << 30
	}
}

func (o *Options) burnOverlays() bool { return o.OverlayMode != OverlayCleanOnly }
func (o *Options) keepClean() bool    { return o.OverlayMode != OverlayBurnOnly }

// Stats counts unit outcomes.
type Stats struct {
	Done    atomic.Int64
	Failed  atomic.Int64
	Skipped atomic.Int64
}

// warnSink receives warnings from worker goroutines; implementations must
// be safe for concurrent use.
type warnSink interface {
	Add(code report.Code, sev report.Severity, subject, format string, args ...any)
}

// WarnSink is the exported alias for engine implementations.
type WarnSink = warnSink

// safeCollector makes report.Collector usable from worker goroutines.
type safeCollector struct {
	mu sync.Mutex
	c  *report.Collector
}

func (s *safeCollector) Add(code report.Code, sev report.Severity, subject, format string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.c.Add(code, sev, subject, format, args...)
}

// Session is a fully initialized processing context: tools detected, pools
// warmed, GPU probed, temp space allocated. It processes Units.
type Session struct {
	ex      *executor
	cleanup []func()
	// HW describes the probed hardware encoder, nil when CPU-only.
	HW *tools.HWAccel
}

// NewSession validates options and prepares everything needed to process
// units. Call Close when done.
func NewSession(ctx context.Context, scan *ingest.ScanResult, mres *match.Result, groups []*group.Group, opts Options, sink WarnSink) (*Session, error) {
	opts.defaults()
	switch opts.OverlayMode {
	case OverlayBurnKeepClean, OverlayBurnOnly, OverlayCleanOnly:
	default:
		return nil, fmt.Errorf("unknown overlay mode %q", opts.OverlayMode)
	}

	toolPaths := tools.Detect("")
	if toolPaths.ExifTool == "" {
		return nil, fmt.Errorf("exiftool not found — %s", tools.InstallHint(tools.ExifTool))
	}
	needsFFmpeg := opts.MergeSegments && len(groups) > 0
	for _, m := range mres.Memories {
		if m.IsVideo() && (plan.ForcesVideoReencode(opts.VideoCompression) ||
			(opts.burnOverlays() && m.Overlay != nil)) {
			needsFFmpeg = true
			break
		}
	}
	if needsFFmpeg && (toolPaths.FFmpeg == "" || toolPaths.FFprobe == "") {
		return nil, fmt.Errorf("ffmpeg/ffprobe required for segment merging, video overlays, and compression — %s", tools.InstallHint(tools.FFmpeg))
	}

	s := &Session{}
	fail := func(err error) (*Session, error) {
		s.Close()
		return nil, err
	}

	pool, err := tools.NewExifPool(toolPaths.ExifTool, opts.ExifWorkers)
	if err != nil {
		return fail(err)
	}
	s.cleanup = append(s.cleanup, pool.Close)
	if v, err := pool.Version(ctx); err != nil {
		return fail(fmt.Errorf("exiftool health check failed: %w", err))
	} else {
		slog.Info("exiftool ready", "version", v, "workers", opts.ExifWorkers)
	}

	tz, err := meta.NewTZResolver(opts.FallbackTZ)
	if err != nil {
		return fail(err)
	}
	org, err := output.NewOrganizer(opts.Structure, opts.Pattern)
	if err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return fail(err)
	}
	tempRoot, err := os.MkdirTemp(opts.TempDir, "snapfix-")
	if err != nil {
		return fail(err)
	}
	s.cleanup = append(s.cleanup, func() { os.RemoveAll(tempRoot) })

	var hw *tools.HWAccel
	if needsFFmpeg && opts.HWAccel != "none" {
		prefer := tools.HWVendor("")
		if opts.HWAccel != "auto" {
			prefer = tools.HWVendor(opts.HWAccel)
		}
		hw = tools.ProbeHWAccel(ctx, toolPaths.FFmpeg, prefer)
		if hw == nil {
			if prefer != "" {
				sink.Add(report.HWAccelFallback, report.SevWarn, string(prefer),
					"requested hardware encoder unavailable; using CPU")
			}
			slog.Info("encoding on CPU (no working hardware encoder)")
		}
	}
	s.HW = hw

	srcByID := make(map[string]ingest.Source, len(scan.Sources))
	for _, src := range scan.Sources {
		srcByID[src.ID()] = src
	}

	s.ex = &executor{
		opts: opts, toolPaths: toolPaths, pool: pool, tz: tz, org: org,
		srcByID: srcByID, tempRoot: tempRoot,
		warns: sink, stats: &Stats{},
		lanes:      newEncodeLanes(hw, opts.VideoCompression, opts.GPUSessions, opts.EncodeCPUSlots),
		tempBudget: semaphore.NewWeighted(opts.MaxTempBytes),
	}
	return s, nil
}

// Close releases pools and temp space.
func (s *Session) Close() {
	for i := len(s.cleanup) - 1; i >= 0; i-- {
		s.cleanup[i]()
	}
	s.cleanup = nil
}

// Process runs one unit.
func (s *Session) Process(ctx context.Context, u Unit) (outputs []string, skipped bool, err error) {
	return s.ex.ProcessUnit(ctx, u)
}

// SeedUsedOutputs marks output paths already produced by earlier runs so
// resumed jobs cannot reuse (and overwrite) those names.
func (s *Session) SeedUsedOutputs(rels []string) {
	for _, r := range rels {
		s.ex.org.MarkUsed(r)
	}
}

// Stats exposes the session's counters (CLI use).
func (s *Session) Stats() *Stats { return s.ex.stats }

// Workers returns the effective worker count after defaulting.
func (s *Session) Workers() int { return s.ex.opts.Workers }

// Run processes all memories and segment groups in one blocking call (the
// CLI path; the server drives Sessions unit-by-unit through the store).
func Run(ctx context.Context, scan *ingest.ScanResult, mres *match.Result, groups []*group.Group, opts Options, warns *report.Collector) (*Stats, error) {
	sink := &safeCollector{c: warns}
	if !opts.MergeSegments {
		groups = nil
	}
	sess, err := NewSession(ctx, scan, mres, groups, opts, sink)
	if err != nil {
		return nil, err
	}
	defer sess.Close()

	units := BuildUnits(mres, groups, true)
	stats := sess.ex.stats

	var progressCount atomic.Int64
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(sess.ex.opts.Workers)
	for _, u := range units {
		u := u
		g.Go(func() error {
			if err := gctx.Err(); err != nil {
				return err
			}
			_, skipped, err := sess.Process(gctx, u)
			switch {
			case err != nil && gctx.Err() != nil:
			case err != nil:
				stats.Failed.Add(1)
				sink.Add(report.MetadataWriteFailed, report.SevError, u.Subject, "%v", err)
			case skipped:
				stats.Skipped.Add(1)
			default:
				stats.Done.Add(1)
			}
			n := progressCount.Add(1)
			if n%200 == 0 || n == int64(len(units)) {
				slog.Info("progress", "done", n, "total", len(units))
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return stats, err
	}
	return stats, nil
}

type executor struct {
	opts      Options
	toolPaths tools.Paths
	pool      *tools.ExifPool
	tz        *meta.TZResolver
	org       *output.Organizer
	srcByID   map[string]ingest.Source
	tempRoot  string
	warns     warnSink
	stats     *Stats
	lanes     *encodeLanes
	// tempBudget bounds total scratch bytes across in-flight units so disk
	// use stays flat no matter how far planning outruns encoding.
	tempBudget *semaphore.Weighted
}

// tempNeed estimates one unit's peak scratch footprint: inputs + burned/
// compressed intermediates + concat output.
func tempNeed(u Unit) int64 {
	return u.Bytes*3 + (64 << 20)
}

// acquireTemp reserves the unit's scratch budget up front (single
// acquisition — no hold-and-wait deadlocks). Units larger than the whole
// budget clamp to it, which serializes them against everything else.
func (ex *executor) acquireTemp(ctx context.Context, u Unit) (release func(), err error) {
	need := min(tempNeed(u), ex.opts.MaxTempBytes)
	if err := ex.tempBudget.Acquire(ctx, need); err != nil {
		return nil, err
	}
	return func() { ex.tempBudget.Release(need) }, nil
}

// target builds the metadata plan for a memory.
func (ex *executor) target(m *match.Memory) meta.Target {
	lat, lon, hasGPS := m.GPS()
	loc, usedFallback := ex.tz.Resolve(lat, lon, hasGPS)
	if hasGPS && usedFallback {
		ex.warns.Add(report.TZFallbackUsed, report.SevInfo, m.Main.MemberPath,
			"GPS present but timezone lookup failed; using fallback timezone")
	}
	return meta.Target{
		CaptureUTC: m.CaptureTime(),
		DateOnly:   m.DateOnly(),
		Lat:        lat,
		Lon:        lon,
		HasGPS:     hasGPS,
		Local:      loc,
	}
}

// extract copies one member into the unit temp dir.
func (ex *executor) extract(ctx context.Context, f ingest.MediaFile, unitDir string) (string, error) {
	src, ok := ex.srcByID[f.SourceID]
	if !ok {
		return "", fmt.Errorf("unknown source %s", f.SourceID)
	}
	rc, err := src.OpenMember(ctx, f.MemberPath)
	if err != nil {
		return "", err
	}
	defer rc.Close()
	dst := filepath.Join(unitDir, path.Base(f.MemberPath))
	out, err := os.Create(dst)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(out, rc); err != nil {
		out.Close()
		return "", err
	}
	if err := out.Close(); err != nil {
		return "", err
	}
	return dst, nil
}

// writeMeta runs the exiftool write for one file.
func (ex *executor) writeMeta(ctx context.Context, t meta.Target, localPath string, isVideo bool) error {
	var args []string
	if isVideo {
		args = meta.VideoArgs(t, localPath)
	} else {
		args = meta.ImageArgs(t, localPath)
	}
	if _, err := ex.pool.Run(ctx, args...); err != nil {
		return fmt.Errorf("write metadata: %w", err)
	}
	return nil
}
